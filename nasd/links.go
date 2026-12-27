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

// ลิงก์แชร์ชั่วคราว: คนที่มีลิงก์เปิดดูไฟล์หรือโฟลเดอร์นั้นได้โดยไม่ต้องมีบัญชี จนกว่าจะหมดอายุ
// อ่านได้อย่างเดียว และใช้ได้เท่าที่คนสร้างยังมีสิทธิ์อยู่ ลิงก์สำหรับคนนอกบ้านวิ่งผ่านประตูใน funnel.go

const (
	linkPath    = "/_s/"
	linksSaved  = "links.json"
	linksMax    = 300
	linkMaxDays = 90
	linkList    = 2000
)

type LinkConfig struct {
	Public bool `json:"public,omitempty"` // คนนอกบ้านเปิดได้ผ่าน Tailscale Funnel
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

// change แก้รายการแล้วบันทึก เรียกเมื่อพูลเขียนได้เท่านั้น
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
	if err := errors.Join(ensureSysDir(), writeSync(p+".new", b), os.Rename(p+".new", p)); err != nil {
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
		return Link{}, fmt.Errorf("ลิงก์มีอายุได้ 1-%d วัน", linkMaxDays)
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
		return Link{}, errors.New("แชร์ได้เฉพาะไฟล์และโฟลเดอร์")
	}
	now, c := time.Now(), a.config()
	n := Link{ID: strings.ToLower(rand.Text()[:10]), Token: rand.Text(), Share: share, Path: rel, Dir: fi.IsDir(), By: u.Name,
		Created: now.Unix(), Expires: now.Add(time.Duration(days) * 24 * time.Hour).Unix()}
	return n, a.links.change(func(l []Link) ([]Link, error) {
		l = slices.DeleteFunc(l, func(x Link) bool { return !c.linkAlive(x, now) })
		if len(l) >= linksMax {
			return nil, errors.New("มีลิงก์มากเกินไป ยกเลิกอันเก่าก่อน")
		}
		return append(l, n), nil
	})
}

func (a *App) dropLink(match func(Link) bool) error {
	return a.links.change(func(l []Link) ([]Link, error) {
		n := len(l)
		if l = slices.DeleteFunc(l, match); len(l) == n {
			return nil, errors.New("ไม่พบลิงก์นี้ อาจหมดอายุไปแล้ว")
		}
		return l, nil
	})
}

// ---- หน้าที่คนนอกเห็น ----

//go:embed web/link.html
var linkHTML string

var linkPage = template.Must(template.New("").Funcs(template.FuncMap{"size": niceSize, "day": niceDay}).Parse(linkHTML))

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

func niceDay(t int64) string {
	m := []string{"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค."}
	d := time.Unix(t, 0).In(time.FixedZone("", 7*3600))
	return fmt.Sprintf("%d %s %d", d.Day(), m[d.Month()-1], d.Year()+543)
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
}

func showLink(w http.ResponseWriter, code int, v linkView) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; media-src 'self'; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
	h.Set("Cache-Control", "private, no-store")
	w.WriteHeader(code)
	linkPage.Execute(w, v)
}

// serveLink รับ /_s/<token>[/get|/zip]?p=<ที่อยู่ข้างใน> ใช้ทั้งในบ้านและหลังประตูสาธารณะ
func (a *App) serveLink(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	token, what, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, linkPath), "/")
	gone := func(code int, msg string) { showLink(w, code, linkView{Gone: msg}) }
	_, _, mounted := a.pool.get()
	if !mounted {
		h.Set("Retry-After", "60")
		gone(http.StatusServiceUnavailable, "NAS ยังไม่พร้อม ลองใหม่ในอีกสักครู่")
		return
	}
	a.files.RLock()
	defer a.files.RUnlock()
	c := a.config()
	var l Link
	if found := a.links.list(func(x Link) bool { return x.Token == token }); len(token) >= 20 && len(found) == 1 && c.linkAlive(found[0], time.Now()) {
		l = found[0]
	} else {
		gone(http.StatusNotFound, "ลิงก์นี้หมดอายุหรือถูกยกเลิกแล้ว ขอลิงก์ใหม่จากคนที่ส่งให้คุณ")
		return
	}
	sub, err := cleanRel(r.URL.Query().Get("p"))
	hidden := slices.ContainsFunc(strings.Split(sub, "/"), func(s string) bool { return s != "." && strings.HasPrefix(s, ".") })
	if err != nil || hidden || !l.Dir && sub != "." {
		gone(http.StatusNotFound, "ไม่พบไฟล์นี้")
		return
	}
	root, err := openLive(l.Share)
	if err != nil {
		gone(http.StatusNotFound, "ไม่พบไฟล์นี้")
		return
	}
	defer root.Close()
	if l.Dir { // เปิดที่โฟลเดอร์ของลิงก์ symlink จึงพาออกไปส่วนอื่นของแชร์ไม่ได้
		in, err := root.OpenRoot(l.Path)
		if err != nil {
			gone(http.StatusNotFound, "โฟลเดอร์นี้ถูกย้ายหรือลบไปแล้ว")
			return
		}
		defer in.Close()
		root = in
	} else {
		sub = l.Path
	}
	fi, err := root.Stat(sub)
	if err != nil || !fi.IsDir() && !fi.Mode().IsRegular() {
		gone(http.StatusNotFound, "ไฟล์นี้ถูกย้ายหรือลบไปแล้ว")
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
			gone(http.StatusServiceUnavailable, "เปิดไฟล์นี้ไม่ได้")
		}
	case what == "zip" && fi.IsDir():
		a.zipDir(w, r, root, sub, name)
	case what != "":
		gone(http.StatusNotFound, "ไม่พบหน้านี้")
	case fi.IsDir():
		ents, more, err := listDir(root, sub, false)
		if err != nil {
			gone(http.StatusServiceUnavailable, "เปิดโฟลเดอร์นี้ไม่ได้")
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

// zipDir ส่งทั้งโฟลเดอร์เป็น zip แบบไม่บีบ อ่านจากดิสก์แล้วส่งเลย ไม่กินแรมหรือที่ว่าง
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
			return nil // หายไประหว่างทาง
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
	if err != nil { // ตัดสายให้ปลายทางรู้ว่าไฟล์ไม่ครบ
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

// publicLinks คือที่อยู่ที่คนนอกบ้านใช้ได้ ว่างถ้ายังไม่เปิดหรือยังใช้ไม่ได้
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
				http.Error(w, `{"error":"กรุณาเข้าสู่ระบบ"}`, http.StatusUnauthorized)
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
			return errors.New("เปิด VPN ก่อน ลิงก์สำหรับคนนอกบ้านวิ่งผ่าน Tailscale")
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
	for i := range all { // ผู้ดูแลเห็นว่ามีอะไรบ้าง แต่ตัวลิงก์เป็นของคนสร้าง
		all[i].Token, all[i].URL = "", ""
	}
	m := map[string]any{"public": c.Links.Public, "all": all}
	if c.Links.Public {
		m["site"] = a.publicStatus()
	}
	return m
}
