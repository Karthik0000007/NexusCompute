# NexusCompute developer targets. POSIX sh; works from Git Bash on Windows
# (Chocolatey make) and from Linux/WSL. All paths are relative so a space in
# the checkout path does not break anything.

SHELL := sh
.DEFAULT_GOAL := help

GO        ?= go
CLUSTER   ?= nexus
K8S_VER   ?= 1.37.x
TRACE     ?= mixed-3tenants
SEEDS     ?= 10
JOBS      ?= 50
RUNS      ?= 3

.PHONY: help
help: ## List targets
	@grep -E '^[a-zA-Z0-9_ -]+:.*?## ' Makefile | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-18s %s\n", $$1, $$2}'

## ---- build and test (no cluster needed) ----

.PHONY: fmt
fmt: ## gofmt all Go files
	$(GO) fmt ./...

.PHONY: vet
vet: ## go vet
	$(GO) vet ./...

.PHONY: test
test: ## Unit tests; never needs a cluster
	$(GO) test ./...

.PHONY: build
build: ## Build nexusctl into bin/
	$(GO) build -o bin/ ./cmd/...

.PHONY: generate
generate: ## Generate deepcopy code for the API types (controller-gen)
	$(GO) tool controller-gen object paths=./api/v1alpha1

.PHONY: manifests
manifests: ## Generate CRDs (deploy/crds) and manager RBAC (deploy/manager/rbac.yaml)
	$(GO) tool controller-gen crd paths=./api/v1alpha1 output:crd:artifacts:config=deploy/crds
	$(GO) tool controller-gen rbac:roleName=nexus-manager "paths=./internal/admission;./internal/controller" output:rbac:stdout > deploy/manager/rbac.yaml

.PHONY: test-envtest
test-envtest: ## Controller tests against a real kube-apiserver + etcd (envtest)
	KUBEBUILDER_ASSETS="$$($(GO) tool setup-envtest use $(K8S_VER) -p path)" $(GO) test -count=1 ./internal/controller/...

## ---- local cluster ----

.PHONY: dev-up
dev-up: ## Create the kind cluster (1 control-plane + 2 workers) with simulated GPUs and tenants
	sh hack/dev-up.sh "$(CLUSTER)"

.PHONY: dev-down
dev-down: ## Delete the kind cluster
	kind delete cluster --name "$(CLUSTER)"

.PHONY: doctor
doctor: ## Preflight checks with fixes
	$(GO) run ./cmd/nexusctl doctor

IMAGE ?= nexus-manager:dev

.PHONY: image
image: ## Cross-compile the manager for linux/amd64 and build its image
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -o bin/linux/manager ./cmd/manager
	docker build -f deploy/manager/Dockerfile -t "$(IMAGE)" .

PG_IMAGE ?= postgres:17-alpine
WORKERS  ?= $(CLUSTER)-worker,$(CLUSTER)-worker2

.PHONY: data
data: workloads/training/data/cifar10-subset.npz ## Build the CIFAR-10 subset for the training image (downloads ~163 MB once)

workloads/training/data/cifar10-subset.npz:
	python workloads/training/prepare_data.py

.PHONY: workload-images
workload-images: data ## Build the workload images and load them onto the kind workers only (disk)
	docker build -t nexus-train:dev workloads/training
	docker build -t nexus-ja:dev workloads/ja-classifier
	kind load docker-image nexus-train:dev nexus-ja:dev --name "$(CLUSTER)" --nodes "$(WORKERS)"

