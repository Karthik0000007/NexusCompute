// Command report keeps the numbers in the READMEs honest.
//
//	report tests    runs the Go unit tests, envtest and pytest, counts the
//	                results and writes bench/results/tests/<date>-<commit>/
//	report tables   rewrites the tables in README.md and README.ja.md from
//	                the newest result of every experiment
//
// The tables live between <!-- table:NAME --> and <!-- /table:NAME -->
// markers. TestReadmesAreUpToDate fails if they differ from the CSV files.
package main

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Karthik0000007/NexusCompute/internal/benchout"
)

const resultsRoot = "bench/results"

// readmes maps each generated file to its language.
var readmes = map[string]string{"README.md": "en", "README.ja.md": "ja"}

func main() {
	flag.Parse()
	var err error
	switch flag.Arg(0) {
	case "tests":
		err = runTests()
	case "tables":
		for path, lang := range readmes {
			if err = rewrite(path, lang); err != nil {
				break
			}
		}
	default:
		err = errors.New("usage: report tests | tables")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "report:", err)
		os.Exit(1)
	}
}

// ---- tables ----

type result struct {
	meta benchout.Meta
	rows []map[string]string // summary.csv
}

// latest loads the newest result of exp, by the date in its meta.json.
func latest(root, exp string) (result, error) {
	metas, err := filepath.Glob(filepath.Join(root, exp, "*", "meta.json"))
	if err != nil || len(metas) == 0 {
		return result{}, fmt.Errorf("no results for %s under %s", exp, root)
	}
	var best result
	var dir string
	for _, m := range metas {
		b, err := os.ReadFile(m)
		if err != nil {
			return result{}, err
		}
		var meta benchout.Meta
		if err := json.Unmarshal(b, &meta); err != nil {
			return result{}, fmt.Errorf("%s: %w", m, err)
		}
		if meta.DateUTC > best.meta.DateUTC {
			best.meta, dir = meta, filepath.Dir(m)
		}
	}
	f, err := os.Open(filepath.Join(dir, "summary.csv"))
	if err != nil {
		return result{}, err
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return result{}, err
	}
	for _, r := range recs[1:] {
		row := map[string]string{}
		for i, h := range recs[0] {
			row[h] = r[i]
		}
		best.rows = append(best.rows, row)
	}
	return best, nil
}

// sim reads the long-format summary of the simulated experiments.
func (r result) sim(setup, metric string, digits int) string {
	for _, row := range r.rows {
		if row["setup"] == setup && row["metric"] == metric {
			f, err := strconv.ParseFloat(row["median"], 64)
			if err != nil {
				break
			}
			return strconv.FormatFloat(f, 'f', digits, 64)
		}
	}
	return "?"
}

func (r result) setups() []string {
	var out []string
	seen := map[string]bool{}
	for _, row := range r.rows {
		if s := row["setup"]; !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

type texts struct{ en, ja string }

func (t texts) in(lang string) string {
	if lang == "ja" {
		return t.ja
	}
	return t.en
}

// caption says where a table's numbers come from.
func caption(m benchout.Meta, label texts, lang string) string {
	state := ""
	if m.Dirty {
		state = texts{" + uncommitted changes", " + 未コミットの変更"}.in(lang)
	}
	return fmt.Sprintf(texts{"*%s. %s, commit %s%s, `%s`.*", "*%s。%s、コミット %s%s、`%s`。*"}.in(lang), label.in(lang), m.DateUTC[:10], m.Commit, state, m.Command)
}

func table(header []string, rows [][]string) string {
	var b strings.Builder
	line := func(cells []string) { b.WriteString("| " + strings.Join(cells, " | ") + " |\n") }
	line(header)
	sep := make([]string, len(header))
	for i := range sep {
		sep[i] = "---:"
		if i == 0 {
			sep[i] = "---"
		}
	}
	line(sep)
	for _, r := range rows {
		line(r)
	}
	return b.String()
}

func headers(lang string, ts ...texts) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.in(lang)
	}
	return out
}

