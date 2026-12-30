package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Everything in the code is written in English. lang/<code>.json holds the translations, and adding a file there adds a language.
// Keys are the English text with {0}, {1} where values go. The value may use the same numbers in another order.

//go:embed lang/*.json
var langFS embed.FS

const (
	defaultLang = "en"
	langCookie  = "lang" // set by the pages, so each browser can differ from the NAS language
	langHeader  = "X-Tinynas-Lang"
)

type language struct {
	Name   string                       `json:"name"`
	Locale string                       `json:"locale"`
	Server map[string]string            `json:"server"`
	Pages  map[string]map[string]string `json:"pages"`

	server *phrases
}

var languages = sync.OnceValue(func() map[string]*language {
	out := map[string]*language{defaultLang: {Name: "English", Locale: "en-GB"}}
	files, _ := langFS.ReadDir("lang")
	for _, f := range files {
		b, _ := langFS.ReadFile("lang/" + f.Name())
		l := &language{}
		if err := json.Unmarshal(b, l); err != nil {
			panic(f.Name() + ": " + err.Error())
		}
		l.server = newPhrases(l.Server)
		out[strings.TrimSuffix(f.Name(), ".json")] = l
	}
	return out
})

// ---- translating messages ----

type phrase struct {
	parts []string // text around the values
	out   string
}

type phrases struct {
	exact map[string]string
	list  []phrase
	also  *phrases // tried when nothing here fits: a plugin's words first, then those of TinyNAS
}

var slotRe = regexp.MustCompile(`\{(\d+)\}`)

func newPhrases(m map[string]string) *phrases {
	p := &phrases{exact: m}
	for en, out := range m {
		if parts := slotRe.Split(en, -1); len(parts) > 1 {
			p.list = append(p.list, phrase{parts, out})
		}
	}
	weigh := func(x phrase) int { return len(strings.Join(x.parts, "")) }
	slices.SortFunc(p.list, func(a, b phrase) int { // the most specific first
		if d := weigh(b) - weigh(a); d != 0 {
			return d
		}
		return strings.Compare(a.out, b.out)
	})
	return p
}

