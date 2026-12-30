package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// The files web app for users: same passwords and rights as SMB, with cookies and sessions separate from the admin

//go:embed web/files.html
var filesHTML []byte

//go:embed web/app.webmanifest
var manifestJSON []byte

//go:embed web/icon-180.png
var icon180 []byte

//go:embed web/icon-192.png
var icon192 []byte

//go:embed web/icon-512.png
var icon512 []byte

//go:embed web/badge-96.png
var badge96 []byte

//go:embed web/sw.js
var workerJS []byte

const (
	userCookie   = "u"
	uploadPrefix = ".tinynas-upload-"
	listMax      = 5000
	stallLimit   = time.Minute // no data for this long counts as a lost connection
)

func fromVPN(r *http.Request) bool {
	h, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(h)
	return ip != nil && isVPN(ip)
}

func (c Config) user(name string) (User, bool) {
	i := slices.IndexFunc(c.Users, func(u User) bool { return u.Name == name })
	if i < 0 {
		return User{}, false
	}
	return c.Users[i], true
}

func (c Config) share(name string) (Share, bool) {
	i := slices.IndexFunc(c.Shares, func(s Share) bool { return s.Name == name })
	if i < 0 {
		return Share{}, false
	}
	return c.Shares[i], true
}

// fileUser checks against the current settings on every request, so deleting a user, changing a password or taking away VPN works at once
func (a *App) fileUser(r *http.Request) (User, bool) {
	c, err := r.Cookie(cookieName(r, userCookie))
	if err != nil {
		return User{}, false
	}
	s, ok := a.app.session(c.Value)
	if !ok {
		return User{}, false
	}
	u, ok := a.config().user(s.Name)
	if !ok || u.bind() != s.Bind || fromVPN(r) && !u.VPN {
		return User{}, false
	}
	return u, true
}

var errNoVPN = errors.New("This user isn't allowed to use VPN yet. The admin can turn it on in the admin page")

// checkUser checks one password at a time to slow down guessing
func (a *App) checkUser(name, pw string) (User, error) {
	a.login.Lock()
	defer a.login.Unlock()
	u, ok := a.config().user(name)
	if subtle.ConstantTimeCompare([]byte(ntHash(pw)), []byte(u.NTHash)) != 1 || !ok {
		time.Sleep(500 * time.Millisecond)
		return User{}, errors.New("Wrong user name or password")
	}
	return u, nil
}

func (a *App) userLogin(w http.ResponseWriter, r *http.Request, name, pw string) error {
	name = strings.ToLower(strings.TrimSpace(name)) // phone keyboards like to add capitals and spaces
	u, err := a.checkUser(name, pw)
	if err != nil {
		return err
	}
	if fromVPN(r) && !u.VPN {
		return errNoVPN
	}
	setCookie(w, r, userCookie, a.app.newSession(u), userLife)
	return nil
}

// openFor opens a share the user may use. The message is the same for a missing share and for no access
func (a *App) openFor(u User, share string, write bool) (*os.Root, error) {
	s, ok := a.config().share(share)
	if !ok || !s.canRead(u.Name) {
		return nil, errors.New("This share doesn't exist, or you don't have access")
	}
	if write && !s.canWrite(u.Name) {
		return nil, fmt.Errorf("You can only view the share “%s”. To make changes, ask the admin for access", share)
	}
	if _, _, mounted := a.pool.get(); !mounted { // otherwise files would go to memory and be lost
		return nil, errors.New("Storage isn't ready yet")
	}
	return openLive(share)
}

// ---- jobs with open files must end before the disks are unmounted ----

type transfers struct {
	mu      sync.Mutex
	closing bool
	active  map[*http.ResponseController]bool
	wg      sync.WaitGroup
}

func (t *transfers) begin(w http.ResponseWriter) (*http.ResponseController, func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closing {
		return nil, nil, errors.New("The NAS is shutting down")
	}
	c := http.NewResponseController(w)
	if t.active == nil {
		t.active = map[*http.ResponseController]bool{}
	}
	t.active[c] = true
	t.wg.Add(1)
	return c, func() {
		t.mu.Lock()
		delete(t.active, c)
		t.mu.Unlock()
		t.wg.Done()
	}, nil
}

