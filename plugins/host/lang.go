package host

import (
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A plugin is written in English. The i18n part of its plugin.json holds the translations: TinyNAS uses them for the name,
// the settings and the status, and the functions here use them for the plugin's own pages and error messages.

const defaultLang = "en"

type phrase struct {
	parts []string
	out   string
}

type language struct {
	exact map[string]string
	list  []phrase
}

var (
	languages = map[string]language{}
	locales   = map[string]string{"en": "en-GB", "th": "th-TH"}
	slotRe    = regexp.MustCompile(`\{\d+\}`)
	pluralRe  = regexp.MustCompile(`(^|[^\d.,])([\d.,]+)((?: [A-Za-z-]+){1,3})\(s\)`)
	textRe    = regexp.MustCompile(`\{\{t:(.*?)\}\}`)
)

// Translations reads the i18n part of plugin.json, which the plugin embeds
func Translations(manifest []byte) {
	var m struct {
		I18n map[string]map[string]string `json:"i18n"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		log.Fatal(err)
	}
	for lang, dict := range m.I18n {
		l := language{exact: dict}
		for en, out := range dict {
			if parts := slotRe.Split(en, -1); len(parts) > 1 {
				l.list = append(l.list, phrase{parts, out})
			}
		}
		weigh := func(x phrase) int { return len(strings.Join(x.parts, "")) }
		slices.SortFunc(l.list, func(a, b phrase) int { return weigh(b) - weigh(a) })
		languages[lang] = l
	}
}

// Lang is the language of the person who sent the request. TinyNAS puts it in a header
func Lang(r *http.Request) string {
	if l := r.Header.Get("X-Tinynas-Lang"); languages[l].exact != nil {
		return l
	}
	return defaultLang
}

func (x phrase) match(s string) ([]string, bool) {
	n := len(x.parts)
	if len(s) < len(x.parts[0])+len(x.parts[n-1]) || !strings.HasPrefix(s, x.parts[0]) || !strings.HasSuffix(s, x.parts[n-1]) {
		return nil, false
	}
	s = s[len(x.parts[0]) : len(s)-len(x.parts[n-1])]
	var vals []string
	for _, p := range x.parts[1 : n-1] {
		v, rest, ok := strings.Cut(s, p)
		if !ok {
			return nil, false
		}
		vals, s = append(vals, v), rest
	}
	return append(vals, s), true
}

func (l language) tr(s string, left int) string {
	if out, ok := l.exact[s]; ok || left == 0 {
		if ok {
			return out
		}
		return s
	}
	for _, sep := range []string{"\n", " · "} { // several messages joined together
		if strings.Contains(s, sep) {
			items := strings.Split(s, sep)
			for i := range items {
				items[i] = l.tr(items[i], left-1)
			}
			return strings.Join(items, sep)
		}
	}
	for _, x := range l.list {
		if vals, ok := x.match(s); ok {
			return slotRe.ReplaceAllStringFunc(x.out, func(m string) string {
				if n, _ := strconv.Atoi(m[1 : len(m)-1]); n < len(vals) {
					return l.tr(vals[n], left-1)
				}
				return m
			})
		}
	}
	return s
}

// Tr translates a finished message, and turns "1 file(s)" into "1 file"
func Tr(lang, s string) string {
	return pluralRe.ReplaceAllStringFunc(languages[lang].tr(s, 4), func(m string) string {
		x := pluralRe.FindStringSubmatch(m)
		if x[2] == "1" {
			return x[1] + x[2] + x[3]
		}
		return x[1] + x[2] + x[3] + "s"
	})
}

// Reply sends v or the error as JSON. The strings under these keys are messages and get translated
func Reply(w http.ResponseWriter, r *http.Request, v any, err error, messages ...string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	b, _ := json.Marshal(v)
	var x any
	if json.Unmarshal(b, &x) != nil {
		return
	}
	lang := Lang(r)
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for k, x := range v {
				if s, ok := x.(string); ok && (k == "error" || slices.Contains(messages, k)) {
					v[k] = Tr(lang, s)
				} else {
					walk(x)
				}
			}
		}
	}
	walk(x)
	json.NewEncoder(w).Encode(x)
}

const script = `,T=(s,...v)=>{const k=s.raw?s.reduce((a,x,i)=>a+'{'+(i-1)+'}'+x):s;return(L[k]||k).replace(/\{(\d+)\}/g,(_,i)=>v[i]).replace(/(^|[^\d.,])([\d.,]+)((?: [A-Za-z-]+){1,3})\(s\)/g,(_,a,n,w)=>a+n+w+(n==='1'?'':'s'))};`

// Page fills in the language: {{lang}}, {{t:English text}}, and /*i18n*/ which becomes T() for the page's script
func Page(r *http.Request, page []byte) []byte {
	lang := Lang(r)
	dict := languages[lang].exact
	if dict == nil {
		dict = map[string]string{}
	}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	locale := locales[lang]
	if locale == "" {
		locale = lang
	}
	s := strings.Replace(string(page), "/*i18n*/", "const LANG="+js(lang)+",LOCALE="+js(locale)+",L="+js(dict)+script, 1)
	s = textRe.ReplaceAllStringFunc(s, func(m string) string {
		en := m[len("{{t:") : len(m)-2]
		if out := dict[en]; out != "" {
			return out
		}
		return en
	})
	return []byte(strings.ReplaceAll(s, "{{lang}}", lang))
}
