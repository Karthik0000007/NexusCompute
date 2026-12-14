// Command nexusctl is the NexusCompute CLI: submit, get, describe, logs,
// cancel, explain and doctor. Output is English or Japanese (--lang,
// NEXUS_LANG, or the locale); every sentence comes from the message
// catalogs in internal/i18n.
package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/i18n"
)

func main() {
	a := &app{
		out: os.Stdout, errOut: os.Stderr, getenv: os.Getenv, now: time.Now,
		newClients: kubeClients, head: gitHead,
	}
	if err := a.rootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// clients are what a command needs from the cluster. Tests substitute
// fakes through app.newClients.
type clients struct {
	ctrl      client.Client
	kube      kubernetes.Interface
	namespace string // the kubeconfig context's namespace, or "default"
}

// app holds the global flags and the injected dependencies.
type app struct {
	out, errOut io.Writer
	getenv      func(string) string
	now         func() time.Time
	newClients  func(kubeconfig, context string) (*clients, error)
	head        func() string // current git commit, for experiment records

	langFlag    string
	namespace   string
	kubeconfig  string
	kubeContext string

	cat  *i18n.Catalog
	lang i18n.Lang
	loc  *time.Location
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "nexusctl",
		Short:         "Submit and inspect AI jobs on a NexusCompute cluster",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			return a.setup()
		},
	}
	root.SetOut(a.out)
	root.SetErr(a.errOut)
	f := root.PersistentFlags()
	f.StringVar(&a.langFlag, "lang", "", "output language: en or ja (default: NEXUS_LANG, then the locale, then en)")
	f.StringVarP(&a.namespace, "namespace", "n", "", "tenant Namespace, e.g. tenant-research-a")
	f.StringVar(&a.kubeconfig, "kubeconfig", "", "path to the kubeconfig file")
	f.StringVar(&a.kubeContext, "context", "", "kubeconfig context to use")

	root.AddCommand(a.submitCmd(), a.getCmd(), a.describeCmd(), a.logsCmd(), a.cancelCmd(), a.explainCmd(), a.rerunCmd(), a.doctorCmd())
	// Print errors ourselves so they go through one place.
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error { return err })
	return root
}

func (a *app) setup() error {
	lang, err := i18n.DetectLang(a.langFlag, a.getenv)
	if err != nil {
		return err
	}
	cat, err := i18n.Load()
	if err != nil {
		return err
	}
	a.cat, a.lang, a.loc = cat, lang, i18n.Location(lang, a.getenv)
	return nil
}

// msg renders a catalog message. Keys are constants in this package and
// are covered by the snapshot tests, so an error here is a bug.
func (a *app) msg(key string, args i18n.Args) string {
	s, err := a.cat.Render(a.lang, key, args)
	if err != nil {
		panic(err)
	}
	return s
}

func (a *app) println(key string, args i18n.Args) {
	fmt.Fprintln(a.out, a.msg(key, args))
}

// clients connects to the cluster and resolves the Namespace.
func (a *app) clients() (*clients, string, error) {
	c, err := a.newClients(a.kubeconfig, a.kubeContext)
	if err != nil {
		return nil, "", err
	}
	ns := a.namespace
	if ns == "" {
		ns = c.namespace
	}
	return c, ns, nil
}

func kubeClients(kubeconfig, context string) (*clients, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: context})
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, err
	}
	ns, _, err := cc.Namespace()
	if err != nil {
		return nil, err
	}
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		return nil, err
	}
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		return nil, err
	}
	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &clients{ctrl: c, kube: k, namespace: ns}, nil
}
