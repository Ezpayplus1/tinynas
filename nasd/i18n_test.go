package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func hasThai(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Thai, r) })
}

// pageKeys finds T('…'), T`…${x}…` and {{t:…}}
func pageKeys(src string) (keys []string) {
	for _, m := range regexp.MustCompile(`\{\{t:(.*?)\}\}`).FindAllStringSubmatch(src, -1) {
		keys = append(keys, m[1])
	}
	for i := 0; i+2 < len(src); i++ {
		if src[i] != 'T' || i > 0 && (src[i-1] == '_' || src[i-1] == '.' || unicode.IsLetter(rune(src[i-1])) || unicode.IsDigit(rune(src[i-1]))) {
			continue
		}
		j, quote := i+1, byte('`')
		if src[j] == '(' {
			j, quote = j+1, src[j+1]
		}
		if src[j] != quote || !strings.ContainsRune("'\"`", rune(quote)) {
			continue
		}
		var b strings.Builder
		n := 0
		for j++; j < len(src) && src[j] != quote; j++ {
			switch {
			case src[j] == '\\':
				j++
				if src[j] == 'n' {
					b.WriteByte('\n')
				} else {
					b.WriteByte(src[j])
				}
			case quote == '`' && strings.HasPrefix(src[j:], "${"):
				b.WriteString("{" + strconv.Itoa(n) + "}")
				n++
				depth, inside := 1, byte(0)
				for j += 2; ; j++ {
					if c := src[j]; inside != 0 {
						if c == inside {
							inside = 0
						}
					} else if strings.ContainsRune("'\"`", rune(c)) {
						inside = c
					} else if c == '{' {
						depth++
					} else if c == '}' {
						if depth--; depth == 0 {
							break
						}
					}
				}
			default:
				b.WriteByte(src[j])
			}
		}
		keys = append(keys, b.String())
	}
	return keys
}

var pageFiles = map[string]string{"index": "index.html", "files": "files.html", "install": "install.html", "terminal": "terminal.html", "sw": "sw.js", "manifest": "app.webmanifest"}

func TestPagesTranslated(t *testing.T) {
	for lang, l := range languages() {
		for page := range l.Pages {
			if pageFiles[page] == "" {
				t.Errorf("%s has an unknown page %s", lang, page)
			}
		}
		for page, file := range pageFiles {
			b, err := os.ReadFile("web/" + file)
			if err != nil {
				t.Fatal(err)
			}
			b = withLook(b)
			if hasThai(string(b)) {
				t.Errorf("%s contains Thai text", file)
			}
			used := map[string]bool{}
			for _, k := range pageKeys(string(b)) {
				used[k] = true
				if lang == defaultLang {
					continue
				}
				if out, ok := l.Pages[page][k]; !ok || out == "" {
					t.Errorf("%s: %s has no translation for %q", lang, page, k)
				}
			}
			for k, out := range l.Pages[page] {
				if !used[k] {
					t.Errorf("%s: %s no longer uses %q", lang, page, k)
				}
				if len(slotRe.FindAllString(k, -1)) != len(slotRe.FindAllString(out, -1)) {
					t.Errorf("%s: values differ in %q", lang, k)
				}
			}
			out := string(webPage(page, b, lang))
			if strings.Contains(out, "{{t:") || strings.Contains(out, "{{lang}}") || strings.Contains(out, "/*i18n*/") {
				t.Errorf("%s: %s has something left to replace", lang, page)
			}
		}
	}
}

func goLiterals(t *testing.T, visit func(file string, n ast.Node)) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		a, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(a, func(n ast.Node) bool { visit(f, n); return true })
	}
}

