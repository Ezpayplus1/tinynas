package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// What the phone app needs to survive a reboot: sign-ins, devices that get notifications, and the notification history.
// Kept on the USB drive apart from config.json, because warnings must go out even when the data disks are dead, and an older version won't delete it

const (
	webAppSaved  = "webapp.json"
	userLife     = 90 * 24 * time.Hour // renews itself while in use
	maxSessions  = 20                  // per user
	maxDevices   = 30
	historyKeep  = 50
	pushKeep     = 3 * 24 * time.Hour
	pushQueueMax = 30
)

type userSession struct {
	Name string    `json:"name"`
	Bind string    `json:"bind"` // tied to the password: a new password ends it at once
	Exp  time.Time `json:"exp"`
}

type PushDevice struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	P256dh   []byte `json:"p256dh"`
	Auth     []byte `json:"auth"`
	User     string `json:"user"`
	Bind     string `json:"bind"`
	Label    string `json:"label"`
	Site     string `json:"site"`
	Since    int64  `json:"since"`
}

func (p pastAlert) in(lang string) pastAlert {
	p.Title, p.Text = tr(lang, p.Title), tr(lang, p.Text)
	return p
}

type pastAlert struct {
	Title  string `json:"title"`
	Text   string `json:"text"`
	Urgent bool   `json:"urgent"`
	At     int64  `json:"at"`
}

type webAppState struct {
	Key      []byte                 `json:"key,omitempty"` // this machine's VAPID key
	Sessions map[string]userSession `json:"sessions"`      // the key is the SHA-256 of the cookie, so a leaked file can't be used to sign in
	Devices  []PushDevice           `json:"devices"`
	History  []pastAlert            `json:"history"`
}

type pushItem struct {
	alert pastAlert
	to    map[string]bool // devices not reached yet
}

type WebApp struct {
	wr    sync.Mutex // one write to the USB drive at a time, in order
	mu    sync.Mutex
	st    webAppState
	queue []pushItem
	errs  map[string]string
	send  sync.Mutex // one round of sending at a time
	save  func([]byte) error
}

func hash64(s string) string {
	h := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

func (u User) bind() string { return hash64("tinynas session " + u.NTHash) }

func (w *WebApp) load(dir string) {
	b, err := os.ReadFile(filepath.Join(dir, webAppSaved))
	var st webAppState
	if err != nil || json.Unmarshal(b, &st) != nil {
		return // missing or damaged: people only need to sign in again, and the app registers for notifications by itself
	}
	w.mu.Lock()
	w.st = st
	w.mu.Unlock()
}

// change edits and saves. If the USB drive can't be written, the values in memory still work until a reboot
func (w *WebApp) change(edit func(*webAppState) bool) {
	w.wr.Lock()
	defer w.wr.Unlock()
	w.mu.Lock()
	if w.st.Sessions == nil {
		w.st.Sessions = map[string]userSession{}
	}
	if !edit(&w.st) {
		w.mu.Unlock()
		return
	}
	b, err := json.Marshal(w.st)
	w.mu.Unlock()
	if err == nil && w.save != nil {
		err = w.save(b)
	}
	if err != nil {
		logf("saving app state: %v", err)
	}
}

// ---- user sessions ----

func (w *WebApp) session(token string) (userSession, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.st.Sessions[hash64(token)]
	return s, ok && time.Now().Before(s.Exp)
}

func (w *WebApp) newSession(u User) string {
	tok := rand.Text()
	w.change(func(st *webAppState) bool {
		var mine []string
		for k, s := range st.Sessions {
			if time.Now().After(s.Exp) {
				delete(st.Sessions, k)
			} else if s.Name == u.Name {
				mine = append(mine, k)
			}
		}
		slices.SortFunc(mine, func(a, b string) int { return st.Sessions[a].Exp.Compare(st.Sessions[b].Exp) })
		for len(mine) >= maxSessions {
			delete(st.Sessions, mine[0])
			mine = mine[1:]
		}
		st.Sessions[hash64(tok)] = userSession{u.Name, u.bind(), time.Now().Add(userLife)}
		return true
	})
	return tok
}

// extend renews when less than two thirds is left, so it writes to the USB drive at most once a month per device
func (w *WebApp) extend(token string) (extended bool) {
	if s, ok := w.session(token); !ok || time.Until(s.Exp) > userLife*2/3 {
		return false
	}
	w.change(func(st *webAppState) bool {
		s, ok := st.Sessions[hash64(token)]
		if ok {
			s.Exp, extended = time.Now().Add(userLife), true
			st.Sessions[hash64(token)] = s
		}
		return ok
	})
	return
}

func (w *WebApp) dropSession(token string) {
	w.change(func(st *webAppState) bool {
		_, ok := st.Sessions[hash64(token)]
		delete(st.Sessions, hash64(token))
		return ok
	})
}

// ---- devices that get notifications ----

// key returns the VAPID key, made the first time someone opens the notifications page
func (w *WebApp) key() (*ecdsa.PrivateKey, error) {
	w.mu.Lock()
	b := w.st.Key
	w.mu.Unlock()
	if k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), b); err == nil {
		return k, nil
	}
	w.change(func(st *webAppState) bool {
		if _, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), st.Key); err == nil {
			b = st.Key // another request made it first
			return false
		}
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return false
		}
		if b, err = k.Bytes(); err != nil {
			return false
		}
		st.Key, st.Devices = b, nil // old devices are tied to the old key
		return true
	})
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
}

