package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite golden files")

const ns = "tenant-research-a"

var (
	now = time.Date(2026, 12, 15, 10, 5, 0, 0, time.UTC)
	gpu = "sim.karthik0000007.github.io/gpu"
)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }

func fixtureJobs() []client.Object {
	running := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sleep-a", CreationTimestamp: ago(3 * time.Minute)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "busybox:1.37"},
		Status: v1alpha1.AIJobStatus{
			Phase: v1alpha1.PhaseRunning, Attempt: 1,
			Admission: &v1alpha1.AdmissionStatus{Reason: "Admitted", Node: "nexus-worker2", Policy: "fifo", Attempt: 1, QueuePosition: 1, EvaluatedAt: ago(170 * time.Second)},
			Attempts:  []v1alpha1.AttemptStatus{{Index: 1, JobName: "sleep-a-a1", Node: "nexus-worker2", Result: "Running"}},
		},
	}
	queued := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sleep-b", CreationTimestamp: ago(3 * time.Minute)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "busybox:1.37"},
		Status: v1alpha1.AIJobStatus{
			Phase: v1alpha1.PhaseQueued, Attempt: 1,
			Admission: &v1alpha1.AdmissionStatus{Reason: "InsufficientQuota", Resource: gpu, Requested: 2, Available: 0, Policy: "fifo", Attempt: 1, QueuePosition: 1, EvaluatedAt: ago(170 * time.Second)},
		},
	}
	retry := int32(1)
	done := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "train-old", CreationTimestamp: ago(2 * time.Hour)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "nexus-train:dev", Scheduling: v1alpha1.SchedulingSpec{MaxRetries: &retry}},
		Status: v1alpha1.AIJobStatus{
			Phase: v1alpha1.PhaseSucceeded, Attempt: 2,
			Attempts: []v1alpha1.AttemptStatus{
				{Index: 1, JobName: "train-old-a1", Node: "nexus-worker", Result: "Failed", Reason: "NodeLost"},
				{Index: 2, JobName: "train-old-a2", Node: "nexus-worker2", Result: "Succeeded", Reason: "Succeeded"},
			},
		},
	}
	other := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-research-b", Name: "fresh", CreationTimestamp: ago(5 * time.Second)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.BatchInference, Image: "nexus-batch:dev"},
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sleep-a-a1-xyz", Labels: map[string]string{
		v1alpha1.LabelAIJob: "sleep-a", v1alpha1.LabelAttempt: "1",
	}}}
	return []client.Object{running, queued, done, other, pod}
}

// run executes nexusctl with args against fake clients and returns its
// output (stdout and stderr together) and exit code, as a user sees them.
func run(t *testing.T, c client.Client, args ...string) (string, int) {
	t.Helper()
	return runEnv(t, c, nil, args...)
}

func runEnv(t *testing.T, c client.Client, env map[string]string, args ...string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	a := &app{
		out: &out, errOut: &out, now: func() time.Time { return now },
		getenv: func(k string) string { return env[k] },
		head:   func() string { return "0123456789abcdef0123456789abcdef01234567" },
		newClients: func(string, string) (*clients, error) {
			return &clients{ctrl: c, kube: kubefake.NewClientset(), namespace: "default"}, nil
		},
		runner: noDocker{},
	}
	code := a.execute(context.Background(), args)
	return out.String(), code
}

// noDocker is a machine with kind and kubectl installed and Docker stopped.
type noDocker struct{}

func (noDocker) Run(context.Context, string, ...string) (string, error) {
	return "", errors.New("exit status 1")
}
func (noDocker) LookPath(name string) (string, error) { return "/usr/bin/" + name, nil }

func newFake(t *testing.T) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(fixtureJobs()...).WithStatusSubresource(&v1alpha1.AIJob{}).Build()
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name+".txt")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./cmd/nexusctl -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs\n--- got\n%s--- want\n%s", path, got, want)
	}
}

