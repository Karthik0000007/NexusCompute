package i18n

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
)

// asciiAllowed lists Japanese values that may be pure ASCII because the
// term is the same in both languages.
var asciiAllowed = map[string]bool{
	"resource.gpu": true,
	"resource.cpu": true,
}

func TestCatalogParity(t *testing.T) {
	c := MustLoad()
	en, ja := c.Keys(EN), c.Keys(JA)
	if !reflect.DeepEqual(en, ja) {
		t.Fatalf("key sets differ:\n only en: %v\n only ja: %v", diff(en, ja), diff(ja, en))
	}
	for _, k := range en {
		ev, _ := c.Raw(EN, k)
		jv, _ := c.Raw(JA, k)
		if strings.TrimSpace(ev) == "" || strings.TrimSpace(jv) == "" {
			t.Errorf("%s: empty value", k)
		}
		if pe, pj := Placeholders(ev), Placeholders(jv); !reflect.DeepEqual(pe, pj) {
			t.Errorf("%s: placeholders differ: en %v, ja %v", k, pe, pj)
		}
		if !utf8.ValidString(jv) {
			t.Errorf("%s: ja value is not valid UTF-8", k)
		}
		if !asciiAllowed[k] && isASCII(jv) {
			t.Errorf("%s: ja value %q is ASCII only; untranslated?", k, jv)
		}
	}
}

func TestEveryReasonHasMessages(t *testing.T) {
	c := MustLoad()
	for _, l := range Langs() {
		for _, code := range reasons.All() {
			if _, ok := c.Raw(l, ReasonKey(code)); !ok {
				t.Errorf("%s: no message for reason %s", l, code)
			}
		}
	}
}

func TestRenderNeverFallsBack(t *testing.T) {
	c := MustLoad()
	if _, err := c.Render(JA, "no.such.key", nil); err == nil {
		t.Fatal("missing key must be an error, not English text")
	}
	if _, err := c.Render(JA, "reason.Admitted", Args{"node": "n1"}); err == nil {
		t.Fatal("missing placeholder value must be an error")
	}
	if _, err := c.Render("fr", "reason.Admitted", nil); err == nil {
		t.Fatal("unsupported language must be an error")
	}
	got, err := c.Render(JA, "reason.Admitted", Args{"node": "nexus-worker", "attempt": 2})
	if err != nil {
		t.Fatal(err)
	}
	if want := "ノード nexus-worker への割り当てが決まりました（試行 2 回目）。"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPlaceholders(t *testing.T) {
	got := Placeholders("{b} and {a}, again {b}; not {Upper}")
	if want := []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestDetectLang(t *testing.T) {
	cases := []struct {
		name string
		flag string
		env  map[string]string
		want Lang
		err  bool
	}{
		{"default", "", nil, EN, false},
		{"flag wins", "ja", map[string]string{"NEXUS_LANG": "en", "LANG": "en_US.UTF-8"}, JA, false},
		{"bad flag", "fr", nil, "", true},
		{"NEXUS_LANG", "", map[string]string{"NEXUS_LANG": "ja", "LANG": "en_US.UTF-8"}, JA, false},
		{"LANG ja", "", map[string]string{"LANG": "ja_JP.UTF-8"}, JA, false},
		{"LC_ALL beats LANG", "", map[string]string{"LC_ALL": "C", "LANG": "ja_JP.UTF-8"}, EN, false},
		{"LC_MESSAGES beats LANG", "", map[string]string{"LC_MESSAGES": "ja_JP.UTF-8", "LANG": "en_US.UTF-8"}, JA, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DetectLang(tc.flag, func(k string) string { return tc.env[k] })
			if (err != nil) != tc.err {
				t.Fatalf("err = %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTimeIsStoredUTCAndShownInJST(t *testing.T) {
	stored := time.Date(2026, 12, 15, 10, 3, 4, 0, time.UTC)
	none := func(string) string { return "" }

	if got := FormatTime(stored, Location(JA, none)); got != "2026-12-15 19:03:04 JST" {
		t.Fatalf("ja: %s", got)
	}
	if got := FormatTime(stored, Location(EN, none)); got != "2026-12-15 10:03:04 UTC" {
		t.Fatalf("en: %s", got)
	}
	tz := func(k string) string {
		if k == "TZ" {
			return "Asia/Tokyo"
		}
		return ""
	}
	if got := FormatTime(stored, Location(EN, tz)); got != "2026-12-15 19:03:04 JST" {
		t.Fatalf("en with TZ: %s", got)
	}
}

func TestDuration(t *testing.T) {
	c := MustLoad()
	cases := []struct {
		d      time.Duration
		en, ja string
	}{
		{-time.Second, "0s", "0秒"},
		{42 * time.Second, "42s", "42秒"},
		{150 * time.Second, "2 min", "2分"},
		{3*time.Hour + time.Minute, "3 h", "3時間"},
	}
	for _, tc := range cases {
		if got, _ := c.Duration(EN, tc.d); got != tc.en {
			t.Errorf("en %v: %q", tc.d, got)
		}
		if got, _ := c.Duration(JA, tc.d); got != tc.ja {
			t.Errorf("ja %v: %q", tc.d, got)
		}
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func diff(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	return out
}