var simulated = texts{"Simulated, median of 10 seeds × 400 jobs", "シミュレーション。10 シード × 400 ジョブの中央値"}

// render returns the body of one table.
func render(root, name, lang string) (string, error) {
	r, err := latest(root, name)
	if err != nil {
		return "", err
	}
	var rows [][]string
	switch name {
	case "A":
		for _, s := range r.setups() {
			rows = append(rows, []string{"`" + s + "`", r.sim(s, "wait_median_min", 0), r.sim(s, "wait_p95_min", 0), r.sim(s, "starved", 0),
				r.sim(s, "util_gpu", 2), r.sim(s, "jain_median", 2)})
		}
		return caption(r.meta, simulated, lang) + "\n\n" + table(headers(lang, texts{"Policy", "ポリシー"}, texts{"Median wait (min)", "待ち時間の中央値（分）"},
			texts{"p95 wait (min)", "待ち時間 p95（分）"}, texts{"Jobs waiting > 4 h", "4 時間超の待ちジョブ数"}, texts{"GPU utilization", "GPU 使用率"},
			texts{"Jain's fairness index", "Jain の公平性指標"}), rows), nil
	case "B":
		for _, s := range r.setups() {
			rows = append(rows, []string{"`" + s + "`", r.sim(s, "wait_p95_min", 0), r.sim(s, "wait_median_b_min", 0), r.sim(s, "util_gpu", 2), r.sim(s, "jain_median", 2), r.sim(s, "unfinished", 1)})
		}
		return caption(r.meta, simulated, lang) + "\n\n" + table(headers(lang, texts{"Setup", "設定"}, texts{"p95 wait (min)", "待ち時間 p95（分）"},
			texts{"Median wait of tenant B (min)", "テナント B の待ち時間の中央値（分）"}, texts{"GPU utilization", "GPU 使用率"},
			texts{"Jain's fairness index", "Jain の公平性指標"}, texts{"Jobs that can never start", "開始できないジョブ数"}), rows), nil
	case "D":
		for _, s := range r.setups() {
			env, pol, _ := strings.Cut(s, "/")
			rows = append(rows, []string{"`" + env + "`", "`" + pol + "`", r.sim(s, "stranded_gpu_hours", 1), r.sim(s, "wait_p95_min", 0), r.sim(s, "util_gpu", 2)})
		}
		return caption(r.meta, simulated, lang) + "\n\n" + table(headers(lang, texts{"Trace @ cluster", "トレース @ クラスタ"}, texts{"Policy", "ポリシー"},
			texts{"Stranded GPU-hours", "断片化で使えない GPU 時間"}, texts{"p95 wait (min)", "待ち時間 p95（分）"}, texts{"GPU utilization", "GPU 使用率"}), rows), nil
	case "C":
		names := map[string]texts{
			"pod-crash":          {"Pod crash", "Pod の異常終了"},
			"controller-restart": {"Controller crash after creating a Job", "Job 作成直後のコントローラー停止"},
			"node-loss":          {"Worker node loss", "ワーカーノードの喪失"},
			"deadline":           {"Time limit exceeded", "制限時間の超過"},
		}
		dash := func(s string) string {
			if s == "" {
				return "–"
			}
			return s
		}
		for _, row := range r.rows {
			rec := "–"
			if row["recovery_median_s"] != "" {
				rec = fmt.Sprintf("%s (%s–%s)", row["recovery_median_s"], row["recovery_min_s"], row["recovery_max_s"])
			}
			rows = append(rows, []string{names[row["scenario"]].in(lang), row["passed"] + "/" + row["runs"], rec, dash(row["epochs_lost_max"]), row["duplicate_jobs_total"]})
		}
		return caption(r.meta, texts{"Measured in kind (simulated GPUs)", "kind での実測（GPU は模擬）"}, lang) + "\n\n" + table(headers(lang, texts{"Failure", "障害"},
			texts{"Runs passed", "成功した実行"}, texts{"Recovery, median (min–max), s", "復旧時間の中央値（最小–最大、秒）"},
			texts{"Checkpointed epochs lost", "失われた保存済みエポック"}, texts{"Duplicate Jobs", "重複した Job"}), rows), nil
	case "G":
		for _, row := range r.rows {
			rate, err := strconv.ParseFloat(row["match_rate"], 64)
			if err != nil {
				return "", err
			}
			races := "–" // a later mismatch can be a consequence of an earlier one
			if row["mode"] == "per-decision" {
				races = row["mismatches_with_race"]
			}
			mode := texts{"Whole run (a difference can cause later ones)", "実行全体（1 つの差が後に影響する）"}
			if row["mode"] == "per-decision" {
				mode = texts{"Each decision on its own", "判断ごとに独立"}
			}
			rows = append(rows, []string{mode.in(lang), "`" + row["policy"] + "`", row["admissions"], row["matched"], fmt.Sprintf("%.0f%%", 100*rate), races})
		}
		return caption(r.meta, texts{"One run in kind, replayed in the simulator", "kind での 1 回の実行をシミュレーターで再生"}, lang) + "\n\n" + table(headers(lang, texts{"Comparison", "比較の方法"},
			texts{"Policy", "ポリシー"}, texts{"Admissions", "割り当て数"}, texts{"Same cycle, order and node", "サイクル・順番・ノードが一致"}, texts{"Match rate", "一致率"}, texts{"Mismatches due to a read race", "読み取り中の変更による不一致"}), rows), nil
	case "tests":
		suites := map[string]texts{
			"go-unit": {"Go unit, golden and fuzz-seed tests (`make test`)", "Go の単体・ゴールデン・ファズシードテスト（`make test`）"},
			"envtest": {"Controller tests on a real API server (`make test-envtest`)", "実際の API サーバーを使うコントローラーのテスト（`make test-envtest`）"},
			"pytest":  {"Python workload tests (`make test-python`)", "Python ワークロードのテスト（`make test-python`）"},
			"e2e":     {"End to end in kind (`make e2e`)", "kind でのエンドツーエンドテスト（`make e2e`）"},
		}
		for _, row := range r.rows {
			rows = append(rows, []string{suites[row["suite"]].in(lang), row["passed"], row["failed"], row["skipped"]})
		}
		return caption(r.meta, texts{"Counts include subtests", "サブテストを含む件数"}, lang) + "\n\n" + table(headers(lang, texts{"Suite", "テスト"}, texts{"Passed", "成功"}, texts{"Failed", "失敗"}, texts{"Skipped", "スキップ"}), rows), nil
	}
	return "", fmt.Errorf("unknown table %q", name)
}

