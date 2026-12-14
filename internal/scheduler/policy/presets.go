package policy

import (
	"fmt"
	"sort"
	"strings"
)

var orderers = map[string]func() Orderer{
	"fifo":           func() Orderer { return FIFO{} },
	"priority-aging": func() Orderer { return PriorityAging{} },
	"drf":            func() Orderer { return DRF{} },
}

var placers = map[string]func() Placer{
	"first-fit": func() Placer { return FirstFit{} },
	"best-fit":  func() Placer { return BestFit{} },
	"gpu-match": func() Placer { return GPUCountMatch{} },
}

// presets are the five named policies of SCHEDULER_DESIGN §7. The three
// FIFO-based presets share strict FIFO ordering so that Experiment D
// compares placement alone.
var presets = map[string]struct{ orderer, placer string }{
	"fifo":           {"fifo", "first-fit"},
	"priority-aging": {"priority-aging", "first-fit"},
	"drf":            {"drf", "first-fit"},
	"best-fit":       {"fifo", "best-fit"},
	"gpu-match":      {"fifo", "gpu-match"},
}

// Lookup returns a preset ("fifo", "priority-aging", "drf", "best-fit",
// "gpu-match") or a composite "<orderer>/<placer>", e.g. "drf/gpu-match".
// FIFO ordering is always strict.
func Lookup(name string) (Policy, error) {
	oName, pName := "", ""
	if p, ok := presets[name]; ok {
		oName, pName = p.orderer, p.placer
	} else if o, pl, ok := strings.Cut(name, "/"); ok {
		oName, pName = o, pl
	} else {
		return Policy{}, fmt.Errorf("unknown policy %q (presets: %s; or <orderer>/<placer>)", name, strings.Join(Names(), ", "))
	}
	newO, ok := orderers[oName]
	if !ok {
		return Policy{}, fmt.Errorf("policy %q: unknown orderer %q (have %s)", name, oName, keys(orderers))
	}
	newP, ok := placers[pName]
	if !ok {
		return Policy{}, fmt.Errorf("policy %q: unknown placer %q (have %s)", name, pName, keys(placers))
	}
	return Policy{Name: name, Orderer: newO(), Placer: newP(), Strict: oName == "fifo"}, nil
}

// Names lists the preset policy names in a fixed order.
func Names() []string {
	return []string{"fifo", "priority-aging", "drf", "best-fit", "gpu-match"}
}

func keys[V any](m map[string]V) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return strings.Join(ks, ", ")
}
