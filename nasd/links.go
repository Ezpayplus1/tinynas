package main

import (
	"archive/zip"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Temporary share links: people with a link can open that file or folder without an account until it expires.
// Read-only, and only as long as its creator still has access. Links for people outside go through the gate in funnel.go

const (
	linkPath    = "/_s/"
	linksSaved  = "links.json"
	linksMax    = 300
	linkMaxDays = 90
	linkList    = 2000
)

type LinkConfig struct {
	Public bool `json:"public,omitempty"` // people outside can open them through Tailscale Funnel
}

type Link struct {
	ID      string `json:"id"`
	Token   string `json:"token,omitempty"`
	Share   string `json:"share"`
	Path    string `json:"path"`
	Dir     bool   `json:"dir"`
	By      string `json:"by"`
	Created int64  `json:"created"`
	Expires int64  `json:"expires"`
}

type Links struct {
	mu     sync.Mutex
	loaded bool
	all    []Link
}

func (l *Links) load() {
	if l.loaded {
		return
	}
	b, err := os.ReadFile(filepath.Join(sysDir, linksSaved))
	if err == nil {
		err = json.Unmarshal(b, &l.all)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		logf("share links: %v", err)
		l.all = nil
	}
	l.loaded = true
}

// change edits the list and saves it. Only call it when the pool is writable
func (l *Links) change(edit func([]Link) ([]Link, error)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.load()
	all, err := edit(slices.Clone(l.all))
	if err != nil {
		return err
	}
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	p := filepath.Join(sysDir, linksSaved)
	if err := ensureSysDir(); err != nil {
		return friendly(err)
	}
	if err := replaceFile(p, b); err != nil {
		return friendly(err)
	}
	l.all = all
	return nil
}

func (l *Links) list(keep func(Link) bool) []Link {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.load()
	out := []Link{}
	for _, x := range l.all {
		if keep(x) {
			out = append(out, x)
		}
	}
	return out
}

func (c Config) linkAlive(l Link, now time.Time) bool {
	s, ok := c.share(l.Share)
	_, known := c.user(l.By)
	return ok && known && s.canWrite(l.By) && now.Unix() < l.Expires
}

func (a *App) newLink(u User, share, rel string, days int) (Link, error) {
	if days < 1 || days > linkMaxDays {
		return Link{}, fmt.Errorf("Links can last 1-%d days", linkMaxDays)
	}
	root, err := a.openFor(u, share, true)
	if err != nil {
		return Link{}, err
	}
	defer root.Close()
	fi, err := root.Stat(rel)
	if err != nil {
		return Link{}, err
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() {
		return Link{}, errors.New("Only files and folders can be shared")
	}
	now, c := time.Now(), a.config()
	n := Link{ID: strings.ToLower(rand.Text()[:10]), Token: rand.Text(), Share: share, Path: rel, Dir: fi.IsDir(), By: u.Name,
		Created: now.Unix(), Expires: now.Add(time.Duration(days) * 24 * time.Hour).Unix()}
	return n, a.links.change(func(l []Link) ([]Link, error) {
		l = slices.DeleteFunc(l, func(x Link) bool { return !c.linkAlive(x, now) })
		if len(l) >= linksMax {
			return nil, errors.New("Too many links. Cancel old ones first")
		}
		return append(l, n), nil
	})
}

func (a *App) dropLink(match func(Link) bool) error {
	return a.links.change(func(l []Link) ([]Link, error) {
		n := len(l)
		if l = slices.DeleteFunc(l, match); len(l) == n {
			return nil, errors.New("This link can't be found. It may have expired")
		}
		return l, nil
	})
}

// ---- what outsiders see ----

//go:embed web/link.html
var linkHTML string

var linkPage = template.Must(template.New("").Funcs(template.FuncMap{"size": niceSize}).Parse(linkHTML))

func niceSize(n int64) string {
	f, i := float64(n), 0
	for ; f >= 1000 && i < 4; i++ {
		f /= 1000
	}
	u := []string{"B", "KB", "MB", "GB", "TB"}[i]
	if i > 0 && f < 10 {
		return fmt.Sprintf("%.1f %s", f, u)
	}
	return fmt.Sprintf("%.0f %s", f, u)
}

func niceDay(lang string, t int64) string {
	m := []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	d := time.Unix(t, 0).In(time.FixedZone("", 7*3600))
	year := d.Year()
	if lang == "th" {
		year += 543
	}
	return fmt.Sprintf("%d %s %d", d.Day(), tr(lang, m[d.Month()-1]), year)
}

type linkItem struct {
	Name, Href string
	Dir        bool
	Size       int64
	MTime      int64
}

type linkView struct {
	Gone            string
	Title, Kind     string
	Up, Get, Zip    string
	Expires, Size   int64
	Items           []linkItem
	More            bool
	Image, Playable string
	Lang            string
}

func (v linkView) T(s string) string  { return tr(v.Lang, s) }
func (v linkView) Day(t int64) string { return niceDay(v.Lang, t) }
func (v linkView) Until() string      { return tr(v.Lang, timeLeft(time.Until(time.Unix(v.Expires, 0)))) }

// timeLeft is what the page shows instead of a date, because the server doesn't know the visitor's time zone
func timeLeft(d time.Duration) string {
	switch h := int(d.Hours() + .5); {
	case h < 2:
		return "This link works for less than 2 more hours"
	case h < 48:
		return fmt.Sprintf("This link works for about %d more hours", h)
	default:
		return fmt.Sprintf("This link works for about %d more days", (h+12)/24)
	}
}

func showLink(w http.ResponseWriter, code int, v linkView) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; media-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(code)
	v.Lang = okLang(pageLang(w))
	linkPage.Execute(w, v)
}

// serveLink handles /_s/<token>[/get|/zip]?p=<path inside>, at home and behind the public gate
func (a *App) serveLink(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set(langHeader, a.lang(r))
	token, what, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, linkPath), "/")
	gone := func(code int, msg string) { showLink(w, code, linkView{Gone: msg}) }
	_, _, mounted := a.pool.get()
	if !mounted {
		h.Set("Retry-After", "60")
		gone(http.StatusServiceUnavailable, "The NAS isn't ready yet. Try again in a moment")
		return
	}
	a.files.RLock()
	defer a.files.RUnlock()
	c := a.config()
	var l Link
	if found := a.links.list(func(x Link) bool { return x.Token == token }); len(token) >= 20 && len(found) == 1 && c.linkAlive(found[0], time.Now()) {
		l = found[0]
	} else {
		gone(http.StatusNotFound, "This link has expired or was canceled. Ask the person who sent it for a new one")
		return
	}
	sub, err := cleanRel(r.URL.Query().Get("p"))
	hidden := slices.ContainsFunc(strings.Split(sub, "/"), func(s string) bool { return s != "." && strings.HasPrefix(s, ".") })
	if err != nil || hidden || !l.Dir && sub != "." {
		gone(http.StatusNotFound, "File not found")
		return
	}
	root, err := openLive(l.Share)
	if err != nil {
		gone(http.StatusNotFound, "File not found")
		return
	}
	defer root.Close()
	if l.Dir { // opened at the link's folder, so symlinks can't lead to other parts of the share
		in, err := root.OpenRoot(l.Path)
		if err != nil {
			gone(http.StatusNotFound, "This folder was moved or deleted")
			return
		}
		defer in.Close()
		root = in
	} else {
		sub = l.Path
	}
	fi, err := root.Stat(sub)
	if err != nil || !fi.IsDir() && !fi.Mode().IsRegular() {
		gone(http.StatusNotFound, "This file was moved or deleted")
		return
	}
	name := path.Base(path.Join(l.Share, l.Path, sub))
	if !l.Dir {
		name = path.Base(l.Path)
	}
	base := linkPath + token
	href := func(what, p string) string {
		if p == "." || !l.Dir {
			return base + what
		}
		return base + what + "?p=" + url.QueryEscape(p)
	}
	switch {
	case what == "get" && !fi.IsDir():
		if err := a.getFile(w, r, root, sub); err != nil {
			gone(http.StatusServiceUnavailable, "Can't open this file")
		}
	case what == "zip" && fi.IsDir():
		a.zipDir(w, r, root, sub, name)
	case what != "":
		gone(http.StatusNotFound, "Page not found")
	case fi.IsDir():
		ents, more, err := listDir(root, sub, false)
		if err != nil {
			gone(http.StatusServiceUnavailable, "Can't open this folder")
			return
		}
		slices.SortFunc(ents, func(a, b fileEntry) int {
			if a.Dir != b.Dir {
				if a.Dir {
					return -1
				}
				return 1
			}
			return strings.Compare(a.Name, b.Name)
		})
		if len(ents) > linkList {
			ents, more = ents[:linkList], true
		}
		v := linkView{Title: name, Expires: l.Expires, More: more, Zip: href("/zip", sub)}
		if sub != "." {
			v.Up = href("", path.Dir(sub))
		}
		for _, e := range ents {
			v.Items = append(v.Items, linkItem{e.Name, href("", path.Join(sub, e.Name)), e.Dir, e.Size, e.MTime})
		}
		showLink(w, http.StatusOK, v)
	default:
		get := href("/get", sub)
		v := linkView{Title: name, Expires: l.Expires, Size: fi.Size(), Get: get + map[bool]string{true: "&", false: "?"}[strings.Contains(get, "?")] + "dl=1"}
		if l.Dir {
			v.Up = href("", path.Dir(sub))
		}
		switch typ := inlineTypes[strings.ToLower(path.Ext(name))]; {
		case strings.HasPrefix(typ, "image/") && fi.Size() < 30<<20:
			v.Image = get
		case strings.HasPrefix(typ, "video/"), strings.HasPrefix(typ, "audio/"):
			v.Playable = get
		}
		showLink(w, http.StatusOK, v)
	}
}

