package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadmesAreUpToDate fails if a README table differs from the newest
// committed result. Fix: make tables.
func TestReadmesAreUpToDate(t *testing.T) {
	root := filepath.Join("..", "..")
	var names []string
	for path, lang := range readmes {
		b, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(b), "\r\n", "\n")
		var here []string
		for _, m := range tableRE.FindAllStringSubmatch(text, -1) {
			here = append(here, m[1])
		}
		if len(here) == 0 {
			t.Errorf("%s has no generated tables", path)
		}
		if names == nil {
			names = here
		} else if strings.Join(names, " ") != strings.Join(here, " ") {
			t.Errorf("the READMEs show different tables: %v and %v", names, here)
		}
		want, err := fill(filepath.Join(root, resultsRoot), text, lang)
		if err != nil {
			t.Fatal(err)
		}
		if text != want {
			t.Errorf("%s: tables are out of date (run make tables)", path)
		}
	}
}

func TestLatestUsesTheDateInMeta(t *testing.T) {
	root := t.TempDir()
	for dir, date := range map[string]string{"2026-12-15-aaaaaaa": "2026-12-15T18:00:00Z", "2026-12-15-fffffff": "2026-12-15T09:00:00Z"} {
		d := filepath.Join(root, "A", dir)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		meta := `{"date_utc":"` + date + `","commit":"` + dir[11:] + `"}`
		if err := os.WriteFile(filepath.Join(d, "meta.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "summary.csv"), []byte("setup,metric,median\nfifo,starved,"+dir[8:10]+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := latest(root, "A")
	if err != nil {
		t.Fatal(err)
	}
	if r.meta.Commit != "aaaaaaa" || r.sim("fifo", "starved", 0) != "15" {
		t.Fatalf("%+v", r)
	}
	if got := r.sim("fifo", "no-such-metric", 0); got != "?" {
		t.Fatalf("missing metric shown as %q", got)
	}
}