var tableRE = regexp.MustCompile(`(?s)<!-- table:(\w+) -->\n.*?<!-- /table:(\w+) -->`)

// fill replaces every marked table in text.
func fill(root, text, lang string) (string, error) {
	var firstErr error
	out := tableRE.ReplaceAllStringFunc(text, func(block string) string {
		m := tableRE.FindStringSubmatch(block)
		if m[1] != m[2] {
			firstErr = errors.Join(firstErr, fmt.Errorf("table %s is closed by %s", m[1], m[2]))
			return block
		}
		body, err := render(root, m[1], lang)
		if err != nil {
			firstErr = errors.Join(firstErr, err)
			return block
		}
		return fmt.Sprintf("<!-- table:%s -->\n%s<!-- /table:%s -->", m[1], body, m[1])
	})
	return out, firstErr
}

func rewrite(path, lang string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := fill(resultsRoot, strings.ReplaceAll(string(b), "\r\n", "\n"), lang)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(out), 0o644)
}

// ---- tests ----

type counts struct{ passed, failed, skipped int }

func runTests() error {
	suites := map[string]counts{}
	var err error
	if suites["go-unit"], err = goTest(nil, "./..."); err != nil {
		return err
	}
	assets, err := exec.Command("go", "tool", "setup-envtest", "use", os.Getenv("K8S_VER"), "-p", "path").Output()
	if err != nil {
		return fmt.Errorf("setup-envtest: %w", err)
	}
	// The same package runs in both suites; without the assets its envtest
	// cases are skipped, so count them here and not in the unit suite.
	env := []string{"KUBEBUILDER_ASSETS=" + strings.TrimSpace(string(assets))}
	if suites["envtest"], err = goTest(env, "./internal/controller/..."); err != nil {
		return err
	}
	if suites["pytest"], err = pytest("workloads/training/tests", "workloads/ja-classifier/tests"); err != nil {
		return err
	}
	if os.Getenv("E2E") == "1" {
		if suites["e2e"], err = goTest(nil, "-tags", "e2e", "-timeout", "30m", "-skip", "^TestFailure", "./tests/e2e/..."); err != nil {
			return err
		}
	}

	dir, err := benchout.Dir(resultsRoot, "tests")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(suites))
	for n := range suites {
		names = append(names, n)
	}
	rank := map[string]int{"go-unit": 0, "envtest": 1, "pytest": 2, "e2e": 3}
	sort.Slice(names, func(a, b int) bool { return rank[names[a]] < rank[names[b]] })
	rows := [][]string{{"suite", "passed", "failed", "skipped"}}
	failed := 0
	for _, n := range names {
		c := suites[n]
		failed += c.failed
		rows = append(rows, []string{n, strconv.Itoa(c.passed), strconv.Itoa(c.failed), strconv.Itoa(c.skipped)})
		fmt.Printf("%-8s %d passed, %d failed, %d skipped\n", n, c.passed, c.failed, c.skipped)
	}
	command := "make test-report"
	if os.Getenv("E2E") == "1" {
		command += " E2E=1"
	}
	if err := benchout.WriteCSV(filepath.Join(dir, "summary.csv"), rows); err != nil {
		return err
	}
	if err := benchout.WriteJSON(filepath.Join(dir, "meta.json"), benchout.NewMeta("tests", "tests", command)); err != nil {
		return err
	}
	fmt.Println("wrote", filepath.ToSlash(dir))
	if failed > 0 {
		return fmt.Errorf("%d tests failed", failed)
	}
	return nil
}