// TestSnapshots runs each command in both languages and compares the
// output with testdata/golden/<case>.<lang>.txt.
func TestSnapshots(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"get", []string{"get", "-n", ns}},
		{"get-all", []string{"get", "-A"}},
		{"get-empty", []string{"get", "-n", "tenant-research-c"}},
		{"explain-queued", []string{"explain", "sleep-b", "-n", ns}},
		{"explain-succeeded", []string{"explain", "train-old", "-n", ns}},
		{"cancel", []string{"cancel", "sleep-a", "-n", ns}},
		{"cancel-finished", []string{"cancel", "train-old", "-n", ns}},
		{"submit", []string{"submit", "-f", "testdata/submit.yaml", "-n", "tenant-research-b"}},
		{"not-found", []string{"explain", "nope", "-n", ns}},
		{"rerun", []string{"rerun", "train-old", "-n", ns}},
		{"doctor-problem", []string{"doctor"}},
		{"not-an-aijob", []string{"submit", "-f", "testdata/configmap.yaml"}},
		{"no-file", []string{"submit"}},
		{"wrong-args", []string{"explain"}},
		{"bad-flag", []string{"get", "--nope"}},
		{"unknown-command", []string{"delete", "sleep-a"}},
		{"help", []string{"--help"}},
		{"help-submit", []string{"help", "submit"}},
		{"help-get", []string{"get", "--help"}},
		{"help-logs", []string{"logs", "--help"}},
		{"help-rerun", []string{"rerun", "--help"}},
	}
	for _, tc := range cases {
		for _, lang := range []string{"en", "ja"} {
			t.Run(tc.name+"."+lang, func(t *testing.T) {
				out, _ := run(t, newFake(t), append([]string{"--lang", lang}, tc.args...)...)
				golden(t, tc.name+"."+lang, out)
			})
		}
	}
}

func TestSubmitKeepsDefaultsServerSideAndRecordsCommit(t *testing.T) {
	c := newFake(t)
	if out, code := run(t, c, "submit", "-f", "testdata/submit.yaml", "-n", "tenant-research-b", "--user-id", "u-123"); code != 0 {
		t.Fatal(out)
	}
	var aj v1alpha1.AIJob
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "tenant-research-b", Name: "train-cnn"}, &aj); err != nil {
		t.Fatal(err)
	}
	if aj.Spec.Scheduling.MaxRetries != nil || aj.Spec.Resources.CPU != nil {
		t.Error("submit sent fields the file left out; the server defaults must apply")
	}
	if aj.Spec.Experiment == nil || aj.Spec.Experiment.CommitSHA != "0123456789abcdef0123456789abcdef01234567" {
		t.Errorf("commit SHA not recorded: %+v", aj.Spec.Experiment)
	}
	if aj.Annotations[v1alpha1.AnnotationUserID] != "u-123" {
		t.Errorf("user ID annotation: %v", aj.Annotations)
	}
	var batch v1alpha1.AIJob
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "tenant-research-b", Name: "classify-ja"}, &batch)
	if batch.Spec.Experiment != nil {
		t.Error("no experiment section must be invented")
	}
}

func TestRerunCopiesSpecNotStatus(t *testing.T) {
	c := newFake(t)
	if out, code := run(t, c, "rerun", "train-old", "-n", ns); code != 0 {
		t.Fatal(out)
	}
	if out, code := run(t, c, "rerun", "train-old", "-n", ns); code != 0 { // picks the next free name
		t.Fatal(out)
	}
	var r2, r3 v1alpha1.AIJob
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "train-old-r2"}, &r2); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "train-old-r3"}, &r3); err != nil {
		t.Fatal(err)
	}
	if r2.Annotations[v1alpha1.AnnotationRerunOf] != "train-old" || r2.Status.Phase != "" || *r2.Spec.Scheduling.MaxRetries != 1 || r2.Spec.Image != "nexus-train:dev" {
		t.Fatalf("rerun %+v", r2)
	}
}

func TestCancelSetsSpecCancel(t *testing.T) {
	c := newFake(t)
	if out, code := run(t, c, "cancel", "sleep-a", "-n", ns); code != 0 {
		t.Fatal(out)
	}
	var aj v1alpha1.AIJob
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "sleep-a"}, &aj)
	if !aj.Spec.Cancel {
		t.Fatal("spec.cancel not set")
	}
}

func TestLogsStreamsThePodOfTheAttempt(t *testing.T) {
	out, code := run(t, newFake(t), "logs", "sleep-a", "-n", ns)
	// The fake clientset answers every log request with "fake logs".
	if code != 0 || out != "fake logs" {
		t.Fatalf("exit %d, got %q", code, out)
	}
	out, code = run(t, newFake(t), "logs", "sleep-b", "-n", ns, "--lang", "ja")
	if code == 0 || !strings.Contains(out, "Pod が見つかりません") {
		t.Fatalf("want localized no-Pod error, got exit %d, %q", code, out)
	}
}

