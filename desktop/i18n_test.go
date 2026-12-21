package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode"
)

var (
	catalogEntry  = regexp.MustCompile(`^\s+"([A-Za-z0-9_.]+)":\s+"((?:[^"\\]|\\.)*)",?\s*$`)
	placeholder   = regexp.MustCompile(`\{(\w+)\}`)
	literalCall   = regexp.MustCompile("\\bt\\(\\s*[\"`]([^\"`$]+)[\"`]")
	pluralCall    = regexp.MustCompile(`\btn\(\s*"([^"]+)"`)
	dynamicCall   = regexp.MustCompile("\\bt\\(\\s*`([^`$]*)\\$\\{")
	htmlKeyAttr   = regexp.MustCompile(`data-i18n(?:-[a-z-]+)?="([^"]+)"`)
	staticAttr    = regexp.MustCompile(`\s(?:aria-label|placeholder|title|alt)="`)
	bareLocaleUse = regexp.MustCompile(`toLocale\w*String\(\s*\)`)
)

func readFrontend(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("frontend/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// catalogs returns language -> key -> text parsed from the one-entry-per-line catalog.
func catalogs(t *testing.T) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	current := ""
	for _, line := range strings.Split(readFrontend(t, "i18n.js"), "\n") {
		switch strings.TrimRight(line, " ") {
		case "  en: {":
			current = "en"
		case "  es: {":
			current = "es"
		case "  },", "  }":
			current = ""
		}
		if current == "" {
			continue
		}
		if out[current] == nil {
			out[current] = map[string]string{}
		}
		if m := catalogEntry.FindStringSubmatch(line); m != nil {
			if _, dup := out[current][m[1]]; dup {
				t.Errorf("%s: duplicate key %q", current, m[1])
			}
			out[current][m[1]] = m[2]
		}
	}
	return out
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestCatalogsDefineSameKeys(t *testing.T) {
	c := catalogs(t)
	if len(c["en"]) < 100 || len(c["es"]) < 100 {
		t.Fatalf("catalog parse found en=%d es=%d keys", len(c["en"]), len(c["es"]))
	}
	for key, text := range c["en"] {
		other, ok := c["es"][key]
		if !ok {
			t.Errorf("key %q is missing in es", key)
			continue
		}
		if text == "" || other == "" {
			t.Errorf("key %q has an empty text", key)
		}
		if got, want := placeholders(other), placeholders(text); !slices.Equal(got, want) {
			t.Errorf("key %q placeholders: es %v, en %v", key, got, want)
		}
	}
	for key := range c["es"] {
		if _, ok := c["en"][key]; !ok {
			t.Errorf("key %q is missing in en", key)
		}
	}
}

func placeholders(text string) []string {
	var names []string
	for _, m := range placeholder.FindAllStringSubmatch(text, -1) {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return names
}

func readFrontendApp(t *testing.T) string {
	t.Helper()
	var buf strings.Builder
	err := filepath.WalkDir("frontend/app", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".js" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		buf.Write(data)
		buf.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestFrontendUsesOnlyCatalogKeys(t *testing.T) {
	en := catalogs(t)["en"]
	app := readFrontendApp(t)
	html := readFrontend(t, "index.html")

	for _, m := range literalCall.FindAllStringSubmatch(app, -1) {
		if _, ok := en[m[1]]; !ok {
			t.Errorf("app.js uses t(%q), which is not in the catalog", m[1])
		}
	}
	for _, m := range pluralCall.FindAllStringSubmatch(app, -1) {
		for _, form := range []string{".one", ".other"} {
			if _, ok := en[m[1]+form]; !ok {
				t.Errorf("app.js uses tn(%q), but %q is not in the catalog", m[1], m[1]+form)
			}
		}
	}
	for _, m := range dynamicCall.FindAllStringSubmatch(app, -1) {
		if !slices.ContainsFunc(keys(en), func(k string) bool { return strings.HasPrefix(k, m[1]) }) {
			t.Errorf("app.js builds keys with prefix %q, which no catalog key has", m[1])
		}
	}
	for _, m := range htmlKeyAttr.FindAllStringSubmatch(html, -1) {
		if _, ok := en[m[1]]; !ok {
			t.Errorf("index.html uses key %q, which is not in the catalog", m[1])
		}
	}
	if bareLocaleUse.MatchString(app) {
		t.Error("app.js formats with the system locale; use formatNumber or formatDate")
	}
}

// TestIndexTextIsTranslated fails when index.html shows text that i18n.js does not fill.
func TestIndexTextIsTranslated(t *testing.T) {
	html := readFrontend(t, "index.html")
	if staticAttr.MatchString(html) {
		t.Error("index.html has a static aria-label, placeholder, or title; use a data-i18n-* attribute")
	}
	voids := map[string]bool{"meta": true, "link": true, "input": true, "br": true, "img": true}
	type open struct {
		name         string
		exempt, skip bool
	}
	var stack []open
	for rest := html; rest != ""; {
		lt := strings.IndexByte(rest, '<')
		if lt < 0 {
			break
		}
		if text := rest[:lt]; hasLetter(text) {
			if len(stack) == 0 || !stack[len(stack)-1].exempt {
				t.Errorf("index.html text %q is not driven by data-i18n", strings.TrimSpace(text))
			}
		}
		rest = rest[lt:]
		gt := strings.IndexByte(rest, '>')
		if gt < 0 {
			break
		}
		tag := rest[1:gt]
		rest = rest[gt+1:]
		switch {
		case strings.HasPrefix(tag, "!") || strings.HasPrefix(tag, "?"):
		case strings.HasPrefix(tag, "/"):
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			name := strings.ToLower(strings.Fields(tag)[0])
			if voids[name] || strings.HasSuffix(tag, "/") {
				continue
			}
			// translate="no" covers a whole subtree; data-i18n covers its own text.
			skip := strings.Contains(tag, `translate="no"`) || len(stack) > 0 && stack[len(stack)-1].skip
			exempt := skip || strings.Contains(tag, "data-i18n=")
			stack = append(stack, open{name: name, exempt: exempt, skip: skip})
			if name == "script" || name == "style" {
				end := strings.Index(rest, "</"+name+">")
				if end >= 0 {
					rest = rest[end:]
				}
			}
		}
	}
}

func hasLetter(text string) bool {
	return strings.IndexFunc(text, unicode.IsLetter) >= 0
}

func TestIndexTranslatedElementsAreLeaves(t *testing.T) {
	// i18n.js replaces textContent, so a data-i18n element must not hold child elements.
	html := readFrontend(t, "index.html")
	nested := regexp.MustCompile(`(?s)<(\w+)[^>]*\sdata-i18n="[^"]+"[^>]*>[^<]*<[a-z]`)
	for _, m := range nested.FindAllString(html, -1) {
		t.Errorf("data-i18n element holds a child element: %.80s", m)
	}
}

func TestActiveCapacityCopyIsBilingual(t *testing.T) {
	c := catalogs(t)
	for lang, want := range map[string]string{"en": "{used} of {max} running", "es": "{used} de {max} en ejecución"} {
		if got := c[lang]["active.capacity"]; got != want {
			t.Errorf("%s active.capacity = %q, want %q", lang, got, want)
		}
	}
}