// extend gives more time to receive. It holds the lock so it can't undo a cut made by stop
func (t *transfers) extend(c *http.ResponseController) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.closing {
		c.SetReadDeadline(time.Now().Add(stallLimit))
	}
}

// kick cuts jobs that are sending files now. New ones are allowed
func (t *transfers) kick() {
	t.mu.Lock()
	defer t.mu.Unlock()
	for c := range t.active {
		c.SetReadDeadline(time.Now())
		c.SetWriteDeadline(time.Now())
	}
}

func (t *transfers) stop() {
	t.mu.Lock()
	t.closing = true
	for c := range t.active {
		c.SetReadDeadline(time.Now())
		c.SetWriteDeadline(time.Now())
	}
	t.mu.Unlock()
	done := make(chan struct{})
	go func() { t.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

// drain reads and drops the rest of a refused file. If the connection is cut right after answering, browsers often show only "connection lost" instead of the reason
func drain(w http.ResponseWriter, r *http.Request) {
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(20 * time.Second))
	io.CopyN(io.Discard, r.Body, 128<<20)
}

type steadyReader struct {
	io.Reader
	alive func()
}

func (s steadyReader) Read(b []byte) (int, error) {
	s.alive()
	return s.Reader.Read(b)
}

// ---- file names ----

const badNameChars = `<>:"/\|?*`

// checkFileName refuses names Windows can't open over SMB and names the system uses
func checkFileName(s string) error {
	if s == "" || len(s) > 255 || !utf8.ValidString(s) || strings.ContainsAny(s, badNameChars) || strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r == 127 }) {
		return errors.New("The name can't be empty, too long, or contain " + badNameChars)
	}
	if s[0] == '.' || strings.HasSuffix(s, ".") || strings.TrimSpace(s) != s {
		return errors.New("The name can't start or end with a dot or a space")
	}
	return nil
}

// tidyName fixes names from phones instead of refusing the upload
func tidyName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == utf8.RuneError || strings.ContainsRune(badNameChars, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(s, "_"))
	s = strings.TrimRight(strings.TrimLeft(s, ". "), ". ")
	if s == "" {
		s = "file"
	}
	return numbered(s, 1)
}

// numbered adds a number before the extension and keeps the name within 255 bytes without cutting a character in half
func numbered(name string, n int) string {
	ext := path.Ext(name)
	if len(ext) > 16 || ext == name {
		ext = ""
	}
	base, suffix := strings.TrimSuffix(name, ext), ""
	if n > 1 {
		suffix = " (" + strconv.Itoa(n) + ")"
	}
	for len(base)+len(suffix)+len(ext) > 255 {
		_, w := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-w]
	}
	return base + suffix + ext
}

// linkNew gives a fully written file its real name. Link fails if the name exists, so nothing can be overwritten
func linkNew(root *os.Root, tmp, dir, name string) (string, error) {
	for n := 1; n < 10000; n++ {
		try := numbered(name, n)
		err := root.Link(tmp, path.Join(dir, try))
		if err == nil {
			return try, root.Remove(tmp)
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("Too many files have this name")
}

func friendly(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EDQUOT):
		return errors.New("This share has reached the size set by the admin. Delete files in it or ask the admin to raise the limit")
	case errors.Is(err, syscall.ENOSPC):
		return errors.New("The NAS is full")
	case errors.Is(err, syscall.EROFS):
		return errors.New("The NAS is read-only right now because one disk is missing. Tell the admin")
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("This file or folder can't be found. It may have been moved or deleted")
	case errors.Is(err, fs.ErrExist):
		return errors.New("This name already exists")
	}
	return err
}

// ---- listing and commands ----

type fileEntry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

