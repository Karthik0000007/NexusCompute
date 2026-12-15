// Package benchout writes benchmark results in the layout of
// docs/BENCHMARK_PLAN.md: bench/results/<EXP>/<date>-<commit>/ with CSV
// files and a meta.json that says how the numbers were produced.
package benchout

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Hardware is the development machine all committed results come from.
const Hardware = "Intel Core i5-12500H, RTX 3050 Laptop GPU (unused), 7.7 GB RAM, Windows 11 + WSL2 (Docker Desktop 29.2.0)"

// Meta describes one run of one experiment.
type Meta struct {
	Experiment  string            `json:"experiment"`
	Environment string            `json:"environment"` // "simulated" or "kind"
	DateUTC     string            `json:"date_utc"`
	Command     string            `json:"command"`
	Commit      string            `json:"commit"`
	Dirty       bool              `json:"dirty"` // the tree had uncommitted changes
	GoVersion   string            `json:"go_version"`
	OSArch      string            `json:"os_arch"`
	Hardware    string            `json:"hardware"`
	Versions    map[string]string `json:"versions,omitempty"`
	Details     map[string]any    `json:"details,omitempty"`
}

// NewMeta fills in everything that can be read from the environment.
func NewMeta(exp, environment, command string) Meta {
	commit, dirty := GitState()
	return Meta{
		Experiment: exp, Environment: environment, Command: command, Commit: commit, Dirty: dirty,
		DateUTC:   time.Now().UTC().Format(time.RFC3339),
		GoVersion: runtime.Version(), OSArch: runtime.GOOS + "/" + runtime.GOARCH, Hardware: Hardware,
	}
}

// GitState returns the short commit and whether the tree has other changes
// than benchmark results and the READMEs generated from them (otherwise
// the first experiment would make the next one look dirty).
func GitState() (string, bool) {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "nogit", true
	}
	st, _ := exec.Command("git", "status", "--porcelain", "--", ":/", ":(top,exclude)bench/results", ":(top,exclude)README.md", ":(top,exclude)README.ja.md").Output()
	return strings.TrimSpace(string(out)), len(strings.TrimSpace(string(st))) > 0
}

// Dir creates and returns <root>/<exp>/<date>-<commit>.
func Dir(root, exp string) (string, error) {
	commit, _ := GitState()
	dir := filepath.Join(root, exp, time.Now().UTC().Format("2006-01-02")+"-"+commit)
	return dir, os.MkdirAll(dir, 0o755)
}

// WriteCSV writes rows, the first of which is the header.
func WriteCSV(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.WriteAll(rows); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// WriteJSON writes v as indented JSON.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// MedianMinMax summarizes xs; all zero for an empty slice.
func MedianMinMax(xs []float64) (median, lo, hi float64) {
	if len(xs) == 0 {
		return 0, 0, 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	median = s[n/2]
	if n%2 == 0 {
		median = (s[n/2-1] + s[n/2]) / 2
	}
	return median, s[0], s[n-1]
}
