// Command nexusctl is the NexusCompute CLI: submit, get, describe, logs,
// cancel, rerun, explain and doctor. Output is English or Japanese (--lang,
// NEXUS_LANG, or the locale); every sentence comes from the message
// catalogs in internal/i18n. Only error details from Kubernetes, the flag
// parser and the operating system stay in English.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/doctor"
	"github.com/Karthik0000007/NexusCompute/internal/i18n"
)

func main() {
	a := &app{
		out: os.Stdout, errOut: os.Stderr, getenv: os.Getenv, now: time.Now,
		newClients: kubeClients, head: gitHead, runner: doctor.ExecRunner{},
	}
	os.Exit(a.execute(context.Background(), os.Args[1:]))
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
	newClients  func(kubeconfig, kubeContext string) (*clients, error)
	head        func() string // current git commit, for experiment records
	runner      doctor.Runner // runs docker, kind and kubectl for doctor

	namespace   string
	kubeconfig  string
	kubeContext string

	cat  *i18n.Catalog
	lang i18n.Lang
	loc  *time.Location
}

// execute runs one command line and returns the exit code. Every error is
// printed here, with a localized prefix.
func (a *app) execute(ctx context.Context, args []string) int {
	err := a.setup(langArg(args))
	if err == nil {
		root := a.rootCmd()
		root.SetArgs(args)
		err = root.ExecuteContext(ctx)
	}
	if err != nil {
		fmt.Fprintln(a.errOut, a.msg("cli.error", i18n.Args{"detail": err}))
		return 1
	}
	return 0
}

// langArg finds --lang before cobra parses the command line: the help texts
// are part of the command tree, so the language must be known first.
func langArg(args []string) string {
	for i, s := range args {
		if s == "--" {
			break
		}
		if v, ok := strings.CutPrefix(s, "--lang="); ok {
			return v
		}
		if s == "--lang" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// setup loads the catalogs and picks the language. An unsupported --lang or
// NEXUS_LANG is reported in the language that would apply without it.
func (a *app) setup(langFlag string) error {
	cat, err := i18n.Load()
	if err != nil {
		panic(err) // the catalogs are embedded: a build defect
	}
	a.cat = cat
	lang, err := i18n.DetectLang(langFlag, a.getenv)
	if err != nil {
		bad := langFlag
		lang, _ = i18n.DetectLang("", a.getenv)
		if bad == "" {
			bad = a.getenv("NEXUS_LANG")
		}
		if lang == "" {
			lang = i18n.EN
		}
		a.lang, a.loc = lang, i18n.Location(lang, a.getenv)
		return errors.New(a.msg("cli.bad_lang", i18n.Args{"value": strconv.Quote(bad)}))
	}
	a.lang, a.loc = lang, i18n.Location(lang, a.getenv)
	return nil
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "nexusctl",
		Short:         a.msg("help.root", nil),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args: func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return errors.New(a.msg("cli.unknown_command", i18n.Args{"value": strconv.Quote(args[0]), "command": c.CommandPath()}))
			}
			return nil
		},
		RunE: func(c *cobra.Command, _ []string) error { return c.Help() },
	}
	root.SetOut(a.out)
	root.SetErr(a.errOut)
	root.CompletionOptions.DisableDefaultCmd = true // its help text is English only
	root.SetUsageTemplate(a.usageTemplate())
	root.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		return errors.New(a.msg("cli.bad_flag", i18n.Args{"detail": err, "command": c.CommandPath()}))
	})
	f := root.PersistentFlags()
	f.BoolP("help", "h", false, a.msg("flag.help", nil))
	f.String("lang", "", a.msg("flag.lang", nil)) // read by langArg
	f.StringVarP(&a.namespace, "namespace", "n", "", a.msg("flag.namespace", nil))
	f.StringVar(&a.kubeconfig, "kubeconfig", "", a.msg("flag.kubeconfig", nil))
	f.StringVar(&a.kubeContext, "context", "", a.msg("flag.context", nil))

	root.AddCommand(a.submitCmd(), a.getCmd(), a.describeCmd(), a.logsCmd(), a.cancelCmd(), a.explainCmd(), a.rerunCmd(), a.doctorCmd())
	root.SetHelpCommand(&cobra.Command{
		Use:   "help [COMMAND]",
		Short: a.msg("help.help", nil),
		RunE: func(c *cobra.Command, args []string) error {
			target, _, err := root.Find(args)
			if err != nil {
				return err
			}
			if target == root && len(args) > 0 {
				return root.Args(root, args)
			}
			return target.Help()
		},
	})
	return root
}

// usageTemplate is cobra's usage layout with headings from the catalog.
func (a *app) usageTemplate() string {
	return a.msg("help.usage", nil) + `
  {{.UseLine}}{{if .HasAvailableSubCommands}}

` + a.msg("help.commands", nil) + `{{range .Commands}}{{if .IsAvailableCommand}}
  {{rpad .Name .NamePadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

` + a.msg("help.flags", nil) + `
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

` + a.msg("help.global_flags", nil) + `
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableSubCommands}}

` + a.msg("help.more", i18n.Args{"command": "nexusctl"}) + `{{end}}
`
}

// args checks the number of positional arguments and answers a wrong
// number with the command's usage line.
func (a *app) args(least, most int) cobra.PositionalArgs {
	return func(c *cobra.Command, args []string) error {
		if len(args) < least || len(args) > most {
			return errors.New(a.msg("cli.wrong_args", i18n.Args{"usage": c.UseLine()}))
		}
		return nil
	}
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

func kubeClients(kubeconfig, kubeContext string) (*clients, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kubeContext})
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
