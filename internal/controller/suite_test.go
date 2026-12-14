package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

// envtest starts a real kube-apiserver and etcd (no kubelet, no
// controllers), so these tests check real API behaviour: CRD validation,
// the status subresource, optimistic locking, owner references and name
// uniqueness. They need the binaries from setup-envtest; `make
// test-envtest` provides them through KUBEBUILDER_ASSETS. Without it the
// tests are skipped, so `go test ./...` never needs a cluster.
var (
	k8sClient client.Client
	scheme    *runtime.Scheme
	skipMsg   string
)

func TestMain(m *testing.M) {
	// Reconcile logs through controller-runtime; discard them in tests.
	ctrllog.SetLogger(logr.Discard())
	scheme = runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		skipMsg = "KUBEBUILDER_ASSETS not set; run make test-envtest"
		os.Exit(m.Run())
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "deploy", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "envtest start:", err)
		os.Exit(1)
	}
	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		panic(err)
	}
	code := m.Run()
	_ = env.Stop()
	os.Exit(code)
}

func needEnvtest(t *testing.T) {
	t.Helper()
	if skipMsg != "" {
		t.Skip(skipMsg)
	}
}

// newNamespace creates a fresh tenant Namespace per test, so tests do not
// see each other's objects.
func newNamespace(t *testing.T, tenant string) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.TenantNamespacePrefix + tenant}}
	if err := k8sClient.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	return ns.Name
}