func listDir(root *os.Root, rel string, onlyDirs bool) (out []fileEntry, more bool, err error) {
	d, err := root.Open(rel)
	if err != nil {
		return nil, false, err
	}
	defer d.Close()
	out = []fileEntry{}
	for {
		ents, err := d.ReadDir(512)
		for _, e := range ents {
			fi, ierr := e.Info()
			if ierr != nil {
				continue
			}
			if strings.HasPrefix(e.Name(), uploadPrefix) && time.Since(fi.ModTime()).Abs() > 48*time.Hour {
				root.Remove(path.Join(rel, e.Name())) // left by a power cut during an upload
			}
			if e.Name()[0] == '.' || !(fi.IsDir() || fi.Mode().IsRegular() && !onlyDirs) {
				continue
			}
			if len(out) == listMax {
				return out, true, nil
			}
			out = append(out, fileEntry{e.Name(), fi.IsDir(), fi.Size(), fi.ModTime().Unix()})
		}
		if err == io.EOF {
			return out, false, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

func makeDir(root *os.Root, dir, name string) error {
	if err := checkFileName(name); err != nil {
		return err
	}
	p := path.Join(dir, name)
	if err := root.Mkdir(p, 0770); err != nil {
		return err
	}
	if err := root.Chmod(p, 0770); err != nil {
		return err
	}
	return root.Lchown(p, nasID, nasID)
}

// renameTo never overwrites: files use Link, which fails by itself when the name exists
func renameTo(root *os.Root, rel, name string) error {
	if err := checkFileName(name); err != nil {
		return err
	}
	fi, err := root.Lstat(rel)
	if err != nil {
		return err
	}
	to := path.Join(path.Dir(rel), name)
	if to == rel {
		return nil
	}
	if fi.Mode().IsRegular() {
		if err := root.Link(rel, to); err != nil {
			return err
		}
		return root.Remove(rel)
	}
	if _, err := root.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return fs.ErrExist
	}
	return root.Rename(rel, to)
}

// types that may open in the page. Anything else, HTML and SVG included, is download only, because it could run scripts as the user
var inlineTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".avif": "image/avif",
	".heic": "image/heic", ".heif": "image/heif", ".bmp": "image/bmp",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav", ".ogg": "audio/ogg", ".flac": "audio/flac",
	".pdf": "application/pdf", ".txt": "text/plain; charset=utf-8", ".log": "text/plain; charset=utf-8", ".md": "text/plain; charset=utf-8", ".csv": "text/plain; charset=utf-8",
}

func fileHeaders(h http.Header, name string, download bool) {
	typ, inline := inlineTypes[strings.ToLower(path.Ext(name))]
	how := "inline"
	if !inline {
		typ, how = "application/octet-stream", "attachment"
	}
	if download {
		how = "attachment"
	}
	h.Set("Content-Type", typ)
	h.Set("Content-Disposition", mime.FormatMediaType(how, map[string]string{"filename": name}))
	h.Set("Cache-Control", "private, no-cache")
	csp := "default-src 'none'; frame-ancestors 'none'"
	if typ != "application/pdf" { // the browser's PDF reader doesn't work in a sandbox
		csp += "; sandbox"
	}
	h.Set("Content-Security-Policy", csp)
}

func (a *App) getFile(w http.ResponseWriter, r *http.Request, root *os.Root, rel string) error {
	_, done, err := a.transfers.begin(w)
	if err != nil {
		return err
	}
	defer done()
	fi, err := root.Stat(rel)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() { // check before opening: opening a special file may hang
		return errors.New("Only files can be opened")
	}
	f, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer f.Close()
	fileHeaders(w.Header(), path.Base(rel), r.URL.Query().Has("dl"))
	http.ServeContent(w, r, "", fi.ModTime(), f)
	return nil
}

func (a *App) putFile(w http.ResponseWriter, r *http.Request, root *os.Root, dir string) (string, error) {
	c, done, err := a.transfers.begin(w)
	if err != nil {
		return "", err
	}
	defer done()
	size := r.ContentLength
	if size < 0 {
		return "", errors.New("Unknown file size")
	}
	if p := a.pool.status(); p.Total > 0 && uint64(size)+64<<20 > p.Free {
		return "", syscall.ENOSPC
	}
	if s, ok := a.pool.space(r.URL.Query().Get("share")); ok && s.Used+uint64(size) > s.Limit {
		return "", syscall.EDQUOT
	}
	body := steadyReader{r.Body, func() { a.transfers.extend(c) }}
	return receiveFile(root, dir, r.URL.Query().Get("name"), body, size, r.URL.Query().Get("mtime"))
}

// receiveFile writes everything under a temporary name and onto the disk first, then gives it the real name
func receiveFile(root *os.Root, dir, name string, body io.Reader, size int64, mtime string) (string, error) {
	tmp := path.Join(dir, uploadPrefix+rand.Text())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0660)
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		f.Close()
		if !keep {
			root.Remove(tmp)
		}
	}()
	n, err := io.CopyBuffer(struct{ io.Writer }{f}, body, make([]byte, 256<<10))
	if err != nil {
		if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
			return "", err
		}
		return "", errors.New("The connection dropped while sending the file")
	}
	if n != size {
		return "", errors.New("The file didn't arrive in full")
	}
	if err := errors.Join(f.Chmod(0660), f.Chown(nasID, nasID)); err != nil {
		return "", err
	}
	if ms, err := strconv.ParseInt(mtime, 10, 64); err == nil && ms > 0 && ms < time.Now().Add(24*time.Hour).UnixMilli() {
		root.Chtimes(tmp, time.Now(), time.UnixMilli(ms))
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	got, err := linkNew(root, tmp, dir, tidyName(name))
	keep = err == nil
	return got, err
}

