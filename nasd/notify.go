package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const defaultNtfy = "https://ntfy.sh"

type NotifyConfig struct {
	Enabled bool   `json:"enabled"`
	Server  string `json:"server,omitempty"`
	Topic   string `json:"topic,omitempty"` // ใครรู้ชื่อนี้ก็อ่านข้อความได้ จึงต้องสุ่มให้เดาไม่ได้
}

func newTopic() string { return "tinynas-" + strings.ToLower(rand.Text()) }

func (c NotifyConfig) server() string {
	if c.Server == "" {
		return defaultNtfy
	}
	return strings.TrimRight(c.Server, "/")
}

type Alert struct {
	Key    string `json:"-"`
	Title  string `json:"title"`
	Text   string `json:"text"`
	Urgent bool   `json:"urgent"`
}

func (c NotifyConfig) send(a Alert) error {
	prio, tag := 3, "information_source"
	if a.Urgent {
		prio, tag = 5, "rotating_light"
	}
	b, _ := json.Marshal(map[string]any{"topic": c.Topic, "title": a.Title, "message": a.Text, "priority": prio, "tags": []string{tag}})
	h := http.Client{Timeout: 20 * time.Second}
	r, err := h.Post(c.server(), "application/json", bytes.NewReader(b))
	if err != nil {
		return errors.New("ติดต่อเซิร์ฟเวอร์แจ้งเตือนไม่ได้: " + err.Error())
	}
	r.Body.Close()
	if r.StatusCode/100 != 2 {
		return fmt.Errorf("เซิร์ฟเวอร์แจ้งเตือนตอบว่า %s", r.Status)
	}
	return nil
}

const (
	remindEvery = 7 * 24 * time.Hour
	changeEvery = 6 * time.Hour // เรื่องเดิมแต่ตัวเลขเปลี่ยน ไม่ส่งถี่กว่านี้
	forgetAfter = time.Hour     // หายแล้วกลับมาใหม่ภายในเวลานี้ถือเป็นเรื่องเดิม
)

type sentAlert struct {
	at, seen time.Time
	text     string
}

// Notifier ตัดสินว่าเรื่องไหนต้องส่ง และเก็บคิวไว้ลองใหม่เมื่อเน็ตล่ม
type Notifier struct {
	mu      sync.Mutex
	sent    map[string]sentAlert
	queue   []Alert // รอส่ง ntfy
	fresh   []Alert // รอเข้าแอป
	active  []Alert // เรื่องที่ยังเป็นอยู่ตอนนี้
	lastErr string
}

func (n *Notifier) update(now time.Time, active []Alert) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.sent == nil {
		n.sent = map[string]sentAlert{}
	}
	n.active = active
	for _, a := range active {
		old, known := n.sent[a.Key]
		age := now.Sub(old.at)
		if !known || age >= remindEvery || a.Text != old.text && age >= changeEvery {
			n.queue, n.fresh = append(n.queue, a), append(n.fresh, a)
			old = sentAlert{at: now, text: a.Text}
		}
		old.seen = now
		n.sent[a.Key] = old
	}
	for k, s := range n.sent {
		if now.Sub(s.seen) >= forgetAfter {
			delete(n.sent, k)
		}
	}
	if len(n.queue) > 30 {
		n.queue = n.queue[len(n.queue)-30:]
	}
}

func (n *Notifier) event(a Alert) {
	n.mu.Lock()
	n.queue, n.fresh = append(n.queue, a), append(n.fresh, a)
	n.mu.Unlock()
}

// flush ส่งตามลำดับ หยุดที่ตัวแรกที่ส่งไม่ได้แล้วค่อยลองใหม่รอบหน้า
func (n *Notifier) flush(c NotifyConfig) {
	for {
		n.mu.Lock()
		if !c.Enabled {
			n.queue, n.lastErr = nil, ""
		}
		if len(n.queue) == 0 {
			n.mu.Unlock()
			return
		}
		a := n.queue[0]
		n.mu.Unlock()
		err := c.send(a)
		n.mu.Lock()
		if err != nil {
			n.lastErr = err.Error()
			n.mu.Unlock()
			return
		}
		n.lastErr = ""
		if len(n.queue) > 0 && n.queue[0] == a {
			n.queue = n.queue[1:]
		}
		n.mu.Unlock()
	}
}

// resend ส่งเรื่องที่ค้างอยู่เข้า ntfy ที่เพิ่งเปิด โดยไม่ส่งซ้ำเข้าแอป
func (n *Notifier) resend() {
	n.mu.Lock()
	n.queue, n.lastErr = slices.Clone(n.active), ""
	n.mu.Unlock()
}

// take หยิบเรื่องใหม่ไปเข้าแอป
func (n *Notifier) take() []Alert {
	n.mu.Lock()
	defer n.mu.Unlock()
	f := n.fresh
	n.fresh = nil
	return f
}

func (n *Notifier) current() []Alert {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Alert{}, n.active...)
}

func (n *Notifier) lastError() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lastErr
}

// findAlerts รวมทุกเรื่องที่เจ้าของควรรู้ในขณะนี้
func findAlerts(now time.Time, hasPool bool, p PoolStatus, disks []Disk, health map[string]DiskHealth, sc ScrubStatus, v VPNStatus) (out []Alert) {
	add := func(key, title, text string, urgent bool) {
		out = append(out, Alert{key, title, text, urgent})
	}
	switch {
	case !hasPool:
	case p.State == "degraded":
		add("pool", "ดิสก์ในที่เก็บข้อมูลหายไป", p.Detail, true)
	case p.State == "readonly":
		add("pool", "ที่เก็บข้อมูลหยุดเขียน", p.Detail, true)
	case p.State == "missing" || p.State == "error":
		add("pool", "เปิดที่เก็บข้อมูลไม่ได้", p.Detail, true)
	}
	if p.Errors > 0 {
		add("errors", "ดิสก์มีข้อผิดพลาด", fmt.Sprintf("พบ %d ครั้ง ควรสำรองข้อมูลและเตรียมเปลี่ยนดิสก์", p.Errors), true)
	}
	if lowSpace(p) {
		add("space", "พื้นที่ใกล้เต็ม", fmt.Sprintf("เหลือไม่ถึง 10%% (%.1f GB)", float64(p.Free)/1e9), false)
	}
	for _, d := range disks {
		if h := health[diskKey(d)]; h.Level == "warn" || h.Level == "fail" {
			add("smart/"+diskKey(d), "สุขภาพดิสก์ "+d.Name, strings.TrimSpace(d.Model+" "+d.Serial)+": "+joinIssues(h), h.Level == "fail")
		}
	}
	if sc.Checked && sc.Uncorrectable > 0 {
		add("scrub", "ข้อมูลเสียที่ซ่อมไม่ได้", fmt.Sprintf("ตรวจพบ %d จุด กู้ไฟล์จากข้อมูลสำรอง", sc.Uncorrectable), true)
	} else if sc.Checked && sc.Corrected > 0 {
		add("scrub", "ซ่อมข้อมูลเสียแล้ว", fmt.Sprintf("ซ่อม %d จุดจากสำเนาอีกลูก ดิสก์อาจเริ่มเสื่อม", sc.Corrected), false)
	}
	if v.State == "on" && v.Expires != nil && v.Expires.Sub(now) < 14*24*time.Hour {
		add("vpn", "VPN ใกล้หมดอายุ", fmt.Sprintf("เหลือ %d วัน ปิดวันหมดอายุหรือเข้าสู่ระบบใหม่ก่อนออกจากบ้าน", max(0, int(v.Expires.Sub(now).Hours()/24))), false)
	}
	return
}