func (w *WebApp) devices() []PushDevice {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.st.Devices)
}

// addDevice returns true for a new device
func (w *WebApp) addDevice(d PushDevice) (added bool, err error) {
	w.change(func(st *webAppState) bool {
		i := slices.IndexFunc(st.Devices, func(x PushDevice) bool { return x.Endpoint == d.Endpoint })
		if i >= 0 {
			old := st.Devices[i]
			d.ID, d.Since = old.ID, old.Since
			if old.User == d.User && old.Bind == d.Bind && old.Label == d.Label && old.Site == d.Site && string(old.Auth) == string(d.Auth) && string(old.P256dh) == string(d.P256dh) {
				return false
			}
			added = old.User != d.User
			st.Devices[i] = d
			return true
		}
		if len(st.Devices) >= maxDevices {
			err = errors.New("No more devices can get notifications. Ask the admin to remove an old one")
			return false
		}
		added = true
		st.Devices = append(st.Devices, d)
		return true
	})
	return
}

func (w *WebApp) removeDevice(match func(PushDevice) bool) (n int) {
	w.change(func(st *webAppState) bool {
		before := len(st.Devices)
		st.Devices = slices.DeleteFunc(st.Devices, match)
		n = before - len(st.Devices)
		return n > 0
	})
	return
}

// announce adds to the history and queues it for every registered device
func (w *WebApp) announce(alerts []Alert, now time.Time) {
	if len(alerts) == 0 {
		return
	}
	w.change(func(st *webAppState) bool {
		for _, a := range alerts {
			p := pastAlert{a.Title, a.Text, a.Urgent, now.Unix()}
			st.History = append(st.History, p)
			if len(st.Devices) > 0 {
				it := pushItem{p, map[string]bool{}}
				for _, d := range st.Devices {
					it.to[d.ID] = true
				}
				w.queue = append(w.queue, it)
			}
		}
		st.History = st.History[max(0, len(st.History)-historyKeep):]
		w.queue = w.queue[max(0, len(w.queue)-pushQueueMax):]
		return true
	})
}

// flush sends what is waiting. A device that fails this round doesn't hold up the others
func (w *WebApp) flush(now time.Time, lang string) {
	w.send.Lock()
	defer w.send.Unlock()
	w.mu.Lock()
	w.queue = slices.DeleteFunc(w.queue, func(it pushItem) bool {
		return len(it.to) == 0 || now.Sub(time.Unix(it.alert.At, 0)).Abs() > pushKeep
	})
	queue, devs := slices.Clone(w.queue), slices.Clone(w.st.Devices)
	w.mu.Unlock()
	if len(queue) == 0 {
		return
	}
	key, err := w.key()
	if err != nil {
		return
	}
	failed := map[string]bool{}
	for _, it := range queue {
		for _, d := range devs {
			w.mu.Lock()
			want := it.to[d.ID]
			w.mu.Unlock()
			if !want || failed[d.ID] || failed[pushHost(d)] {
				continue
			}
			err := sendPush(key, d, it.alert.in(lang))
			w.setError(d.ID, err)
			if errors.Is(err, errPushGone) {
				w.removeDevice(func(x PushDevice) bool { return x.ID == d.ID })
				failed[d.ID] = true
				err = nil
			}
			if errors.Is(err, errPushRetry) {
				failed[d.ID] = true
				failed[pushHost(d)] = errors.Is(err, errPushNet) // the internet is down: don't wait for a timeout on every device
				continue
			}
			w.mu.Lock()
			delete(it.to, d.ID)
			w.mu.Unlock()
		}
	}
}

func pushHost(d PushDevice) string {
	u, _ := url.Parse(d.Endpoint)
	if u == nil {
		return ""
	}
	return "host " + u.Host
}

func (w *WebApp) setError(id string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.errs == nil {
		w.errs = map[string]string{}
	}
	delete(w.errs, id)
	if err != nil {
		w.errs[id] = err.Error()
	}
}

