package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- SMART ----

type DiskHealth struct {
	Level  string   `json:"level"` // ok, warn, fail, unknown
	Issues []string `json:"issues"`
	Temp   int      `json:"temp,omitempty"`
	Hours  int      `json:"hours,omitempty"`
}

type smartReport struct {
	Status *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	Temperature struct{ Current int }
	PowerOn     struct{ Hours int } `json:"power_on_time"`
	ATA         struct {
		Table []struct {
			ID  int
			Raw struct{ Value uint64 }
		}
	} `json:"ata_smart_attributes"`
	NVMe *struct {
		Critical  int    `json:"critical_warning"`
		Used      int    `json:"percentage_used"`
		MediaErrs uint64 `json:"media_errors"`
	} `json:"nvme_smart_health_information_log"`
}

func judge(r smartReport) DiskHealth {
	h := DiskHealth{Level: "ok", Issues: []string{}, Temp: r.Temperature.Current, Hours: r.PowerOn.Hours}
	if r.Status == nil {
		h.Level = "unknown"
		return h
	}
	warn := func(f string, a ...any) {
		h.Issues = append(h.Issues, fmt.Sprintf(f, a...))
		if h.Level == "ok" {
			h.Level = "warn"
		}
	}
	hot := 60
	if n := r.NVMe; n != nil {
		hot = 75
		if n.Critical != 0 {
			r.Status.Passed = false
		}
		if n.MediaErrs > 0 {
			warn("ข้อผิดพลาดของหน่วยความจำ %d ครั้ง", n.MediaErrs)
		}
		if n.Used >= 90 {
			warn("ใช้อายุการเขียนไปแล้ว %d%%", n.Used)
		}
	}
	for _, a := range r.ATA.Table {
		if v := a.Raw.Value & 0xffffffff; v > 0 { // บางยี่ห้อใส่ข้อมูลอื่นไว้ในไบต์บน
			switch a.ID {
			case 5:
				warn("เซกเตอร์เสียที่ย้ายแล้ว %d จุด", v)
			case 197:
				warn("เซกเตอร์ที่อ่านไม่ได้และรอย้าย %d จุด", v)
			case 198:
				warn("เซกเตอร์ที่แก้ไม่ได้ %d จุด", v)
			}
		}
	}
	if h.Temp >= hot {
		warn("ร้อน %d°C", h.Temp)
	}
	if !r.Status.Passed {
		h.Level = "fail"
		h.Issues = append([]string{"ดิสก์แจ้งว่ากำลังจะพัง ควรเปลี่ยนโดยเร็ว"}, h.Issues...)
	}
	return h
}

type Smart struct {
	mu sync.Mutex
	m  map[string]DiskHealth // key: ชื่อ+seq กันผลของลูกเก่าติดไปกับลูกใหม่
}

func diskKey(d Disk) string { return d.Name + "/" + d.Seq }

func (s *Smart) check(disks []Disk) {
	next := map[string]DiskHealth{}
	for _, d := range disks {
		if d.Use == "boot" {
			continue
		}
		// -n standby: ไม่ปลุกดิสก์ที่หลับ  smartctl คืนรหัสไม่ใช่ 0 แม้อ่านได้ จึงดูที่ JSON แทน
		out, _ := output(time.Minute, "/bin/smartctl", "-j", "-H", "-A", "-n", "standby", "/dev/"+d.Name)
		var r smartReport
		h := DiskHealth{Level: "unknown", Issues: []string{}}
		if json.Unmarshal([]byte(out), &r) == nil {
			h = judge(r)
		}
		if h.Level == "unknown" {
			if old, ok := s.get(d); ok {
				h = old
			}
		}
		next[diskKey(d)] = h
	}
	s.mu.Lock()
	s.m = next
	s.mu.Unlock()
}

func (s *Smart) get(d Disk) (DiskHealth, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.m[diskKey(d)]
	return h, ok
}

// ---- ตรวจข้อมูลทั้งพูล (scrub) ----

const (
	scrubEvery = 30 * 24 * time.Hour
	poolState  = dataDir + "/.tinynas"
)