func (x phrase) match(s string) ([]string, bool) {
	n := len(x.parts)
	s, ok := strings.CutPrefix(s, x.parts[0])
	if !ok {
		return nil, false
	}
	s, ok = strings.CutSuffix(s, x.parts[n-1])
	if !ok {
		return nil, false
	}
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

// tr translates a finished message. Values inside it can be messages too, such as the cause of an error.
func (p *phrases) tr(s string) string { return p.deep(s, maxDepth) }

const maxDepth = 4

func (p *phrases) deep(s string, left int) string {
	if p == nil || s == "" || left == 0 {
		return s
	}
	for q := p; q != nil; q = q.also {
		if out, ok := q.exact[s]; ok {
			return out
		}
	}
	for _, sep := range []string{"\n", " · "} { // several messages joined together
		if strings.Contains(s, sep) {
			items := strings.Split(s, sep)
			for i := range items {
				items[i] = p.deep(items[i], left-1)
			}
			return strings.Join(items, sep)
		}
	}
	list := p.list
	if p.also != nil {
		list = slices.Concat(p.list, p.also.list)
	}
	for _, x := range list {
		if vals, ok := x.match(s); ok {
			return slotRe.ReplaceAllStringFunc(x.out, func(m string) string {
				if n, _ := strconv.Atoi(m[1 : len(m)-1]); n < len(vals) {
					return p.deep(vals[n], left-1)
				}
				return m
			})
		}
	}
	if left < maxDepth && strings.Contains(s, ", ") { // a value can be a list, such as the problems of a disk
		items := strings.Split(s, ", ")
		for i := range items {
			items[i] = p.deep(items[i], 1)
		}
		return strings.Join(items, ", ")
	}
	return s
}

var pluralRe = regexp.MustCompile(`(^|[^\d.,])([\d.,]+)((?: [A-Za-z-]+){1,3})\(s\)`)

// plural turns "1 file(s)" into "1 file" and "2 file(s)" into "2 files"
func plural(s string) string {
	if !strings.Contains(s, "(s)") {
		return s
	}
	return pluralRe.ReplaceAllStringFunc(s, func(m string) string {
		x := pluralRe.FindStringSubmatch(m)
		if x[2] == "1" {
			return x[1] + x[2] + x[3]
		}
		return x[1] + x[2] + x[3] + "s"
	})
}

func tr(lang, s string) string {
	if l := languages()[lang]; l != nil {
		s = l.server.tr(s)
	}
	return plural(s)
}

// pluginPhrases is the vocabulary for one plugin: its own words and those of TinyNAS
func pluginPhrases(lang string, i18n map[string]map[string]string) *phrases {
	p := newPhrases(i18n[lang])
	if l := languages()[lang]; l != nil {
		p.also = l.server
	}
	return p
}

// ---- which language ----

func okLang(l string) string {
	if languages()[l] == nil {
		return defaultLang
	}
	return l
}

// lang is what this person sees: their own choice first, then the NAS language
func (a *App) lang(r *http.Request) string {
	if r != nil {
		if c, err := r.Cookie(langCookie); err == nil && languages()[c.Value] != nil {
			return c.Value
		}
	}
	return okLang(a.config().Lang)
}

// guard puts the language in the response header, so replies know it without being passed the request
func pageLang(w http.ResponseWriter) string { return w.Header().Get(langHeader) }

func fail(w http.ResponseWriter, msg string, code int) { failIn(w, pageLang(w), msg, code) }

func failIn(w http.ResponseWriter, lang, msg string, code int) { http.Error(w, tr(lang, msg), code) }

func deny(w http.ResponseWriter) {
	b, _ := json.Marshal(map[string]string{"error": tr(pageLang(w), "Please sign in")})
	http.Error(w, string(b), http.StatusUnauthorized)
}

// messageKeys are the JSON fields written by TinyNAS itself. Names of files, shares and people are never touched.
var messageKeys = []string{"error", "detail", "notice", "reason", "holds", "blocked", "issues", "title", "text", "fatal", "note", "smb", "why", "model"}

func translateJSON(lang string, b []byte) []byte {
	if (lang == "" || lang == defaultLang) && !bytes.Contains(b, []byte("(s)")) {
		return b
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return b
	}
	out, err := json.Marshal(translateValue(lang, v, false))
	if err != nil {
		return b
	}
	return append(out, '\n')
}

func translateValue(lang string, v any, message bool) any {
	switch x := v.(type) {
	case string:
		if message {
			return tr(lang, x)
		}
	case []any:
		for i := range x {
			x[i] = translateValue(lang, x[i], message)
		}
	case map[string]any:
		for k := range x {
			x[k] = translateValue(lang, x[k], slices.Contains(messageKeys, k))
		}
	}
	return v
}

// ---- pages ----

// pageScript goes in place of /*i18n*/. T`Used ${a} of ${b}` looks up "Used {0} of {1}".
const pageScript = `,T=(s,...v)=>{const k=s.raw?s.reduce((a,x,i)=>a+'{'+(i-1)+'}'+x):s;return(L[k]||k).replace(/\{(\d+)\}/g,(_,i)=>v[i]).replace(/(^|[^\d.,])([\d.,]+)((?: [A-Za-z-]+){1,3})\(s\)/g,(_,a,n,w)=>a+n+w+(n==='1'?'':'s'))},setLang=l=>{document.cookie='lang='+l+';path=/;max-age=31536000;samesite=lax';location.reload()};`

var (
	pageCache  sync.Map
	pageTextRe = regexp.MustCompile(`\{\{t:(.*?)\}\}`)
)

func webPage(name string, page []byte, lang string) []byte {
	lang = okLang(lang)
	if b, ok := pageCache.Load(name + "/" + lang); ok {
		return b.([]byte)
	}
	l, names := languages()[lang], map[string]string{}
	for k, x := range languages() {
		names[k] = x.Name
	}
	dict := l.Pages[name]
	if dict == nil {
		dict = map[string]string{}
	}
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	s := strings.Replace(string(page), "/*i18n*/", "const /*name*/LANG="+js(lang)+",LOCALE="+js(l.Locale)+",LANGS="+js(names)+",L="+js(dict)+pageScript, 1)
	s = pageTextRe.ReplaceAllStringFunc(s, func(m string) string {
		en := m[len("{{t:") : len(m)-2]
		if out := dict[en]; out != "" {
			return out
		}
		return en
	})
	b := []byte(strings.ReplaceAll(s, "{{lang}}", lang))
	pageCache.Store(name+"/"+lang, b)
	return b
}
