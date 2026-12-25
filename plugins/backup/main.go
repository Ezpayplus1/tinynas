// ปลั๊กอินสำรองนอกบ้าน: ตั้งเวลา แสดงผล และกู้ไฟล์ โดยใช้ restic
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"tinynas-plugins/host"
)

//go:embed ui.html
var page []byte

const (
	stateFile  = "/data/state.json"
	restoreDir = "/share/restore"
	staleAfter = 3 * 24 * time.Hour
	retryAfter = time.Hour
	pruneEvery = 7 * 24 * time.Hour
)

type entry struct {
	Time    int64  `json:"time"`
	Kind    string `json:"kind"` // backup, restore
	OK      bool   `json:"ok"`
	Text    string `json:"text"`
	Seconds int    `json:"seconds"`
}

type saved struct {
	LastOK    int64   `json:"last_ok"`
	LastTry   int64   `json:"last_try"`
	LastPrune int64   `json:"last_prune"`
	Fails     int     `json:"fails"`
	Error     string  `json:"error"`
	History   []entry `json:"history"`
}

type server struct {
	r     restic
	bad   error // ตั้งค่าไม่ครบ
	cfg   host.Config
	ctx   context.Context
	mu    sync.Mutex
	st    saved
	job   string // ว่าง = ไม่มีงาน
	done  float64
	path  string // stateFile เปลี่ยนได้ตอนทดสอบ
	begun time.Time
}

func (s *server) save() {
	b, _ := json.Marshal(s.st)
	if err := os.WriteFile(s.path+".new", b, 0600); err == nil {
		err = os.Rename(s.path+".new", s.path)
		if err != nil {
			log.Print(err)
		}
	}
}

func size(n uint64) string {
	f, u := float64(n), 0
	for f >= 1000 && u < 4 {
		f /= 1000
		u++
	}
	return fmt.Sprintf("%.3g %s", f, []string{"B", "KB", "MB", "GB", "TB"}[u])
}

// due บอกว่าถึงเวลาสำรองหรือยัง: ครั้งแรกทำทันที พลาดเวลาเพราะเครื่องปิดก็ทำทันทีที่เปิด ล้มเหลวลองใหม่ทุกชั่วโมง
func due(now time.Time, at string, st saved) bool {
	if now.Year() < 2026 { // นาฬิกายังไม่ได้ตั้ง
		return false
	}
	if st.LastTry == 0 {
		return true
	}
	last := time.Unix(st.LastTry, 0)
	if last.After(now.Add(time.Hour)) { // เคยจดเวลาไว้ผิดไปในอนาคต
		return true
	}
	if st.Error != "" && now.Sub(last) >= retryAfter {
		return true
	}
	t, err := time.Parse("15:04", at)
	if err != nil {
		return now.Sub(last) >= 24*time.Hour
	}
	now = now.UTC()
	slot := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, time.UTC)
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -1)
	}
	return last.Before(slot)
}

// begin จองให้มีงานเดียวในเวลาเดียวกัน
func (s *server) begin(kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bad != nil {
		return s.bad
	}
	if s.job != "" {
		return errors.New("มีงานอื่นทำอยู่ รอให้เสร็จก่อน")
	}
	s.job, s.done, s.begun = kind, 0, time.Now()
	return nil
}

func (s *server) finish(kind, text string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := entry{Time: time.Now().Unix(), Kind: kind, OK: err == nil, Text: text, Seconds: int(time.Since(s.begun).Seconds())}
	if err != nil {
		e.Text = err.Error()
		log.Printf("%s: %v", kind, err)
	}
	s.st.History = append([]entry{e}, s.st.History...)
	if len(s.st.History) > 40 {
		s.st.History = s.st.History[:40]
	}
	s.job = ""
	s.save()
	s.report()
}

