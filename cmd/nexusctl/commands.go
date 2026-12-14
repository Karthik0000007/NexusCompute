package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/doctor"
	"github.com/Karthik0000007/NexusCompute/internal/explain"
	"github.com/Karthik0000007/NexusCompute/internal/i18n"
)

// ---- submit ----

func (a *app) submitCmd() *cobra.Command {
	var file, userID string
	cmd := &cobra.Command{
		Use:   "submit -f FILE",
		Short: "Create AIJobs from a YAML file (several documents allowed)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			raw, err := readInput(file)
			if err != nil {
				return err
			}
			if userID == "" {
				userID = a.getenv("NEXUS_USER_ID")
			}
			return a.submit(cmd.Context(), c, ns, raw, userID, a.head)
		},
	}
	cmd.Flags().StringVarP(&file, "filename", "f", "", "AIJob YAML file, or - for stdin")
	cmd.Flags().StringVar(&userID, "user-id", "", "self-declared user ID recorded on the job (not authenticated); default NEXUS_USER_ID")
	_ = cmd.MarkFlagRequired("filename")
	return cmd
}

// submit creates each AIJob document. It works on unstructured objects so
// that fields the file leaves out stay out, and the API server applies the
// CRD defaults.
func (a *app) submit(ctx context.Context, c *clients, ns string, raw []byte, userID string, head func() string) error {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if len(u.Object) == 0 {
			continue
		}
		if u.GetKind() != "AIJob" || u.GroupVersionKind().Group != v1alpha1.Group {
			return fmt.Errorf("%s/%s is not an AIJob (%s)", u.GetKind(), u.GetName(), u.GetAPIVersion())
		}
		if u.GetNamespace() == "" {
			u.SetNamespace(ns)
		}
		if userID != "" {
			ann := u.GetAnnotations()
			if ann == nil {
				ann = map[string]string{}
			}
			ann[v1alpha1.AnnotationUserID] = userID
			u.SetAnnotations(ann)
		}
		// Record the commit the experiment was submitted from, if the file
		// has an experiment section and no SHA.
		if exp, ok, _ := unstructured.NestedMap(u.Object, "spec", "experiment"); ok {
			if _, has := exp["commitSHA"]; !has {
				if sha := head(); sha != "" {
					_ = unstructured.SetNestedField(u.Object, sha, "spec", "experiment", "commitSHA")
				}
			}
		}
		if err := c.ctrl.Create(ctx, u); err != nil {
			return err
		}
		a.println("cli.created", i18n.Args{"namespace": u.GetNamespace(), "name": u.GetName()})
	}
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// gitHead returns the current commit, or "" outside a git checkout.
func gitHead() string {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	sha := strings.TrimSpace(string(out))
	if !shaRE.MatchString(sha) {
		return ""
	}
	return sha
}

func readInput(file string) ([]byte, error) {
	if file == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(file)
}

// ---- get ----

func (a *app) getCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "get [NAME]",
		Short: "List AIJobs with their phase, attempt, node and reason",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			return a.get(cmd.Context(), c, ns, all, args)
		},
	}
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list AIJobs in every Namespace")
	return cmd
}

