package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/Karthik0000007/NexusCompute/internal/metrics"
)

const dir = "../../deploy/grafana"

// The committed dashboards must be what gendash produces from source.yaml.
func TestDashboardsAreUpToDate(t *testing.T) {
	src, err := load(filepath.Join(dir, "source.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range Langs {
		want, err := render(src, lang)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, lang, "nexus.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s/nexus.json is out of date; run `make dashboards`", lang)
		}
	}
}

// The two dashboards are identical once their text is removed, and every
// text really is translated.
func TestDashboardParity(t *testing.T) {
	var ds [2]map[string]any
	for i, lang := range Langs {
		raw, err := os.ReadFile(filepath.Join(dir, lang, "nexus.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &ds[i]); err != nil {
			t.Fatal(err)
		}
	}
	japanese := regexp.MustCompile(`[\p{Hiragana}\p{Katakana}\p{Han}]`)
	texts := func(d map[string]any) []string {
		var out []string
		take := func(m map[string]any) {
			for _, k := range []string{"title", "description"} {
				out = append(out, m[k].(string))
				delete(m, k)
			}
		}
		take(d)
		for _, p := range d["panels"].([]any) {
			take(p.(map[string]any))
		}
		for _, k := range []string{"uid", "tags", "timezone"} {
			delete(d, k)
		}
		return out
	}
	en, ja := texts(ds[0]), texts(ds[1])
	for i := range ja {
		if !japanese.MatchString(ja[i]) {
			t.Errorf("ja text %d has no Japanese: %q", i, ja[i])
		}
		if japanese.MatchString(en[i]) {
			t.Errorf("en text %d has Japanese: %q", i, en[i])
		}
	}
	if !reflect.DeepEqual(ds[0], ds[1]) {
		t.Error("the dashboards differ in more than their text")
	}
}

// Every metric a panel queries must be one the manager exports.
func TestQueriesUseExportedMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	descs := make(chan *prometheus.Desc, 100)
	metrics.New(recorder{reg, descs})
	close(descs)
	exported := map[string]bool{}
	fq := regexp.MustCompile(`fqName: "([^"]+)"`)
	for d := range descs {
		exported[fq.FindStringSubmatch(d.String())[1]] = true
	}
	src, err := load(filepath.Join(dir, "source.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`\bnexus_[a-z_]+`)
	for _, p := range src.Panels {
		for _, q := range p.Targets {
			found := name.FindAllString(q.Expr, -1)
			if len(found) == 0 {
				t.Errorf("%s: no nexus_ metric in %q", p.Title["en"], q.Expr)
			}
			for _, n := range found {
				base := n
				for _, suffix := range []string{"_bucket", "_sum", "_count"} {
					base = strings.TrimSuffix(base, suffix)
				}
				if !exported[base] {
					t.Errorf("%s: %s is not exported", p.Title["en"], n)
				}
			}
		}
	}
}

func TestMissingTranslationIsAnError(t *testing.T) {
	s := &source{Title: text{"en": "x", "ja": "x"}, Description: text{"en": "x"}}
	if _, err := render(s, "ja"); err == nil {
		t.Fatal("want an error for a missing Japanese description")
	}
}

// recorder is a Registerer that also collects every metric description.
type recorder struct {
	*prometheus.Registry
	descs chan *prometheus.Desc
}

func (r recorder) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		c.Describe(r.descs)
	}
	r.Registry.MustRegister(cs...)
}