func TestServerTranslated(t *testing.T) {
	var all []string
	text := func(n ast.Node) string {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
			s, _ := strconv.Unquote(l.Value)
			return s
		}
		return ""
	}
	verb := regexp.MustCompile(`%[-+.0-9]*[a-z]`)
	message := regexp.MustCompile(`^[A-Z“].* `)
	need := map[string]bool{}
	goLiterals(t, func(f string, n ast.Node) {
		if s := text(n); s != "" {
			all = append(all, verb.ReplaceAllString(strings.ReplaceAll(s, "%%", "%"), "\x00"))
			if hasThai(s) {
				t.Errorf("%s: Thai text in the code: %q", f, s)
			}
		}
		if c, ok := n.(*ast.CallExpr); ok && len(c.Args) > 0 {
			name := ""
			switch x := c.Fun.(type) {
			case *ast.SelectorExpr:
				name = x.Sel.Name
			case *ast.Ident:
				name = x.Name
			}
			if name == "New" || name == "Errorf" || name == "fail" || name == "failIn" || name == "Sprintf" {
				for _, a := range c.Args {
					if s := text(a); message.MatchString(s) {
						need[strings.ReplaceAll(verb.ReplaceAllString(s, "7"), "%%", "%")] = true
					}
				}
			}
		}
	})
	b, err := os.ReadFile("web/link.html")
	if err != nil {
		t.Fatal(err)
	}
	code := strings.Join(all, "\x00") + strings.ReplaceAll(string(b), `\'`, "'")
	for lang, l := range languages() {
		for k, out := range l.Server {
			for _, part := range slotRe.Split(k, -1) {
				if !strings.Contains(code, part) {
					t.Errorf("%s: the code no longer has %q", lang, k)
					break
				}
			}
			if len(slotRe.FindAllString(k, -1)) != len(slotRe.FindAllString(out, -1)) {
				t.Errorf("%s: values differ in %q", lang, k)
			}
		}
		if lang == "th" {
			for s := range need {
				if !hasThai(tr(lang, s)) {
					t.Errorf("no Thai for %q", s)
				}
			}
		}
	}
}

func TestTranslate(t *testing.T) {
	for _, c := range [][3]string{
		{"en", "1 day(s) left. Turn off expiry or sign in again before you leave home", "1 day left. Turn off expiry or sign in again before you leave home"},
		{"en", "Found 3 place(s). Restore the files from a backup", "Found 3 places. Restore the files from a backup"},
		{"en", "Existing data, 2 partition(s), including Windows", "Existing data, 2 partitions, including Windows"},
		{"th", "Existing data, 2 partition(s), including Windows", "มีข้อมูลเดิม 2 พาร์ทิชัน รวมถึง Windows"},
		{"th", "File not found", "ไม่พบไฟล์นี้"},
		{"th", "report.pdf", "report.pdf"},
		{"xx", "File not found", "File not found"},
	} {
		if got := tr(c[0], c[1]); got != c[2] {
			t.Errorf("%s %q: got %q want %q", c[0], c[1], got, c[2])
		}
	}
	// a problem inside a problem, and lists of problems
	for _, s := range []string{"Moved 1 of 2 items: The destination share doesn't have enough space", "WDC X1 reports: Hot, 60°C, 8 bad sector(s) moved",
		"Invalid plugin: settings pw has no options", "A UPS thing\nThe name can't be empty, too long, or contain x"} {
		if got := tr("th", s); !hasThai(got) || regexp.MustCompile(`[a-z]{4,} [a-z]{4,}`).MatchString(got) {
			t.Errorf("%q: got %q", s, got)
		}
	}
	// names of people, shares and files are never translated
	in := `{"name":"File not found","shares":["Read-only"],"error":"File not found","n":12345678901234567890,"plugins":[{"detail":"Exited","label":"Exited"}]}`
	var m map[string]any
	if err := json.Unmarshal(translateJSON("th", []byte(in)), &m); err != nil {
		t.Fatal(err)
	}
	p := m["plugins"].([]any)[0].(map[string]any)
	if m["name"] != "File not found" || m["shares"].([]any)[0] != "Read-only" || !hasThai(m["error"].(string)) || !hasThai(p["detail"].(string)) || p["label"] != "Exited" {
		t.Error(m)
	}
	if got := string(translateJSON("en", []byte(in))); got != in {
		t.Error(got)
	}
}

func TestLanguageChoice(t *testing.T) {
	a := &App{}
	r := httptest.NewRequest("GET", "/", nil)
	if a.lang(r) != "en" {
		t.Error("English must be the default")
	}
	r.Header.Set("Accept-Language", "th")
	if a.lang(r) != "en" {
		t.Error("the browser language must not change anything")
	}
	a.cfg.Lang = "th"
	if a.lang(r) != "th" || a.lang(nil) != "th" {
		t.Error("the NAS language must be used")
	}
	r.AddCookie(&http.Cookie{Name: "lang", Value: "en"})
	if a.lang(r) != "en" || a.lang(nil) != "th" {
		t.Error("a person's own choice must win, for that person only")
	}
	r = httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "lang", Value: "<x>"})
	if a.lang(r) != "th" {
		t.Error("an unknown language must be ignored")
	}
}