func (a *app) get(ctx context.Context, c *clients, ns string, all bool, args []string) error {
	var jobs []v1alpha1.AIJob
	if len(args) == 1 {
		aj, err := a.fetch(ctx, c, ns, args[0])
		if err != nil {
			return err
		}
		jobs = []v1alpha1.AIJob{*aj}
	} else {
		var list v1alpha1.AIJobList
		opts := []client.ListOption{}
		if !all {
			opts = append(opts, client.InNamespace(ns))
		}
		if err := c.ctrl.List(ctx, &list, opts...); err != nil {
			return err
		}
		jobs = list.Items
	}
	if len(jobs) == 0 {
		a.println("get.empty", i18n.Args{"namespace": ns})
		return nil
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].Namespace != jobs[j].Namespace {
			return jobs[i].Namespace < jobs[j].Namespace
		}
		return jobs[i].Name < jobs[j].Name
	})

	header := []string{a.msg("get.name", nil), a.msg("get.type", nil), a.msg("get.phase", nil),
		a.msg("get.attempt", nil), a.msg("get.node", nil), a.msg("get.reason", nil), a.msg("get.age", nil)}
	rows := [][]string{header}
	none := a.msg("explain.none", nil)
	for i := range jobs {
		aj := &jobs[i]
		name := aj.Name
		if all {
			name = aj.Namespace + "/" + aj.Name
		}
		phase := string(aj.Status.Phase)
		if phase == "" {
			phase = "Unknown"
		}
		attempt := none
		if aj.Status.Attempt > 0 {
			attempt = fmt.Sprintf("%d/%d", aj.Status.Attempt, aj.Spec.Scheduling.Retries()+1)
		}
		main, _ := explain.Reasons(aj)
		reason := string(main)
		if reason == "" {
			reason = none
		}
		rows = append(rows, []string{name, string(aj.Spec.WorkloadType), a.msg("phase."+phase, nil),
			attempt, orNone(nodeOf(aj), none), reason, a.age(aj.CreationTimestamp.Time)})
	}
	writeTable(a.out, rows)
	return nil
}

func nodeOf(aj *v1alpha1.AIJob) string {
	for i := len(aj.Status.Attempts) - 1; i >= 0; i-- {
		if r := aj.Status.Attempts[i]; r.Index == aj.Status.Attempt && r.Node != "" {
			return r.Node
		}
	}
	if adm := aj.Status.Admission; adm != nil && adm.Attempt == aj.Status.Attempt {
		return adm.Node
	}
	return ""
}

func (a *app) age(t time.Time) string {
	if t.IsZero() {
		return a.msg("explain.none", nil)
	}
	s, err := a.cat.Duration(a.lang, a.now().Sub(t))
	if err != nil {
		panic(err)
	}
	return s
}

func orNone(s, none string) string {
	if s == "" {
		return none
	}
	return s
}

// ---- describe ----

func (a *app) describeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "describe NAME",
		Short: "Print the AIJob's spec and raw status as YAML",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			aj, err := a.fetch(cmd.Context(), c, ns, args[0])
			if err != nil {
				return err
			}
			aj.ManagedFields = nil
			b, err := yaml.Marshal(aj)
			if err != nil {
				return err
			}
			_, err = a.out.Write(b)
			return err
		},
	}
}

// ---- logs ----

func (a *app) logsCmd() *cobra.Command {
	var attempt int32
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs NAME",
		Short: "Print the workload's output for an attempt (default: the current one)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			return a.logs(cmd.Context(), c, ns, args[0], attempt, follow)
		},
	}
	cmd.Flags().Int32Var(&attempt, "attempt", 0, "attempt number (default: current)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream new output")
	return cmd
}

// logs copies the Pod's log bytes unchanged, so UTF-8 (Japanese) output
// arrives exactly as the workload wrote it.
func (a *app) logs(ctx context.Context, c *clients, ns, name string, attempt int32, follow bool) error {
	aj, err := a.fetch(ctx, c, ns, name)
	if err != nil {
		return err
	}
	if attempt == 0 {
		attempt = aj.Status.Attempt
	}
	if attempt == 0 {
		return errors.New(a.msg("cli.no_attempt", i18n.Args{"name": name}))
	}
	var pods corev1.PodList
	if err := c.ctrl.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{
		v1alpha1.LabelAIJob: name, v1alpha1.LabelAttempt: strconv.Itoa(int(attempt)),
	}); err != nil {
		return err
	}
	if len(pods.Items) == 0 {
		return errors.New(a.msg("cli.no_pod", i18n.Args{"name": name, "attempt": attempt}))
	}
	sort.Slice(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.After(pods.Items[j].CreationTimestamp.Time)
	})
	req := c.kube.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{Container: "workload", Follow: follow})
	stream, err := req.Stream(ctx)
	if err != nil {
		return err
	}
	defer stream.Close()
	_, err = io.Copy(a.out, stream)
	return err
}

// ---- cancel ----

