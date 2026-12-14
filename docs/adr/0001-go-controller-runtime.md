# ADR-0001: Go and controller-runtime, hand-rolled layout

Status: Accepted, 14 Dec 2026

**Context.** The control plane watches Kubernetes objects and reconciles them. The Kubernetes ecosystem (client-go, controller-runtime, envtest, the Scheduler Framework) is written in Go, and PFN's published infrastructure work is in Go too.

**Options.**
1. Go and controller-runtime, scaffolded with kubebuilder.
2. Go and controller-runtime, with a hand-written layout plus `controller-gen`.
3. Python (kopf).

**Decision.** Option 2. controller-runtime v0.25.3 with k8s.io v0.37 and Go 1.26. `controller-gen` and `setup-envtest` are pinned as `tool` directives in `go.mod`.

**Cost.** We write the Makefile targets, RBAC and manager wiring that kubebuilder would generate, and we must keep generated CRDs in sync ourselves (`make manifests`, checked in CI).

**Consequences.** The layout follows the project plan (`cmd/manager`, `deploy/crds`) rather than kubebuilder's `config/`. Every file is one we can explain line by line, which suits a project that is read and reviewed.
