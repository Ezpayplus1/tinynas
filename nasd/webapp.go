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

// สิ่งที่แอปบนมือถือต้องจำข้ามการรีบูต: การเข้าสู่ระบบ เครื่องที่รับแจ้งเตือน และประวัติแจ้งเตือน
// เก็บบน USB แยกจาก config.json เพราะต้องเตือนได้แม้ดิสก์ข้อมูลพัง และรุ่นเก่าที่ย้อนกลับไปจะไม่ลบทิ้ง

const (
	webAppSaved  = "webapp.json"
	userLife     = 90 * 24 * time.Hour // ต่ออายุเองเมื่อยังใช้อยู่
	maxSessions  = 20                  // ต่อผู้ใช้
	maxDevices   = 30
	historyKeep  = 50
	pushKeep     = 3 * 24 * time.Hour
	pushQueueMax = 30
)

type userSession struct {
	Name string    `json:"name"`
	Bind string    `json:"bind"` // ผูกกับรหัสผ่าน: เปลี่ยนรหัส = ใช้ไม่ได้ทันที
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

type pastAlert struct {
	Title  string `json:"title"`
	Text   string `json:"text"`
	Urgent bool   `json:"urgent"`
	At     int64  `json:"at"`
}

type webAppState struct {
	Key      []byte                 `json:"key,omitempty"` // กุญแจ VAPID ของเครื่องนี้
	Sessions map[string]userSession `json:"sessions"`      // กุญแจคือ SHA-256 ของคุกกี้ ไฟล์หลุดก็ใช้เข้าสู่ระบบไม่ได้
	Devices  []PushDevice           `json:"devices"`
	History  []pastAlert            `json:"history"`
}

type pushItem struct {
	alert pastAlert
	to    map[string]bool // เครื่องที่ยังส่งไม่ถึง
}

type WebApp struct {
	wr    sync.Mutex // เขียน USB ทีละครั้งตามลำดับ
	mu    sync.Mutex
	st    webAppState
	queue []pushItem
	errs  map[string]string
	send  sync.Mutex // ส่งทีละรอบ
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
		return // หายหรือเสีย: แค่ต้องเข้าสู่ระบบใหม่ แอปจะลงทะเบียนรับแจ้งเตือนใหม่เอง
	}
	w.mu.Lock()
	w.st = st
	w.mu.Unlock()
}

// change แก้ค่าแล้วบันทึก ถ้าเขียน USB ไม่ได้ ค่าในแรมยังใช้งานได้จนกว่าจะรีบูต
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

// ---- เซสชันผู้ใช้ ----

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

// extend ต่ออายุเมื่อเหลือไม่ถึงสองในสาม จึงเขียน USB อย่างมากเดือนละครั้งต่อเครื่อง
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

// ---- เครื่องที่รับแจ้งเตือน ----

// key คืนกุญแจ VAPID สร้างครั้งแรกเมื่อมีคนเปิดหน้าแจ้งเตือน
func (w *WebApp) key() (*ecdsa.PrivateKey, error) {
	w.mu.Lock()
	b := w.st.Key
	w.mu.Unlock()
	if k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), b); err == nil {
		return k, nil
	}
	w.change(func(st *webAppState) bool {
		if _, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), st.Key); err == nil {
			b = st.Key // อีกคำขอสร้างไปก่อนแล้ว
			return false
		}
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return false
		}
		if b, err = k.Bytes(); err != nil {
			return false
		}
		st.Key, st.Devices = b, nil // เครื่องเดิมผูกกับกุญแจเก่า
		return true
	})
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
}

func (w *WebApp) devices() []PushDevice {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.st.Devices)
}

// addDevice คืน true เมื่อเป็นเครื่องใหม่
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
			err = errors.New("มีเครื่องรับแจ้งเตือนครบจำนวนแล้ว ให้ผู้ดูแลลบเครื่องเก่าออกก่อน")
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

// announce เก็บเข้าประวัติ และเข้าคิวส่งไปทุกเครื่องที่ลงทะเบียนไว้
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

// flush ส่งที่ค้างอยู่ เครื่องที่ส่งไม่ได้รอบนี้ไม่ทำให้เครื่องอื่นต้องรอ
func (w *WebApp) flush(now time.Time) {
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
			err := sendPush(key, d, it.alert)
			w.setError(d.ID, err)
			if errors.Is(err, errPushGone) {
				w.removeDevice(func(x PushDevice) bool { return x.ID == d.ID })
				failed[d.ID] = true
				err = nil
			}
			if errors.Is(err, errPushRetry) {
				failed[d.ID] = true
				failed[pushHost(d)] = errors.Is(err, errPushNet) // เน็ตล่ม: ไม่ต้องรอหมดเวลาทีละเครื่อง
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

// pruneDevices เลิกส่งให้ผู้ใช้ที่ถูกลบหรือเปลี่ยนรหัส กรณีหลังบอกให้รู้ตัวก่อน จะได้ไม่เงียบหายไปเฉย ๆ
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
		sendPush(key, d, pastAlert{Title: "ต้องเข้าสู่ระบบใหม่", Text: "รหัสผ่านถูกเปลี่ยน เปิดแอปแล้วเข้าสู่ระบบอีกครั้งเพื่อรับแจ้งเตือนต่อ", At: time.Now().Unix()})
	}
}

// ---- API ----

// cookieName แยกคุกกี้ของ HTTPS ออก ไม่เช่นนั้นคุกกี้แบบ Secure จะกันไม่ให้ HTTP ชื่อเดียวกันเข้าสู่ระบบได้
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
				http.Error(w, `{"error":"กรุณาเข้าสู่ระบบ"}`, http.StatusUnauthorized)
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
		key, err := a.app.key() // ก่อนเพิ่มเครื่อง: การสร้างกุญแจใหม่ล้างเครื่องเดิมทั้งหมด
		if err != nil {
			return err
		}
		added, err := a.app.addDevice(d)
		if err != nil || !added {
			return err
		}
		text := "จะเตือนที่นี่เมื่อดิสก์มีปัญหา ข้อมูลเสีย หรือพื้นที่ใกล้เต็ม"
		if n := len(a.notifier.current()); n > 0 {
			text = "ตอนนี้มีเรื่องที่ต้องดูอยู่แล้ว เปิดแอปเพื่ออ่าน"
		}
		return sendPush(key, d, pastAlert{Title: "เปิดแจ้งเตือนแล้ว", Text: text, At: time.Now().Unix()})
	})
	post("unsubscribe", func(_ *http.Request, u User, q pushReq) error {
		a.app.removeDevice(mine(u, q.Sub.Endpoint))
		return nil
	})
	post("test", func(_ *http.Request, u User, q pushReq) error {
		devs := a.app.devices()
		i := slices.IndexFunc(devs, mine(u, q.Sub.Endpoint))
		if i < 0 {
			return errors.New("เครื่องนี้ยังไม่ได้เปิดแจ้งเตือน")
		}
		key, err := a.app.key()
		if err != nil {
			return err
		}
		err = sendPush(key, devs[i], pastAlert{Title: "TinyNAS", Text: "แจ้งเตือนใช้งานได้แล้ว", At: time.Now().Unix()})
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