func TestLanguageSelection(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		args []string
		want string
		code int
	}{
		{"default is English", nil, []string{"get", "-n", "x"}, "No AIJobs in x.", 0},
		{"NEXUS_LANG", map[string]string{"NEXUS_LANG": "ja"}, []string{"get", "-n", "x"}, "x に AIJob はありません。", 0},
		{"locale", map[string]string{"LANG": "ja_JP.UTF-8"}, []string{"get", "-n", "x"}, "x に AIJob はありません。", 0},
		{"flag beats the environment", map[string]string{"NEXUS_LANG": "ja"}, []string{"get", "-n", "x", "--lang=en"}, "No AIJobs in x.", 0},
		{"unsupported flag", nil, []string{"get", "--lang", "fr"}, `error: unsupported language "fr"`, 1},
		{"unsupported flag, Japanese environment", map[string]string{"NEXUS_LANG": "ja"}, []string{"get", "--lang", "fr"}, `エラー: 言語 "fr" には対応していません`, 1},
		{"unsupported NEXUS_LANG", map[string]string{"NEXUS_LANG": "fr"}, []string{"get"}, `error: unsupported language "fr"`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, code := runEnv(t, newFake(t), tc.env, tc.args...)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Fatalf("exit %d, output %q; want exit %d and %q", code, out, tc.code, tc.want)
			}
		})
	}
}

// TestNoHardcodedText parses the CLI and doctor sources and fails on
// English text that bypasses the catalogs: words in a literal passed to a
// print or error function, in a cobra text field, or as a flag description.
func TestNoHardcodedText(t *testing.T) {
	var files []string
	for _, dir := range []string{".", "../../internal/doctor"} {
		m, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(m) == 0 {
			t.Fatalf("no sources in %s: %v", dir, err)
		}
		files = append(files, m...)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range hardcodedText(tree) {
			t.Errorf("%s: %s is not in the message catalogs", fset.Position(bad.Pos()), bad.Value)
		}
	}
}

// TestHardcodedTextIsDetected makes sure the scan above can fail.
func TestHardcodedTextIsDetected(t *testing.T) {
	const src = `package p
func f() {
	fmt.Fprintln(w, "all good")
	fmt.Fprintf(w, "%s: %s\\n", a, b)
	_ = errors.New("it broke")
	_ = &cobra.Command{Use: "get", Short: "List jobs"}
	f.StringVar(&x, "name", "", "the name")
}`
	tree, err := parser.ParseFile(token.NewFileSet(), "p.go", strings.ReplaceAll(src, `\\n`, `\n`), 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range hardcodedText(tree) {
		got = append(got, l.Value)
	}
	if want := `["all good" "it broke" "List jobs" "the name"]`; fmt.Sprint(got) != want {
		t.Fatalf("got %v, want %s", got, want)
	}
}

var (
	verbRE = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]|\\[a-z]`)
	wordRE = regexp.MustCompile(`[A-Za-z]{2,}`)
)

func hardcodedText(tree *ast.File) []*ast.BasicLit {
	var bad []*ast.BasicLit
	check := func(e ast.Expr) {
		ast.Inspect(e, func(n ast.Node) bool {
			if _, ok := n.(*ast.CallExpr); ok {
				return false // e.g. a.msg("key", ...): checked on its own
			}
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING && wordRE.MatchString(verbRE.ReplaceAllString(l.Value, "")) {
				bad = append(bad, l)
			}
			return true
		})
	}
	ast.Inspect(tree, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, _ := sel.X.(*ast.Ident)
			name := sel.Sel.Name
			switch {
			case pkg != nil && (pkg.Name == "fmt" && !strings.HasPrefix(name, "Sprint") || pkg.Name == "errors" && name == "New" || pkg.Name == "io" && name == "WriteString"):
				for _, arg := range n.Args {
					check(arg)
				}
			case strings.HasSuffix(name, "Var") || strings.HasSuffix(name, "VarP") || name == "BoolP" || name == "String":
				if len(n.Args) > 2 { // the last argument of a flag definition
					check(n.Args[len(n.Args)-1])
				}
			}
		case *ast.KeyValueExpr:
			if k, ok := n.Key.(*ast.Ident); ok && (k.Name == "Short" || k.Name == "Long" || k.Name == "Example") {
				check(n.Value)
			}
		}
		return true
	})
	return bad
}

func TestDisplayWidth(t *testing.T) {
	if got := displayWidth("名前"); got != 4 {
		t.Fatalf("名前 = %d, want 4", got)
	}
	if got := displayWidth("NAME"); got != 4 {
		t.Fatalf("NAME = %d", got)
	}
}