func (a *app) cancelCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel NAME",
		Short: "Stop an AIJob; its record and history are kept",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			return a.cancel(cmd.Context(), c, ns, args[0])
		},
	}
}

func (a *app) cancel(ctx context.Context, c *clients, ns, name string) error {
	aj, err := a.fetch(ctx, c, ns, name)
	if err != nil {
		return err
	}
	if aj.Status.Phase.Terminal() {
		a.println("cli.already_finished", i18n.Args{"namespace": ns, "name": name, "phase": a.msg("phase."+string(aj.Status.Phase), nil)})
		return nil
	}
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"cancel":true}}`))
	if err := c.ctrl.Patch(ctx, aj, patch); err != nil {
		return err
	}
	a.println("cli.cancel_requested", i18n.Args{"namespace": ns, "name": name})
	return nil
}

// ---- rerun ----

func (a *app) rerunCmd() *cobra.Command {
	var newName string
	cmd := &cobra.Command{
		Use:   "rerun NAME",
		Short: "Create a new AIJob with the same spec (image, config, commit) as an earlier one",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			return a.rerun(cmd.Context(), c, ns, args[0], newName)
		},
	}
	cmd.Flags().StringVar(&newName, "name", "", "name of the new AIJob (default: <name>-r<n>)")
	return cmd
}

// rerun copies the spec (including the recorded commit SHA, so the rerun
// is attributable to the same code) into a new AIJob. Status, cancel and
// the old object's identity are not copied.
func (a *app) rerun(ctx context.Context, c *clients, ns, name, newName string) error {
	src, err := a.fetch(ctx, c, ns, name)
	if err != nil {
		return err
	}
	if newName == "" {
		base := name
		if len(base) > 46 { // keep <base>-r<n> within the 50-character limit
			base = base[:46]
		}
		for n := 2; n < 100; n++ {
			cand := fmt.Sprintf("%s-r%d", base, n)
			var existing v1alpha1.AIJob
			err := c.ctrl.Get(ctx, client.ObjectKey{Namespace: ns, Name: cand}, &existing)
			if apierrors.IsNotFound(err) {
				newName = cand
				break
			}
			if err != nil {
				return err
			}
		}
	}
	aj := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: newName, Annotations: map[string]string{v1alpha1.AnnotationRerunOf: name}},
		Spec:       *src.Spec.DeepCopy(),
	}
	aj.Spec.Cancel = false
	if u := src.Annotations[v1alpha1.AnnotationUserID]; u != "" {
		aj.Annotations[v1alpha1.AnnotationUserID] = u
	}
	if err := c.ctrl.Create(ctx, aj); err != nil {
		return err
	}
	a.println("cli.rerun_created", i18n.Args{"namespace": ns, "name": newName, "source": name})
	return nil
}

// ---- explain ----

func (a *app) explainCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "explain NAME",
		Short: "Explain in plain language why an AIJob is waiting, running, retrying or finished",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, ns, err := a.clients()
			if err != nil {
				return err
			}
			aj, err := a.fetch(cmd.Context(), c, ns, args[0])
			if err != nil {
				return err
			}
			s, err := explain.Explain(a.cat, a.lang, aj, a.now(), a.loc)
			if err != nil {
				return err
			}
			_, err = io.WriteString(a.out, s)
			return err
		},
	}
}

// ---- doctor ----

func (a *app) doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check Docker, kind, the cluster version and simulated GPUs, and print a fix for each problem",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			if !doctor.Print(a.out, doctor.Run(ctx, doctor.ExecRunner{})) {
				return errors.New("doctor found problems")
			}
			return nil
		},
	}
}

// fetch gets one AIJob; NotFound becomes a localized message.
func (a *app) fetch(ctx context.Context, c *clients, ns, name string) (*v1alpha1.AIJob, error) {
	var aj v1alpha1.AIJob
	if err := c.ctrl.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &aj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errors.New(a.msg("cli.not_found", i18n.Args{"namespace": ns, "name": name}))
		}
		return nil, err
	}
	return &aj, nil
}