type fileReq struct {
	Name     string   `json:"name"`
	Password string   `json:"password"`
	Share    string   `json:"share"`
	Path     string   `json:"path"`
	Paths    []string `json:"paths"`
	To       string   `json:"to"` // destination share of a move
	user     User
}

func (a *App) fileRoutes(m *http.ServeMux) {
	page := func(p string, typ string, b []byte) {
		m.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", typ)
			w.Header().Set("Cache-Control", "max-age=86400")
			w.Write(b)
		})
	}
	m.HandleFunc("GET /app.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "no-cache")
		name, _ := json.Marshal(a.config().name())
		w.Write(bytes.ReplaceAll(webPage("manifest", manifestJSON, pageLang(w)), []byte(`"TinyNAS"`), name))
	})
	page("/icon-180.png", "image/png", icon180)
	page("/icon-192.png", "image/png", icon192)
	page("/icon-512.png", "image/png", icon512)
	page("/badge-96.png", "image/png", badge96)
	m.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(webPage("sw", workerJS, pageLang(w)))
	})
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if !a.toHTTPS(w, r) {
			a.servePage(w, "files", filesHTML, "; img-src 'self' data:; media-src 'self'; manifest-src 'self'; worker-src 'self'")
		}
	})

	// Every request that touches files comes through here: signed in, access to the share, and a clean path. Every POST needs edit rights
	on := func(pattern, contentType string, h func(w http.ResponseWriter, r *http.Request, root *os.Root, rel string, q fileReq) (any, error)) {
		m.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if contentType != "" && !strings.HasPrefix(r.Header.Get("Content-Type"), contentType) {
				fail(w, "Wrong content type", http.StatusUnsupportedMediaType)
				return
			}
			u, ok := a.fileUser(r)
			if !ok {
				deny(w)
				return
			}
			q := fileReq{Share: r.URL.Query().Get("share"), Path: r.URL.Query().Get("path")}
			if contentType == "application/json" {
				if q, ok = decodeJSON[fileReq](w, r); !ok {
					return
				}
			}
			q.user = u
			rel, err := cleanRel(q.Path)
			if err != nil {
				reply(w, nil, err)
				return
			}
			a.files.RLock()
			defer a.files.RUnlock()
			var v any
			root, err := a.openFor(u, q.Share, r.Method == http.MethodPost)
			if err == nil {
				v, err = h(w, r, root, rel, q)
				root.Close() // close before dropping the rest, so it doesn't block unmounting
			}
			if err != nil && contentType == "application/octet-stream" {
				drain(w, r)
			}
			if v != nil || err != nil {
				reply(w, v, friendly(err))
			}
		})
	}
	okay := map[string]bool{"ok": true}

	m.HandleFunc("POST /api/files/login", func(w http.ResponseWriter, r *http.Request) {
		if q, ok := decodeJSON[fileReq](w, r); ok {
			reply(w, okay, a.userLogin(w, r, q.Name, q.Password))
		}
	})
	m.HandleFunc("POST /api/files/logout", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := decodeJSON[fileReq](w, r); !ok {
			return
		}
		if c, err := r.Cookie(cookieName(r, userCookie)); err == nil {
			a.app.dropSession(c.Value)
		}
		setCookie(w, r, userCookie, "", 0)
		reply(w, okay, nil)
	})
	m.HandleFunc("GET /api/files/me", func(w http.ResponseWriter, r *http.Request) {
		u, ok := a.fileUser(r)
		if !ok {
			deny(w)
			return
		}
		if c, err := r.Cookie(cookieName(r, userCookie)); err == nil && a.app.extend(c.Value) {
			setCookie(w, r, userCookie, c.Value, userLife)
		}
		shares, view := []string{}, []string{}
		for _, s := range a.config().Shares {
			if s.canRead(u.Name) {
				shares = append(shares, s.Name)
				if !s.canWrite(u.Name) {
					view = append(view, s.Name)
				}
			}
		}
		p := a.pool.status()
		reply(w, map[string]any{"name": u.Name, "shares": shares, "view": view, "ready": p.Total > 0, "readonly": p.State == "degraded" || p.State == "readonly", "free": p.Free, "app": a.appURL()}, nil)
	})
	on("GET /api/files/list", "", func(_ http.ResponseWriter, r *http.Request, root *os.Root, rel string, q fileReq) (any, error) {
		l, more, err := listDir(root, rel, r.URL.Query().Has("dirs"))
		s, _ := a.config().share(q.Share)
		return map[string]any{"entries": l, "more": more, "write": s.canWrite(q.user.Name), "free": a.pool.room(q.Share)}, err
	})
	on("GET /api/files/info", "", func(w http.ResponseWriter, r *http.Request, root *os.Root, rel string, _ fileReq) (any, error) {
		c, done, err := a.transfers.begin(w)
		if err != nil {
			return nil, err
		}
		defer done()
		a.transfers.extend(c) // otherwise after 30 seconds Go thinks the user has left the page
		return describe(r.Context(), root, rel, a.transfers.stopping)
	})
	on("GET /api/files/get", "", func(w http.ResponseWriter, r *http.Request, root *os.Root, rel string, _ fileReq) (any, error) {
		return nil, a.getFile(w, r, root, rel)
	})
	on("GET /api/files/thumb", "", func(w http.ResponseWriter, r *http.Request, root *os.Root, rel string, q fileReq) (any, error) {
		return nil, a.thumb(w, r, root, q.Share, rel)
	})
	on("POST /api/files/put", "application/octet-stream", func(w http.ResponseWriter, r *http.Request, root *os.Root, rel string, _ fileReq) (any, error) {
		name, err := a.putFile(w, r, root, rel)
		return map[string]string{"name": name}, err
	})
	on("POST /api/files/mkdir", "application/json", func(_ http.ResponseWriter, _ *http.Request, root *os.Root, rel string, q fileReq) (any, error) {
		return okay, makeDir(root, rel, q.Name)
	})
	on("POST /api/files/rename", "application/json", func(_ http.ResponseWriter, _ *http.Request, root *os.Root, rel string, q fileReq) (any, error) {
		if rel == "." {
			return nil, errors.New("Shares can't be renamed on this page")
		}
		return okay, renameTo(root, rel, q.Name)
	})
	on("POST /api/files/move", "application/json", func(w http.ResponseWriter, _ *http.Request, root *os.Root, rel string, q fileReq) (any, error) {
		_, done, err := a.transfers.begin(w)
		if err != nil {
			return nil, err
		}
		defer done()
		to, err := a.openFor(q.user, q.To, true)
		if err != nil {
			return nil, err
		}
		defer to.Close()
		moved, err := moveAll(root, q.Paths, to, rel, a.pool.freshRoom(q.To))
		return map[string]any{"moved": moved}, err
	})
	on("POST /api/files/delete", "application/json", func(w http.ResponseWriter, _ *http.Request, root *os.Root, _ string, q fileReq) (any, error) {
		_, done, err := a.transfers.begin(w)
		if err != nil {
			return nil, err
		}
		defer done()
		for _, p := range q.Paths { // check every path before deleting the first
			if rel, err := cleanRel(p); err != nil || rel == "." {
				return nil, errors.New("Invalid path")
			}
		}
		for i, p := range q.Paths {
			if err := root.RemoveAll(p); err != nil {
				return nil, fmt.Errorf("Deleted %d of %d items: %w", i, len(q.Paths), err)
			}
		}
		return okay, nil
	})
}