// report ต้องถือ s.mu ล้มเหลวครั้งเดียวอาจแค่เน็ตหลุด จึงแจ้งเตือนมือถือเมื่อพลาดสามครั้งติดหรือไม่ได้สำรองเกินสามวัน
func (s *server) report() {
	ago := time.Since(time.Unix(s.st.LastOK, 0))
	last := "ยังไม่เคยสำรองสำเร็จ"
	if s.st.LastOK > 0 {
		last = "สำรองล่าสุด " + since(ago)
	}
	switch {
	case s.bad != nil:
		host.Status("error", "%v", s.bad)
	case s.st.Error != "" && (s.st.Fails >= 3 || s.st.LastOK > 0 && ago > staleAfter):
		host.Status("error", "สำรองไม่สำเร็จ: %s (%s)", s.st.Error, last)
	case s.st.Error != "":
		host.Status("warn", "สำรองไม่สำเร็จ จะลองใหม่เอง: %s (%s)", s.st.Error, last)
	case s.job == "backup":
		host.Status("ok", "กำลังสำรอง… (%s)", last)
	default:
		host.Status("ok", "%s", last)
	}
}

func since(d time.Duration) string {
	switch {
	case d < 2*time.Hour:
		return "เมื่อไม่นานนี้"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d ชั่วโมงก่อน", int(d.Hours()))
	}
	return fmt.Sprintf("%d วันก่อน", int(d.Hours()/24))
}

func (s *server) backup() {
	s.mu.Lock()
	s.report()
	s.mu.Unlock()
	sum, partial, err := s.r.backup(s.ctx, func(p float64) { s.mu.Lock(); s.done = p; s.mu.Unlock() })
	text := fmt.Sprintf("ไฟล์ใหม่ %d แก้ไข %d ส่งเพิ่ม %s จากทั้งหมด %d ไฟล์ %s", sum.New, sum.Changed, size(sum.Added), sum.Files, size(sum.Bytes))
	now := time.Now()
	if err == nil {
		if partial {
			text += " · มีบางไฟล์อ่านไม่ได้และไม่ถูกสำรอง ดูในบันทึกของปลั๊กอิน"
		}
		s.mu.Lock()
		s.st.LastOK = now.Unix()
		prune := now.Sub(time.Unix(s.st.LastPrune, 0)) > pruneEvery
		s.mu.Unlock()
		if ferr := s.r.forget(s.ctx, prune); ferr != nil { // ปลายทางแบบเพิ่มได้อย่างเดียวจะปฏิเสธ ข้อมูลที่เพิ่งสำรองยังใช้ได้
			text += " · ลบชุดเก่าไม่ได้: " + ferr.Error()
		} else if prune {
			if err = s.r.check(s.ctx); err != nil {
				err = fmt.Errorf("ตรวจข้อมูลสำรองแล้วพบปัญหา: %w", err)
			} else {
				text += " · ตรวจข้อมูลสำรองแล้วไม่พบปัญหา"
			}
			s.mu.Lock()
			s.st.LastPrune = now.Unix()
			s.mu.Unlock()
		}
	}
	if s.ctx.Err() != nil { // NAS กำลังปิด ไม่นับเป็นความล้มเหลว จะทำใหม่เมื่อเปิด
		return
	}
	s.mu.Lock()
	s.st.LastTry = now.Unix()
	if err != nil {
		s.st.Error, s.st.Fails = err.Error(), s.st.Fails+1
	} else {
		s.st.Error, s.st.Fails = "", 0
	}
	s.mu.Unlock()
	s.finish("backup", text, err)
}

func (s *server) loop() {
	for wait := 20 * time.Second; ; wait = time.Minute {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(wait):
		}
		s.mu.Lock()
		go1 := s.bad == nil && s.job == "" && due(time.Now(), s.cfg.Settings["at"], s.st)
		s.report()
		s.mu.Unlock()
		if go1 && s.begin("backup") == nil {
			s.backup()
		}
	}
}

// ---- หน้าเว็บ TinyNAS ตรวจแล้วว่าเป็นผู้ดูแล ----

var snapRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func cleanPath(p string) (string, error) {
	if p == "" {
		p = "/shares"
	}
	if path.Clean(p) != p || p != "/shares" && !strings.HasPrefix(p, "/shares/") {
		return "", errors.New("ที่อยู่ไฟล์ไม่ถูกต้อง")
	}
	return p, nil
}