type ScrubStatus struct {
	Running       bool      `json:"running"`
	Progress      string    `json:"progress,omitempty"`
	Last          time.Time `json:"last"`
	Checked       bool      `json:"checked"` // false = ยังไม่เคยตรวจ (Last คือวันที่เริ่มนับ)
	Corrected     uint64    `json:"corrected"`
	Uncorrectable uint64    `json:"uncorrectable"`
	Error         string    `json:"error,omitempty"`
}

type Scrub struct {
	mu     sync.Mutex
	loaded bool
	st     ScrubStatus
	done   chan struct{}
}

func (s *Scrub) status() ScrubStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// load อ่านผลครั้งก่อนจากพูล พูลที่ไม่เคยมีบันทึกเริ่มนับ 30 วันจากวันนี้
func (s *Scrub) load(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loaded {
		return
	}
	s.loaded = true
	b, err := os.ReadFile(poolState + "/scrub.json")
	if err == nil && json.Unmarshal(b, &s.st) == nil && !s.st.Last.IsZero() {
		s.st.Running, s.st.Progress = false, ""
		return
	}
	s.st = ScrubStatus{Last: now}
	s.saveLocked()
}

func (s *Scrub) saveLocked() {
	b, _ := json.Marshal(s.st)
	err := os.MkdirAll(poolState, 0700)
	if err == nil {
		err = writeSync(poolState+"/scrub.json.new", b)
	}
	if err == nil {
		err = os.Rename(poolState+"/scrub.json.new", poolState+"/scrub.json")
	}
	if err != nil {
		logf("saving scrub state: %v", err)
	}
}

// due: ถึงกำหนด หรือบันทึกอยู่ในอนาคต (นาฬิกาเคยเพี้ยน)
func (s ScrubStatus) due(now time.Time) bool {
	return !s.Running && !s.Last.IsZero() && (now.Sub(s.Last) >= scrubEvery || s.Last.Sub(now) > 24*time.Hour)
}

func (s *Scrub) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Running {
		return errors.New("กำลังตรวจอยู่แล้ว")
	}
	if err := run(time.Minute, "/bin/btrfs", "scrub", "start", dataDir); err != nil {
		return err
	}
	s.st.Running, s.st.Progress, s.st.Error = true, "", ""
	s.done = make(chan struct{})
	go s.watch(s.done)
	return nil
}

var (
	scrubStateRe = regexp.MustCompile(`(?m)^Status:\s+(\w+)`)
	corrRe       = regexp.MustCompile(`corrected_errors:\s+(\d+)`)
	uncorrRe     = regexp.MustCompile(`uncorrectable_errors:\s+(\d+)`)
)

func (s *Scrub) watch(done chan struct{}) {
	defer close(done)
	for {
		time.Sleep(2 * time.Second)
		out, err := output(30*time.Second, "/bin/btrfs", "scrub", "status", dataDir)
		m := scrubStateRe.FindStringSubmatch(out)
		if err == nil && m != nil && m[1] == "running" {
			s.mu.Lock()
			s.st.Progress = pctRe.FindString(out)
			s.mu.Unlock()
			continue
		}
		raw, err := output(30*time.Second, "/bin/btrfs", "scrub", "status", "-R", dataDir)
		s.mu.Lock()
		s.st.Running, s.st.Progress = false, ""
		if err != nil || m == nil || m[1] != "finished" {
			s.st.Error = "ตรวจไม่จบ จะเริ่มใหม่ภายหลัง"
		} else {
			s.st.Last, s.st.Checked, s.st.Error = time.Now(), true, ""
			s.st.Corrected, s.st.Uncorrectable = parseScrub(raw)
			s.saveLocked()
		}
		s.mu.Unlock()
		return
	}
}

func parseScrub(raw string) (corrected, uncorrectable uint64) {
	num := func(re *regexp.Regexp) (n uint64) {
		if m := re.FindStringSubmatch(raw); m != nil {
			n, _ = strconv.ParseUint(m[1], 10, 64)
		}
		return
	}
	return num(corrRe), num(uncorrRe)
}

func (s *Scrub) stop() {
	s.mu.Lock()
	running, done := s.st.Running, s.done
	s.mu.Unlock()
	if !running {
		return
	}
	if err := run(30*time.Second, "/bin/btrfs", "scrub", "cancel", dataDir); err != nil {
		logf("scrub cancel: %v", err)
	}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
	}
}

func joinIssues(h DiskHealth) string { return strings.Join(h.Issues, ", ") }
