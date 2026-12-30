package catalog

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func mustDate(t *testing.T, s string) Date {
	t.Helper()
	d, err := ParseDate(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func byName(t *testing.T, name string) Endpoint {
	t.Helper()
	for _, e := range All {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("endpoint %q not found", name)
	return Endpoint{}
}

func TestChunks_StepsMax28NewestFirst(t *testing.T) {
	from, to := mustDate(t, "2026-01-01"), mustDate(t, "2026-03-01")
	ch := Chunks(byName(t, "steps"), from, to)
	if got := ch[0][0].String() + ".." + ch[0][1].String(); got != "2026-02-02..2026-03-01" {
		t.Fatalf("first chunk = %s", got)
	}
	if ch[len(ch)-1][0] != from {
		t.Fatalf("last chunk must start at from, got %v", ch[len(ch)-1])
	}
	for i, c := range ch {
		if span := int(c[1].t().Sub(c[0].t()).Hours()/24) + 1; span > 28 {
			t.Fatalf("chunk %d spans %d days", i, span)
		}
		if i > 0 && c[1].AddDays(1) != ch[i-1][0] {
			t.Fatalf("chunk %d not contiguous with previous", i)
		}
	}
}

func TestChunks_SingleDayDaily(t *testing.T) {
	d := mustDate(t, "2026-12-01")
	ch := Chunks(byName(t, "sleep"), d, d)
	if len(ch) != 1 || ch[0] != [2]Date{d, d} {
		t.Fatalf("got %v", ch)
	}
	three := Chunks(byName(t, "sleep"), d.AddDays(-2), d)
	if len(three) != 3 || three[0][0] != d {
		t.Fatalf("daily chunks = %v", three)
	}
}

func TestChunks_StaticAndEmpty(t *testing.T) {
	d := mustDate(t, "2026-12-01")
	if ch := Chunks(byName(t, "profile"), d, d); len(ch) != 1 {
		t.Fatalf("static chunks = %v", ch)
	}
	if ch := Chunks(byName(t, "steps"), d, d.AddDays(-1)); ch != nil {
		t.Fatalf("expected none, got %v", ch)
	}
}

func TestRawKey(t *testing.T) {
	f, to := mustDate(t, "2026-11-01"), mustDate(t, "2026-12-01")
	if k := byName(t, "profile").RawKey(f, to); k != "-" {
		t.Fatal(k)
	}
	if k := byName(t, "sleep").RawKey(to, to); k != "2026-12-01" {
		t.Fatal(k)
	}
	if k := byName(t, "steps").RawKey(f, to); k != "2026-11-01..2026-12-01" {
		t.Fatal(k)
	}
}

func TestDate(t *testing.T) {
	d := mustDate(t, "2026-02-28")
	if d.AddDays(1).String() != "2026-03-01" || d.AddDays(-28).String() != "2026-01-31" {
		t.Fatal("AddDays wrong")
	}
	if !d.Before(d.AddDays(1)) || d.Before(d) {
		t.Fatal("Before wrong")
	}
	if _, err := ParseDate("nope"); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestRequest_PathsMatchOpenAPI(t *testing.T) {
	// Every GET path of Garmin's OpenAPI document with its query parameter names.
	raw, err := os.ReadFile("testdata/api_paths.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string][]string
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	type tmpl struct {
		re     *regexp.Regexp
		params map[string]bool
	}
	var tmpls []tmpl
	for p, v := range spec {
		pat := regexp.QuoteMeta(p)
		pat = regexp.MustCompile(`\\\{[^}]*\\\}`).ReplaceAllString(pat, "[^/]+")
		m := map[string]bool{}
		for _, q := range v {
			m[q] = true
		}
		tmpls = append(tmpls, tmpl{regexp.MustCompile("^" + pat + "$"), m})
	}
	from, to := mustDate(t, "2026-11-01"), mustDate(t, "2026-12-01")
	if len(All) != 21 {
		t.Fatalf("expected 21 endpoints, got %d", len(All))
	}
	for _, e := range All {
		path, q := e.Request(from, to)
		if strings.Contains(path, "{") {
			t.Errorf("%s: unsubstituted path %s", e.Name, path)
		}
		var found *tmpl
		for i := range tmpls {
			if tmpls[i].re.MatchString(path) {
				found = &tmpls[i]
			}
		}
		if found == nil {
			t.Errorf("%s: path %s not in OpenAPI", e.Name, path)
			continue
		}
		for k := range q {
			if !found.params[k] {
				t.Errorf("%s: query param %s not in OpenAPI", e.Name, k)
			}
		}
	}
}
