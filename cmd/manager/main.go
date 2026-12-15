// Command manager runs the NexusCompute control plane: the AIJob reconciler
// and the admission loop, in one process. One replica runs at a time
// (Deployment strategy Recreate, ADR-0003).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
	"github.com/Karthik0000007/NexusCompute/internal/controller"
	"github.com/Karthik0000007/NexusCompute/internal/fault"
	"github.com/Karthik0000007/NexusCompute/internal/metrics"
	"github.com/Karthik0000007/NexusCompute/internal/records"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

func main() {
	var (
		policyName  = flag.String("policy", "fifo", "admission policy preset or <orderer>/<placer>: "+fmt.Sprint(policy.Names()))
		interval    = flag.Duration("admission-interval", 10*time.Second, "time between admission cycles when nothing triggers one")
		metricsAddr = flag.String("metrics-bind-address", ":8080", "metrics endpoint")
		probeAddr   = flag.String("health-probe-bind-address", ":8081", "health probe endpoint")
		decisionLog = flag.Bool("decision-log", true, "write one JSON line per admission decision to stdout")
		recordsMode = flag.String("records", "memory", "experiment records store: memory (lost on restart) or postgres (connects with the PG* environment variables)")
	)
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	log := ctrl.Log.WithName("setup")

	pol, err := policy.Lookup(*policyName)
	if err != nil {
		log.Error(err, "bad --policy")
		os.Exit(2)
	}

	scheme := runtime.NewScheme()
	must(clientgoscheme.AddToScheme(scheme))
	must(v1alpha1.AddToScheme(scheme))

	// Cache only the Jobs and Pods that belong to AIJobs. Nodes are cached
	// in full (a handful in kind). The admission loop reads through the
	// uncached API reader instead.
	owned, err := labels.NewRequirement(v1alpha1.LabelAIJob, selection.Exists, nil)
	must(err)
	ownedSel := labels.NewSelector().Add(*owned)

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: *metricsAddr},
		HealthProbeBindAddress: *probeAddr,
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&batchv1.Job{}:       {Label: ownedSel},
			&corev1.Pod{}:        {Label: ownedSel},
			&appsv1.Deployment{}: {Label: ownedSel},
			&corev1.Service{}:    {Label: ownedSel},
		}},
	})
	must(err)

	accels := accelerator.Default()
	mx := metrics.New(ctrlmetrics.Registry)
	loop := &admission.Loop{
		Reader:   mgr.GetAPIReader(),
		Writer:   mgr.GetClient(),
		Policy:   pol,
		Accels:   []accelerator.Accelerator(accels),
		Interval: *interval,
		Log:      ctrl.Log.WithName("admission"),
		Metrics:  mx,
	}
	if *decisionLog {
		loop.Decisions = os.Stdout
	}
	must(mgr.Add(loop))

	var store records.Store
	switch *recordsMode {
	case "postgres":
		pg, err := records.OpenPostgres(context.Background(), "")
		must(err)
		defer pg.Close()
		store = pg
	case "memory":
		log.Info("records are kept in memory only and are lost when the manager restarts")
		store = records.NewMemory()
	default:
		log.Error(fmt.Errorf("unknown --records %q", *recordsMode), "bad flag")
		os.Exit(2)
	}

	rec := &controller.AIJobReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(), // uncached: checked before every child Job is created
		Scheme:    scheme,
		Accels:    accels,
		Admission: loop,
		Records:   store,
		Metrics:   mx,
		JobEvent:  loop.JobEvent,
		Fault: fault.FromEnv(os.Getenv, func(point string) {
			// The injected crash: exit at once, without cleanup, the way a
			// killed process would.
			fmt.Fprintf(os.Stderr, "fault %s: exiting\n", point)
			os.Exit(1)
		}),
	}
	must(rec.SetupWithManager(mgr))
	must(mgr.AddHealthzCheck("healthz", healthz.Ping))
	must(mgr.AddReadyzCheck("readyz", healthz.Ping))

	log.Info("starting manager", "policy", pol.Name, "admissionInterval", interval.String(), "records", *recordsMode, "fault", os.Getenv("NEXUS_FAULT"))
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		log.Error(err, "manager stopped")
		os.Exit(1)
	}
}

func must(err error) {
	if err != nil {
		ctrl.Log.Error(err, "setup failed")
		os.Exit(1)
	}
}
