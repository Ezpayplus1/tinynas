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
	Topic   string `json:"topic,omitempty"` // anyone who knows this name can read the messages, so it must be random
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

func (a Alert) in(lang string) Alert {
	a.Title, a.Text = tr(lang, a.Title), tr(lang, a.Text)
	return a
}

func (c NotifyConfig) send(a Alert) error {
	prio, tag := 3, "information_source"
	if a.Urgent {
		prio, tag = 5, "rotating_light"
	}
	b, _ := json.Marshal(map[string]any{"topic": c.Topic, "title": signed(a.Title), "message": a.Text, "priority": prio, "tags": []string{tag}})
	h := http.Client{Timeout: 20 * time.Second}
	r, err := h.Post(c.server(), "application/json", bytes.NewReader(b))
	if err != nil {
		return errors.New("Can't reach the notification server: " + err.Error())
	}
	r.Body.Close()
	if r.StatusCode/100 != 2 {
		return fmt.Errorf("The notification server answered %s", r.Status)
	}
	return nil
}

const (
	remindEvery = 7 * 24 * time.Hour
	changeEvery = 6 * time.Hour // same matter with other numbers: not sent more often than this
	forgetAfter = time.Hour     // gone and back within this time counts as the same matter
)

type sentAlert struct {
	at, seen time.Time
	text     string
}

// Notifier decides what to send and keeps a queue to try again when the internet is down
type Notifier struct {
	mu      sync.Mutex
	sent    map[string]sentAlert
	queue   []Alert // waiting for ntfy
	fresh   []Alert // waiting for the app
	active  []Alert // matters that are still true now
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

// flush sends in order. It stops at the first one that fails and tries again next round
func (n *Notifier) flush(c NotifyConfig, lang string) {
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
		err := c.send(a.in(lang))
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

// resend sends open matters to ntfy when it was just turned on, without sending them to the app again
func (n *Notifier) resend() {
	n.mu.Lock()
	n.queue, n.lastErr = slices.Clone(n.active), ""
	n.mu.Unlock()
}

// take gets new matters for the app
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

// findAlerts collects everything the owner should know right now
func findAlerts(now time.Time, hasPool bool, p PoolStatus, disks []Disk, health map[string]DiskHealth, sc ScrubStatus, v VPNStatus) (out []Alert) {
	add := func(key, title, text string, urgent bool) {
		out = append(out, Alert{key, title, text, urgent})
	}
	switch {
	case !hasPool:
	case p.State == "degraded":
		add("pool", "A storage disk is missing", p.Detail, true)
	case p.State == "readonly":
		add("pool", "Storage stopped writing", p.Detail, true)
	case p.State == "missing" || p.State == "error":
		add("pool", "Can't open the storage", p.Detail, true)
	}
	if p.Errors > 0 {
		add("errors", "Disk errors", fmt.Sprintf("Found %d error(s). Back up your data and get a replacement disk ready", p.Errors), true)
	}
	if lowSpace(p) {
		add("space", "Space is running out", fmt.Sprintf("Less than 10%% left (%.1f GB)", float64(p.Free)/1e9), false)
	}
	for _, d := range disks {
		if h := health[diskKey(d)]; h.Level == "warn" || h.Level == "fail" {
			add("smart/"+diskKey(d), "Health of disk "+d.Name, strings.TrimSpace(d.Model+" "+d.Serial)+" reports: "+joinIssues(h), h.Level == "fail")
		}
	}
	if sc.Checked && sc.Uncorrectable > 0 {
		add("scrub", "Damaged data that can't be repaired", fmt.Sprintf("Found %d place(s). Restore the files from a backup", sc.Uncorrectable), true)
	} else if sc.Checked && sc.Corrected > 0 {
		add("scrub", "Damaged data was repaired", fmt.Sprintf("Repaired %d place(s) from the copy on another disk. A disk may be wearing out", sc.Corrected), false)
	}
	if v.State == "on" && v.Expires != nil && v.Expires.Sub(now) < 14*24*time.Hour {
		add("vpn", "VPN expires soon", fmt.Sprintf("%d day(s) left. Turn off expiry or sign in again before you leave home", max(0, int(v.Expires.Sub(now).Hours()/24))), false)
	}
	return
}