// zipDir sends a whole folder as a zip without compression, straight from the disk, so it needs no memory or space
func (a *App) zipDir(w http.ResponseWriter, r *http.Request, root *os.Root, dir, name string) {
	_, done, err := a.transfers.begin(w)
	if err != nil {
		showLink(w, http.StatusServiceUnavailable, linkView{Gone: err.Error()})
		return
	}
	defer done()
	fileHeaders(w.Header(), name+".zip", true)
	if r.Method == http.MethodHead {
		return
	}
	z := zip.NewWriter(w)
	err = fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return nil // gone meanwhile
		}
		if d.Name()[0] == '.' {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		in := path.Join(name, strings.TrimPrefix(p, dir+"/"))
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if fi.IsDir() {
			_, err := z.CreateHeader(&zip.FileHeader{Name: in + "/", Modified: fi.ModTime()})
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		f, err := root.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		out, err := z.CreateHeader(&zip.FileHeader{Name: in, Modified: fi.ModTime(), Method: zip.Store})
		if err != nil {
			return err
		}
		_, err = io.Copy(out, f)
		return err
	})
	if err == nil {
		err = z.Close()
	}
	if err != nil { // cut the connection so the other side knows the file is incomplete
		panic(http.ErrAbortHandler)
	}
}

// ---- API ----