// pruneDevices stops sending to deleted users or after a password change. The latter get a last message, so it doesn't just go silent
func (a *App) pruneDevices() {
	c := a.config()
	var bye []PushDevice
	n := a.app.removeDevice(func(d PushDevice) bool {
		u, ok := c.user(d.User)
		if ok && u.bind() != d.Bind {
			bye = append(bye, d)
		}
		return !ok || u.bind() != d.Bind
	})
	if n == 0 || len(bye) == 0 {
		return
	}
	key, err := a.app.key()
	if err != nil {
		return
	}
	for _, d := range bye {
		sendPush(key, d, pastAlert{Title: "Please sign in again", Text: "The password was changed. Open the app and sign in again to keep getting notifications", At: time.Now().Unix()}.in(a.lang(nil)))
	}
}

// ---- API ----

// cookieName keeps HTTPS cookies apart, or a Secure cookie would stop sign-in over HTTP on the same name
func cookieName(r *http.Request, base string) string {
	if r.TLS != nil {
		return "__Host-" + base
	}
	return base
}

func setCookie(w http.ResponseWriter, r *http.Request, base, value string, life time.Duration) {
	c := &http.Cookie{Name: cookieName(r, base), Value: value, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, MaxAge: int(life.Seconds())}
	if life <= 0 {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

type pushReq struct {
	Label string `json:"label"`
	Sub   struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	} `json:"sub"`
}

func (a *App) webAppRoutes(m *http.ServeMux) {
	user := func(h func(w http.ResponseWriter, r *http.Request, u User)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u, ok := a.fileUser(r)
			if !ok {
				deny(w)
				return
			}
			h(w, r, u)
		}
	}
	post := func(path string, h func(r *http.Request, u User, q pushReq) error) {
		m.HandleFunc("POST /api/app/"+path, user(func(w http.ResponseWriter, r *http.Request, u User) {
			if q, ok := decodeJSON[pushReq](w, r); ok {
				reply(w, map[string]bool{"ok": true}, h(r, u, q))
			}
		}))
	}
	mine := func(u User, endpoint string) func(PushDevice) bool {
		return func(d PushDevice) bool { return d.User == u.Name && d.Endpoint == endpoint }
	}
	m.HandleFunc("GET /api/app/alerts", user(func(w http.ResponseWriter, r *http.Request, u User) {
		key, err := a.app.key()
		if err != nil {
			reply(w, nil, err)
			return
		}
		pub, _ := key.PublicKey.Bytes()
		a.app.mu.Lock()
		past := append([]pastAlert{}, a.app.st.History...)
		a.app.mu.Unlock()
		slices.Reverse(past)
		reply(w, map[string]any{"key": base64.RawURLEncoding.EncodeToString(pub), "active": a.notifier.current(), "history": past}, nil)
	}))
	post("subscribe", func(r *http.Request, u User, q pushReq) error {
		d := PushDevice{ID: rand.Text(), Endpoint: q.Sub.Endpoint, User: u.Name, Bind: u.bind(), Label: cutRunes(q.Label, 40), Site: "https://" + r.Host, Since: time.Now().Unix()}
		if err := d.setKeys(q.Sub.Keys.P256dh, q.Sub.Keys.Auth); err != nil {
			return err
		}
		key, err := a.app.key() // before adding the device: making a new key removes all old devices
		if err != nil {
			return err
		}
		added, err := a.app.addDevice(d)
		if err != nil || !added {
			return err
		}
		text := "You will be told here when a disk has a problem, data is damaged, or space is running out"
		if n := len(a.notifier.current()); n > 0 {
			text = "Something needs attention right now. Open the app to read it"
		}
		return sendPush(key, d, pastAlert{Title: "Notifications are on", Text: text, At: time.Now().Unix()}.in(a.lang(nil)))
	})
	post("unsubscribe", func(_ *http.Request, u User, q pushReq) error {
		a.app.removeDevice(mine(u, q.Sub.Endpoint))
		return nil
	})
	post("test", func(_ *http.Request, u User, q pushReq) error {
		devs := a.app.devices()
		i := slices.IndexFunc(devs, mine(u, q.Sub.Endpoint))
		if i < 0 {
			return errors.New("Notifications are not turned on for this device")
		}
		key, err := a.app.key()
		if err != nil {
			return err
		}
		err = sendPush(key, devs[i], pastAlert{Title: "TinyNAS", Text: "Notifications work", At: time.Now().Unix()}.in(a.lang(nil)))
		a.app.setError(devs[i].ID, err)
		return err
	})
}

type deviceView struct {
	ID    string `json:"id"`
	User  string `json:"user"`
	Label string `json:"label"`
	Since int64  `json:"since"`
	Error string `json:"error,omitempty"`
}

func (w *WebApp) view() []deviceView {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []deviceView{}
	for _, d := range w.st.Devices {
		out = append(out, deviceView{d.ID, d.User, d.Label, d.Since, w.errs[d.ID]})
	}
	return out
}

func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
