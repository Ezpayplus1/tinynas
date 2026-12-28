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
			warn("%d memory error(s)", n.MediaErrs)
		}
		if n.Used >= 90 {
			warn("%d%% of its write life used", n.Used)
		}
	}
	for _, a := range r.ATA.Table {
		if v := a.Raw.Value & 0xffffffff; v > 0 { // some brands put other data in the upper bytes
			switch a.ID {
			case 5:
				warn("%d bad sector(s) moved", v)
			case 197:
				warn("%d unreadable sector(s) waiting to be moved", v)
			case 198:
				warn("%d sector(s) can't be corrected", v)
			}
		}
	}
	if h.Temp >= hot {
		warn("Hot, %d°C", h.Temp)
	}
	if !r.Status.Passed {
		h.Level = "fail"
		h.Issues = append([]string{"The disk reports that it is about to fail. Replace it soon"}, h.Issues...)
	}
	return h
}

type Smart struct {
	mu sync.Mutex
	m  map[string]DiskHealth // key: name+seq, so results of an old disk don't stick to a new one
}

func diskKey(d Disk) string { return d.Name + "/" + d.Seq }

func (s *Smart) check(disks []Disk) {
	next := map[string]DiskHealth{}
	for _, d := range disks {
		if d.Use == "boot" {
			continue
		}
		// -n standby: don't wake sleeping disks. smartctl may return non-zero even when it worked, so look at the JSON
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

// ---- checking the whole pool (scrub) ----

const (
	scrubEvery = 30 * 24 * time.Hour
	poolState  = dataDir + "/.tinynas"
)

type ScrubStatus struct {
	Running       bool      `json:"running"`
	Progress      string    `json:"progress,omitempty"`
	Last          time.Time `json:"last"`
	Checked       bool      `json:"checked"` // false = never checked (Last is when counting started)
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

// load reads the last result from the pool. A pool without one starts counting 30 days from today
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

// due: time has come, or the record is in the future (the clock was wrong once)
func (s ScrubStatus) due(now time.Time) bool {
	return !s.Running && !s.Last.IsZero() && (now.Sub(s.Last) >= scrubEvery || s.Last.Sub(now) > 24*time.Hour)
}

func (s *Scrub) start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Running {
		return errors.New("A check is already running")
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
			s.st.Error = "The check didn't finish. It will start again later"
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