type linkInfo struct {
	Link
	Alive bool   `json:"alive"`
	URL   string `json:"path_url,omitempty"`
}

func (a *App) linkViews(keep func(Link) bool) []linkInfo {
	out, c := []linkInfo{}, a.config()
	if _, _, mounted := a.pool.get(); !mounted {
		return out
	}
	for _, l := range a.links.list(keep) {
		if time.Now().Unix() < l.Expires {
			out = append(out, linkInfo{l, c.linkAlive(l, time.Now()), linkPath + l.Token})
		}
	}
	return out
}

// publicLinks is the address people outside can use, empty while it isn't open or doesn't work yet
func (a *App) publicLinks() string {
	if !a.config().Links.Public {
		return ""
	}
	if s := a.publicStatus(); s.State == "on" {
		return s.URL
	}
	return ""
}

func (a *App) linkRoutes(m *http.ServeMux, post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	m.HandleFunc("GET "+linkPath, a.serveLink)
	user := func(pattern string, h func(u User, q linkReq) (any, error)) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			u, ok := a.fileUser(r)
			if !ok {
				deny(w)
				return
			}
			var q linkReq
			if r.Method == http.MethodPost {
				if q, ok = decodeJSON[linkReq](w, r); !ok {
					return
				}
				if _, state, _ := a.pool.get(); state != "ok" && state != "rebuilding" {
					reply(w, nil, friendly(syscall.EROFS))
					return
				}
			}
			v, err := h(u, q)
			reply(w, v, friendly(err))
		})
	}
	user("GET /api/files/links", func(u User, _ linkReq) (any, error) {
		return map[string]any{"links": a.linkViews(func(l Link) bool { return l.By == u.Name }), "public": a.publicLinks()}, nil
	})
	user("POST /api/files/link", func(u User, q linkReq) (any, error) {
		rel, err := cleanRel(q.Path)
		if err != nil {
			return nil, err
		}
		l, err := a.newLink(u, q.Share, rel, q.Days)
		if err != nil {
			return nil, err
		}
		return map[string]any{"link": linkInfo{l, true, linkPath + l.Token}, "public": a.publicLinks()}, nil
	})
	user("POST /api/files/unlink", func(u User, q linkReq) (any, error) {
		return map[string]bool{"ok": true}, a.dropLink(func(l Link) bool { return l.ID == q.ID && l.By == u.Name })
	})
	post("links/remove", false, func(_ http.ResponseWriter, q req) error {
		return a.dropLink(func(l Link) bool { return l.ID == q.Name })
	})
	post("links/public", false, locked(func(q req) error {
		if q.Enabled && a.vpn.status().State != "on" {
			return errors.New("Turn on VPN first. Links for people outside go through Tailscale")
		}
		return a.saveOnly(func(c *Config) error { c.Links.Public = q.Enabled; return nil })
	}))
}

type linkReq struct {
	ID    string `json:"id"`
	Share string `json:"share"`
	Path  string `json:"path"`
	Days  int    `json:"days"`
}

func (a *App) linkStatus(c Config) map[string]any {
	all := a.linkViews(func(Link) bool { return true })
	for i := range all { // the admin sees what exists, but the link itself belongs to its creator
		all[i].Token, all[i].URL = "", ""
	}
	m := map[string]any{"public": c.Links.Public, "all": all}
	if c.Links.Public {
		m["site"] = a.publicStatus()
	}
	return m
}