func (s *server) canRestore() bool {
	fi, err := os.Stat(restoreDir)
	return err == nil && fi.IsDir()
}

func (s *server) handler() http.Handler {
	m := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any, err error) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			v = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(v)
	}
	ok := map[string]bool{"ok": true}
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'")
		w.Write(page)
	})
	m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		problem := ""
		if s.bad != nil {
			problem = s.bad.Error()
		}
		shares := []string{}
		for _, x := range s.cfg.Shares {
			shares = append(shares, x.Name)
		}
		reply(w, map[string]any{"problem": problem, "job": s.job, "done": s.done, "last_ok": s.st.LastOK, "error": s.st.Error, "history": append([]entry{}, s.st.History...),
			"shares": shares, "url": s.cfg.Settings["url"], "at": s.cfg.Settings["at"], "restore": s.cfg.Settings["restore"], "can_restore": s.canRestore()}, nil)
	})
	m.HandleFunc("POST /api/backup", func(w http.ResponseWriter, r *http.Request) {
		err := s.begin("backup")
		if err == nil {
			go s.backup()
		}
		reply(w, ok, err)
	})
	m.HandleFunc("GET /api/snapshots", func(w http.ResponseWriter, r *http.Request) {
		if s.bad != nil {
			reply(w, nil, s.bad)
			return
		}
		l, err := s.r.snapshots(r.Context())
		if exitCode(err) == 10 {
			l, err = []snapshot{}, nil
		}
		reply(w, l, err)
	})
	m.HandleFunc("GET /api/ls", func(w http.ResponseWriter, r *http.Request) {
		p, err := cleanPath(r.URL.Query().Get("path"))
		if snap := r.URL.Query().Get("snap"); err == nil && s.bad == nil && snapRe.MatchString(snap) {
			l, more, err := s.r.ls(r.Context(), snap, p)
			reply(w, map[string]any{"entries": l, "more": more}, err)
			return
		}
		reply(w, nil, errors.Join(err, s.bad, errors.New("เลือกชุดสำรอง")))
	})
	m.HandleFunc("POST /api/restore", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Snap, Path string
			Dir        bool
		}
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&q)
		p, perr := cleanPath(q.Path)
		switch {
		case err != nil || !snapRe.MatchString(q.Snap):
			err = errors.New("ข้อมูลไม่ถูกต้อง")
		case perr != nil:
			err = perr
		case !s.canRestore():
			err = errors.New("เลือกแชร์ที่ใช้วางไฟล์ตอนกู้คืนในหน้าตั้งค่าปลั๊กอินก่อน")
		default:
			err = s.begin("restore")
		}
		if err == nil {
			go func() {
				dir := "กู้คืน " + time.Now().UTC().Format("2006-01-02 150405")
				err := s.r.restore(s.ctx, q.Snap, p, q.Dir, path.Join(restoreDir, dir))
				s.finish("restore", fmt.Sprintf("กู้ %s ไว้ในโฟลเดอร์ “%s” ของแชร์ %s", strings.TrimPrefix(p, "/shares/"), dir, s.cfg.Settings["restore"]), err)
			}()
		}
		reply(w, ok, err)
	})
	return m
}

func main() {
	c := host.Load()
	ctx, cancel := context.WithCancel(context.Background())
	s := &server{cfg: c, ctx: ctx, path: stateFile}
	s.r, s.bad = newRestic(c)
	if b, err := os.ReadFile(stateFile); err == nil && json.Unmarshal(b, &s.st) != nil {
		log.Print("อ่านประวัติเดิมไม่ได้ เริ่มนับใหม่")
	}
	s.report()
	go func() { <-host.Stop(); cancel() }()
	loop := make(chan struct{})
	go func() { s.loop(); close(loop) }()
	if err := host.Serve(s.handler()); err != nil {
		log.Fatal(err)
	}
	cancel()
	<-loop // รอ restic ปลดล็อกปลายทาง
}
