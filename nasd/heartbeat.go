package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// เตือนเมื่อ NAS ดับ: เครื่องที่ดับไปแล้วเตือนเองไม่ได้ จึงเรียก URL ของบริการเฝ้าดูเป็นระยะ
// เมื่อเงียบไป บริการนั้นเป็นคนเตือน ใช้ได้กับ Healthchecks, Uptime Kuma และบริการแบบเดียวกัน

const beatEvery = 5 * time.Minute

type Heartbeat struct {
	mu   sync.Mutex
	last time.Time // ครั้งล่าสุดที่สำเร็จ
	err  string
	wake chan struct{}
}

func checkWatchURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || len(s) > 500 {
		return errors.New("ใส่ที่อยู่เต็มที่ได้จากบริการเฝ้าดู ขึ้นต้นด้วย https://")
	}
	return nil
}

func beat(to string) error {
	r, err := http.NewRequest("GET", to, nil)
	if err != nil {
		return err
	}
	r.Header.Set("User-Agent", "TinyNAS")
	c := http.Client{Timeout: 20 * time.Second}
	defer c.CloseIdleConnections()
	res, err := c.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // ไม่แสดง URL เต็ม เพราะเป็นความลับ
			err = ue.Err
		}
		return fmt.Errorf("ติดต่อบริการเฝ้าดูไม่ได้: %w", err)
	}
	io.CopyN(io.Discard, res.Body, 4096)
	res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("บริการเฝ้าดูตอบว่า %s", res.Status)
	}
	return nil
}

func (h *Heartbeat) run(a *App) {
	for {
		wait := beatEvery
		if to := a.config().Watch; to != "" && !a.closing.Load() {
			err := beat(to)
			h.mu.Lock()
			if h.err = ""; err == nil {
				h.last = time.Now()
			} else {
				h.err, wait = err.Error(), time.Minute
			}
			h.mu.Unlock()
		} else {
			wait = 15 * time.Second // เพิ่งเริ่มระบบ การตั้งค่าอาจยังโหลดไม่เสร็จ
		}
		select {
		case <-time.After(wait):
		case <-h.wake:
		}
	}
}

func (h *Heartbeat) view(to string) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := map[string]any{"on": to != "", "error": h.err}
	if u, err := url.Parse(to); err == nil && to != "" {
		m["host"] = u.Host
	}
	if !h.last.IsZero() {
		m["last"] = h.last.Unix()
	}
	return m
}

func (a *App) heartbeatRoutes(post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	post("watch", false, func(w http.ResponseWriter, q req) error {
		to := strings.TrimSpace(q.Server)
		if to != "" {
			if err := checkWatchURL(to); err != nil {
				return err
			}
			if err := beat(to); err != nil { // ลองจริงก่อนบันทึก
				return err
			}
		}
		return locked(func(req) error {
			err := a.saveOnly(func(c *Config) error { c.Watch = to; return nil })
			if err == nil {
				a.heartbeat.mu.Lock()
				a.heartbeat.err, a.heartbeat.last = "", time.Time{}
				if to != "" {
					a.heartbeat.last = time.Now()
				}
				a.heartbeat.mu.Unlock()
			}
			return err
		})(w, q)
	})
}