.PHONY: deploy
deploy: image ## Load the image into kind; apply CRDs, RBAC, PostgreSQL, manager and TenantQueues
	kind load docker-image "$(IMAGE)" --name "$(CLUSTER)" --nodes "$(CLUSTER)-control-plane"
	docker image inspect "$(PG_IMAGE)" >/dev/null 2>&1 || docker pull "$(PG_IMAGE)"
	kind load docker-image "$(PG_IMAGE)" --name "$(CLUSTER)" --nodes "$(CLUSTER)-control-plane"
	kubectl apply -f deploy/crds
	kubectl wait --for=condition=Established --timeout=30s crd/aijobs.compute.karthik0000007.github.io crd/tenantqueues.compute.karthik0000007.github.io
	kubectl apply -f deploy/manager/rbac.yaml -f deploy/manager/manager.yaml
	sh hack/records-secret.sh
	kubectl apply -f deploy/postgres/postgres.yaml
	kubectl -n nexus-system rollout status deployment/nexus-postgres --timeout=120s
	kubectl apply -f deploy/samples/tenantqueues.yaml
	kubectl -n nexus-system rollout restart deployment/nexus-manager
	kubectl -n nexus-system rollout status deployment/nexus-manager --timeout=90s

.PHONY: undeploy
undeploy: ## Remove the manager and the CRDs (deletes every AIJob)
	kubectl delete --ignore-not-found -f deploy/manager/manager.yaml -f deploy/manager/rbac.yaml
	kubectl delete --ignore-not-found -f deploy/crds

.PHONY: dashboards
dashboards: ## Generate the English and Japanese Grafana dashboards from deploy/grafana/source.yaml
	$(GO) run ./cmd/gendash

.PHONY: obs-up
obs-up: ## Start Prometheus (:9090) and Grafana (:3000) next to the cluster, only when needed (RAM)
	docker compose -f deploy/observability.yaml up -d --wait
	@echo "Grafana: http://localhost:3000/d/nexus-en  http://localhost:3000/d/nexus-ja"

.PHONY: obs-down
obs-down: ## Stop Prometheus and Grafana
	docker compose -f deploy/observability.yaml down

## ---- e2e (kind) ----

.PHONY: e2e
e2e: ## kind end-to-end tests (build tag e2e); needs make dev-up deploy workload-images
	$(GO) test -tags e2e -count=1 -v -timeout 30m -skip '^TestFailure' ./tests/e2e/...

.PHONY: e2e-failures
e2e-failures: ## Experiment C: four failure scenarios in kind, RUNS= times each; pauses a worker node
	RUNS=$(RUNS) $(GO) test -tags e2e -count=1 -v -timeout 90m -run '^TestFailure' ./tests/e2e/...

.PHONY: test-python
test-python: ## Workload tests (pytest); torch tests are skipped where PyTorch is missing
	python -m pytest -q workloads/training/tests workloads/ja-classifier/tests

## ---- simulator and benchmarks ----

# Simulated experiments (docs/BENCHMARK_PLAN.md). Each writes runs.csv,
# summary.csv and meta.json to bench/results/<EXP>/<date>-<commit>/.
.PHONY: bench-sched
bench-sched: ## Experiment A: 5 policies on one trace (simulated), TRACE= SEEDS=
	$(GO) run ./cmd/simulate -exp A -trace "$(TRACE)" -seeds $(SEEDS)

.PHONY: bench-fair
bench-fair: ## Experiment B: can one tenant take over? quotas vs DRF (simulated), SEEDS=
	$(GO) run ./cmd/simulate -exp B -seeds $(SEEDS)

.PHONY: bench-place
bench-place: ## Experiment D: first-fit vs best-fit vs GPU-count match (simulated), SEEDS=
	$(GO) run ./cmd/simulate -exp D -seeds $(SEEDS)

.PHONY: bench-sim
bench-sim: bench-sched bench-fair bench-place ## All simulated experiments

.PHONY: bench-crosscheck
bench-crosscheck: ## Experiment G: run JOBS= AIJobs in kind, replay them in the simulator; needs an idle cluster
	$(GO) run ./cmd/crosscheck -jobs $(JOBS)

## ---- READMEs ----

E2E ?= 0

.PHONY: test-report
test-report: ## Run and count all tests for the READMEs (E2E=1 adds the kind tests)
	K8S_VER=$(K8S_VER) E2E=$(E2E) $(GO) run ./cmd/report tests

.PHONY: tables
tables: ## Fill the README tables from the newest results in bench/results
	$(GO) run ./cmd/report tables
