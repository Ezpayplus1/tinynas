package host

import (
	"go/ast"
	"go/parser"
	"go/token"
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

// Every message of every plugin must be English in the code and have a translation
func TestTranslated(t *testing.T) {
	manifests, _ := filepath.Glob("../*/plugin.json")
	if len(manifests) < 7 {
		t.Fatal(manifests)
	}
	verb := regexp.MustCompile(`%[-+.0-9]*[a-z]`)
	message := regexp.MustCompile(`^[A-Z“][A-Za-z’']* .*[a-z.7]$`)
	for _, file := range manifests {
		dir := filepath.Dir(file)
		b, _ := os.ReadFile(file)
		head, _, ok := strings.Cut(string(b), `"i18n"`)
		if !ok || hasThai(head) {
			t.Error(file, "has no i18n part, or Thai text before it")
		}
		clear(languages)
		Translations(b)
		th := languages["th"]
		used := strings.ReplaceAll(head, `\"`, `"`)
		page, _ := os.ReadFile(dir + "/ui.html")
		if hasThai(string(page)) {
			t.Error(dir, "page has Thai text")
		}
		for _, m := range regexp.MustCompile(`"(?:name|description|label|help|open)": ("(?:[^"\\]|\\.)*")`).FindAllStringSubmatch(head, -1) {
			if s, _ := strconv.Unquote(m[1]); strings.Contains(s, " ") && !hasThai(Tr("th", s)) {
				t.Errorf("%s: no Thai for %q", file, s)
			}
		}
		sources, _ := filepath.Glob(dir + "/*.go")
		for _, src := range sources {
			if strings.HasSuffix(src, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), src, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				l, ok := n.(*ast.BasicLit)
				if !ok || l.Kind != token.STRING {
					return true
				}
				s, _ := strconv.Unquote(l.Value)
				if hasThai(s) {
					t.Errorf("%s: Thai text in the code: %q", src, s)
				}
				s = verb.ReplaceAllString(s, "7")
				used += "\x00" + s
				if message.MatchString(s) && !strings.Contains(s, "/{$}") && !strings.HasPrefix(s, "GET /") && !strings.HasPrefix(s, "POST /") && s != "Client.Timeout exceeded" && !hasThai(Tr("th", s)) {
					t.Errorf("%s: no Thai for %q", src, s)
				}
				return true
			})
		}
		used += "\x00" + strings.ReplaceAll(string(page), `\'`, "'")
		for en, out := range th.exact {
			for _, part := range slotRe.Split(en, -1) {
				if !strings.Contains(used, part) {
					t.Errorf("%s: nothing uses %q", file, en)
					break
				}
			}
			if len(slotRe.FindAllString(en, -1)) != len(slotRe.FindAllString(out, -1)) {
				t.Errorf("%s: values differ in %q", file, en)
			}
		}
		for _, m := range regexp.MustCompile(`\bT\('((?:[^'\\]|\\.)*)'\)`).FindAllStringSubmatch(string(page), -1) {
			if s := strings.ReplaceAll(m[1], `\'`, "'"); th.exact[s] == "" {
				t.Errorf("%s: no Thai for %q", dir, s)
			}
		}
	}
}

func TestLang(t *testing.T) {
	clear(languages)
	Translations([]byte(`{"i18n":{"th":{"Hello":"สวัสดี","{0} day(s) ago":"{0} วันก่อน","Last {0}":"ล่าสุด {0}"}}}`))
	r := httptest.NewRequest("GET", "/", nil)
	page := []byte(`<html lang="{{lang}}">{{t:Hello}}<script>/*i18n*/</script>`)
	if s := string(Page(r, page)); !strings.HasPrefix(s, `<html lang="en">Hello<script>const LANG="en"`) {
		t.Error(s)
	}
	r.Header.Set("X-Tinynas-Lang", "th")
	if s := string(Page(r, page)); !strings.HasPrefix(s, `<html lang="th">สวัสดี<script>const LANG="th"`) {
		t.Error(s)
	}
	r.Header.Set("X-Tinynas-Lang", "xx")
	if Lang(r) != "en" {
		t.Error("an unknown language must become English")
	}
	for _, c := range [][3]string{{"en", "Last 1 day(s) ago", "Last 1 day ago"}, {"en", "3 day(s) ago", "3 days ago"}, {"th", "Last 3 day(s) ago", "ล่าสุด 3 วันก่อน"}, {"th", "x · Hello", "x · สวัสดี"}} {
		if got := Tr(c[0], c[1]); got != c[2] {
			t.Errorf("%q: got %q", c[1], got)
		}
	}
}
