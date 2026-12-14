// Package i18n renders user-facing text in English or Japanese.
//
// The platform stores neutral data (reason codes and numbers); sentences
// are built only at display time, from two message catalogs compiled into
// the binary with //go:embed (ADR-0008). There is no silent fallback: a key
// or placeholder missing in the chosen language is an error, and the
// parity tests make sure that never ships.
package i18n

import (
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // embeds the time-zone database; Windows has no Asia/Tokyo otherwise

	"sigs.k8s.io/yaml"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
)

// Lang is a display language.
type Lang string

const (
	EN Lang = "en"
	JA Lang = "ja"
)

// Langs lists the supported languages.
func Langs() []Lang { return []Lang{EN, JA} }

//go:embed messages.en.yaml messages.ja.yaml
var files embed.FS

// Catalog holds the messages of every language.
type Catalog struct {
	msgs map[Lang]map[string]string
}

// Load parses the embedded catalogs.
func Load() (*Catalog, error) {
	c := &Catalog{msgs: map[Lang]map[string]string{}}
	for _, l := range Langs() {
		b, err := files.ReadFile("messages." + string(l) + ".yaml")
		if err != nil {
			return nil, err
		}
		m := map[string]string{}
		if err := yaml.UnmarshalStrict(b, &m); err != nil {
			return nil, fmt.Errorf("i18n: messages.%s.yaml: %w", l, err)
		}
		c.msgs[l] = m
	}
	return c, nil
}

// MustLoad is Load for program start-up and tests; the catalogs are
// embedded, so an error is a build defect.
func MustLoad() *Catalog {
	c, err := Load()
	if err != nil {
		panic(err)
	}
	return c
}

// Args are the values for a message's placeholders.
type Args map[string]any

var placeholderRE = regexp.MustCompile(`\{([a-z_]+)\}`)

// Render returns the message key in language l with its {placeholders}
// replaced. A missing key, or a placeholder with no value in args, is an
// error: Japanese output never silently falls back to English.
func (c *Catalog) Render(l Lang, key string, args Args) (string, error) {
	m, ok := c.msgs[l]
	if !ok {
		return "", fmt.Errorf("i18n: unsupported language %q", l)
	}
	tmpl, ok := m[key]
	if !ok {
		return "", fmt.Errorf("i18n: key %q missing in %s catalog", key, l)
	}
	var missing []string
	out := placeholderRE.ReplaceAllStringFunc(tmpl, func(ph string) string {
		name := ph[1 : len(ph)-1]
		v, ok := args[name]
		if !ok {
			missing = append(missing, name)
			return ph
		}
		return fmt.Sprint(v)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("i18n: %s %q: no value for %s", l, key, strings.Join(missing, ", "))
	}
	return out, nil
}

// Keys returns the keys of language l, sorted.
func (c *Catalog) Keys(l Lang) []string {
	keys := make([]string, 0, len(c.msgs[l]))
	for k := range c.msgs[l] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Raw returns the unrendered template, for tests.
func (c *Catalog) Raw(l Lang, key string) (string, bool) {
	v, ok := c.msgs[l][key]
	return v, ok
}

// Placeholders returns the sorted, de-duplicated placeholder names in tmpl:
// "{requested} of {available}" -> [available requested].
func Placeholders(tmpl string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range placeholderRE.FindAllStringSubmatch(tmpl, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

// ReasonKey is the catalog key of a reason code.
func ReasonKey(c reasons.Code) string { return "reason." + string(c) }

// ParseLang validates a --lang value.
func ParseLang(s string) (Lang, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "en":
		return EN, nil
	case "ja":
		return JA, nil
	}
	return "", fmt.Errorf("unsupported language %q (use en or ja)", s)
}

// DetectLang picks the display language: the --lang flag, then NEXUS_LANG,
// then the POSIX locale (the first non-empty of LC_ALL, LC_MESSAGES, LANG),
// then English. getenv is injected so tests do not depend on the machine.
func DetectLang(flag string, getenv func(string) string) (Lang, error) {
	if flag != "" {
		return ParseLang(flag)
	}
	if v := getenv("NEXUS_LANG"); v != "" {
		return ParseLang(v)
	}
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := getenv(k); v != "" {
			if strings.HasPrefix(strings.ToLower(v), "ja") {
				return JA, nil
			}
			return EN, nil
		}
	}
	return EN, nil
}

// Location is the time zone for displayed times. Times are stored in UTC.
// An explicit, valid TZ wins; otherwise Japanese output uses Asia/Tokyo and
// English output uses UTC.
func Location(l Lang, getenv func(string) string) *time.Location {
	if tz := getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	if l == JA {
		if loc, err := time.LoadLocation("Asia/Tokyo"); err == nil {
			return loc
		}
	}
	return time.UTC
}

// FormatTime formats t in loc, e.g. "2026-12-15 19:03:04 JST".
func FormatTime(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02 15:04:05 MST")
}

// Duration renders d (rounded down, never negative) as seconds, minutes or
// hours in language l.
func (c *Catalog) Duration(l Lang, d time.Duration) (string, error) {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return c.Render(l, "duration.seconds", Args{"n": int64(d / time.Second)})
	case d < time.Hour:
		return c.Render(l, "duration.minutes", Args{"n": int64(d / time.Minute)})
	default:
		return c.Render(l, "duration.hours", Args{"n": int64(d / time.Hour)})
	}
}