// goTest runs go test -json and counts tests and subtests. A package that
// does not build or exits without a test result is an error, not a zero.
func goTest(env []string, args ...string) (counts, error) {
	cmd := exec.Command("go", append([]string{"test", "-json", "-count=1"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	out, runErr := cmd.Output()
	var c counts
	var pkgFailed []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var e struct{ Action, Package, Test string }
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if e.Test == "" {
			if e.Action == "fail" {
				pkgFailed = append(pkgFailed, e.Package)
			}
			continue
		}
		switch e.Action {
		case "pass":
			c.passed++
		case "fail":
			c.failed++
			fmt.Fprintln(os.Stderr, "FAILED", e.Package, e.Test)
		case "skip":
			c.skipped++
		}
	}
	if err := sc.Err(); err != nil {
		return c, err
	}
	if runErr != nil && c.failed == 0 {
		return c, fmt.Errorf("go test %s: %w (packages: %s)", strings.Join(args, " "), runErr, strings.Join(pkgFailed, ", "))
	}
	return c, nil
}

var pytestRE = regexp.MustCompile(`(\d+) (passed|failed|skipped|error)`)

func pytest(paths ...string) (counts, error) {
	out, runErr := exec.Command("python", append([]string{"-m", "pytest", "-q"}, paths...)...).CombinedOutput()
	var c counts
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, m := range pytestRE.FindAllStringSubmatch(lines[len(lines)-1], -1) {
		n, _ := strconv.Atoi(m[1])
		switch m[2] {
		case "passed":
			c.passed = n
		case "skipped":
			c.skipped = n
		default:
			c.failed += n
		}
	}
	if runErr != nil && c.failed == 0 {
		return c, fmt.Errorf("pytest: %w\n%s", runErr, out)
	}
	return c, nil
}
