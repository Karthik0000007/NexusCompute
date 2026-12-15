// Command gendash builds the English and Japanese Grafana dashboards from
// deploy/grafana/source.yaml. The two files differ only in their text.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"
)

// Langs are the generated languages.
var Langs = []string{"en", "ja"}

// text holds one string per language.
type text map[string]string

type target struct {
	Expr   string `json:"expr"`
	Legend string `json:"legend"`
}

type panel struct {
	Type        string   `json:"type"`
	Width       int      `json:"width"`
	Height      int      `json:"height"`
	Unit        string   `json:"unit"`
	Title       text     `json:"title"`
	Description text     `json:"description"`
	Targets     []target `json:"targets"`
}

type source struct {
	UID         string  `json:"uid"`
	Title       text    `json:"title"`
	Description text    `json:"description"`
	Refresh     string  `json:"refresh"`
	From        string  `json:"from"`
	Panels      []panel `json:"panels"`
}

func main() {
	dir := flag.String("dir", "deploy/grafana", "directory with source.yaml; dashboards go to <dir>/<lang>/nexus.json")
	flag.Parse()
	if err := run(*dir); err != nil {
		fmt.Fprintln(os.Stderr, "gendash:", err)
		os.Exit(1)
	}
}

func run(dir string) error {
	src, err := load(filepath.Join(dir, "source.yaml"))
	if err != nil {
		return err
	}
	for _, lang := range Langs {
		b, err := render(src, lang)
		if err != nil {
			return err
		}
		out := filepath.Join(dir, lang, "nexus.json")
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", filepath.ToSlash(out))
	}
	return nil
}

func load(path string) (*source, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s source
	if err := yaml.UnmarshalStrict(raw, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

// in returns the text for lang. A missing translation is an error: the
// Japanese dashboard never falls back to English.
func (t text) in(lang, what string) (string, error) {
	if t[lang] == "" {
		return "", fmt.Errorf("%s has no %q text", what, lang)
	}
	return t[lang], nil
}

type obj = map[string]any

// render builds one dashboard as classic Grafana dashboard JSON.
func render(s *source, lang string) ([]byte, error) {
	title, err := s.Title.in(lang, "dashboard title")
	if err != nil {
		return nil, err
	}
	desc, err := s.Description.in(lang, "dashboard description")
	if err != nil {
		return nil, err
	}
	ds := obj{"type": "prometheus", "uid": "nexus-prometheus"}
	var panels []obj
	x, y, rowHeight := 0, 0, 0
	for i, p := range s.Panels {
		what := fmt.Sprintf("panel %d", i+1)
		pt, err := p.Title.in(lang, what+" title")
		if err != nil {
			return nil, err
		}
		pd, err := p.Description.in(lang, what+" description")
		if err != nil {
			return nil, err
		}
		// Panels flow left to right and wrap at Grafana's 24 columns.
		if x+p.Width > 24 {
			x, y, rowHeight = 0, y+rowHeight, 0
		}
		rowHeight = max(rowHeight, p.Height)
		var targets []obj
		for j, t := range p.Targets {
			q := obj{"refId": string(rune('A' + j)), "expr": t.Expr, "datasource": ds}
			if t.Legend != "" {
				q["legendFormat"] = t.Legend
			}
			targets = append(targets, q)
		}
		defaults := obj{"min": 0}
		if p.Unit != "" {
			defaults["unit"] = p.Unit
		}
		options := obj{}
		if p.Type == "stat" {
			options["reduceOptions"] = obj{"calcs": []string{"lastNotNull"}, "fields": "", "values": false}
		}
		panels = append(panels, obj{
			"id": i + 1, "type": p.Type, "title": pt, "description": pd, "datasource": ds,
			"gridPos":     obj{"x": x, "y": y, "w": p.Width, "h": p.Height},
			"fieldConfig": obj{"defaults": defaults, "overrides": []any{}},
			"options":     options, "targets": targets,
		})
		x += p.Width
	}
	tz := "utc"
	if lang == "ja" {
		tz = "Asia/Tokyo"
	}
	b, err := json.MarshalIndent(obj{
		"uid": s.UID + "-" + lang, "title": title, "description": desc,
		"tags": []string{"nexuscompute", lang}, "timezone": tz, "schemaVersion": 41,
		"editable": false, "graphTooltip": 1, "refresh": s.Refresh,
		"time": obj{"from": s.From, "to": "now"}, "panels": panels,
	}, "", "  ")
	return append(b, '\n'), err
}
