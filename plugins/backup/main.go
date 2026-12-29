// The offsite backup plugin: schedules, shows results and restores files, using restic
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

//go:embed plugin.json
var manifest []byte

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
	Damaged   bool    `json:"damaged"` // the last check found damage. That doesn't go away by itself, so it isn't tried again every hour
	Partial   bool    `json:"partial"` // the last backup left out files it couldn't read
	History   []entry `json:"history"`
}

type server struct {
	r     restic
	bad   error // settings incomplete
	cfg   host.Config
	ctx   context.Context
	mu    sync.Mutex
	st    saved
	job   string // empty = no job
	done  float64
	path  string // stateFile can be changed in tests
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

// due tells whether it is time to back up: the first one at once, at once after start if the machine was off, and every hour after a failure
func due(now time.Time, at string, st saved) bool {
	if now.Year() < 2026 { // the clock isn't set yet
		return false
	}
	if st.LastTry == 0 {
		return true
	}
	last := time.Unix(st.LastTry, 0)
	if last.After(now.Add(time.Hour)) { // a time noted wrongly in the future
		return true
	}
	if st.Error != "" && !st.Damaged && now.Sub(last) >= retryAfter {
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

// begin takes the place for the only job at a time
func (s *server) begin(kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bad != nil {
		return s.bad
	}
	if s.job != "" {
		return errors.New("Another job is running. Wait for it to finish first")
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

// report needs s.mu held. One failure may only be the internet, so the phone is warned after three in a row or more than three days without a backup. Damage goes there at once
func (s *server) report() {
	ago := time.Since(time.Unix(s.st.LastOK, 0))
	last := "No successful backup yet"
	if s.st.LastOK > 0 {
		last = "Last backup " + since(ago)
	}
	switch {
	case s.bad != nil:
		host.Status("error", "%v", s.bad)
	case s.st.Error != "" && (s.st.Damaged || s.st.Fails >= 3 || s.st.LastOK > 0 && ago > staleAfter):
		host.Status("error", "Backup failed: %s (%s)", s.st.Error, last)
	case s.st.Error != "":
		host.Status("warn", "Backup failed and will be tried again: %s (%s)", s.st.Error, last)
	case s.job == "backup":
		host.Status("ok", "Backing up… (%s)", last)
	case s.st.Partial:
		host.Status("warn", "%s · Some files could not be read and were not backed up. See the plugin's log", last)
	default:
		host.Status("ok", "%s", last)
	}
}

func since(d time.Duration) string {
	switch {
	case d < 2*time.Hour:
		return "a short time ago"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hour(s) ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d day(s) ago", int(d.Hours()/24))
}

func (s *server) backup() {
	s.mu.Lock()
	s.report()
	s.mu.Unlock()
	sum, partial, err := s.r.backup(s.ctx, func(p float64) { s.mu.Lock(); s.done = p; s.mu.Unlock() })
	text := fmt.Sprintf("%d new, %d changed, %s sent, out of %d file(s), %s", sum.New, sum.Changed, size(sum.Added), sum.Files, size(sum.Bytes))
	now, damaged := time.Now(), false
	if err == nil {
		if partial {
			text += " · Some files could not be read and were not backed up. See the plugin's log"
		}
		s.mu.Lock()
		s.st.LastOK, s.st.Partial = now.Unix(), partial
		weekly := now.Sub(time.Unix(s.st.LastPrune, 0)) > pruneEvery
		s.mu.Unlock()
		if weekly {
			if err = s.r.check(s.ctx); err != nil { // not noted as done, so every try checks again and the warning stays until it is good
				damaged = strings.Contains(err.Error(), "repository contains errors") // otherwise it couldn't check, such as when the internet went down
				err = fmt.Errorf("The backup check found a problem: %w", err)
			} else {
				text += " · The backup was checked, no problems found"
				s.mu.Lock()
				s.st.LastPrune = now.Unix()
				s.mu.Unlock()
			}
		}
		if err == nil { // while there is damage, older backups may be the only good ones
			if ferr := s.r.forget(s.ctx, weekly); ferr != nil { // append-only destinations refuse this. The backup just made is still good
				text += " · Old backups could not be removed: " + ferr.Error()
			}
		}
	}
	if s.ctx.Err() != nil { // the NAS is shutting down. This doesn't count as a failure and runs again after start
		return
	}
	s.mu.Lock()
	s.st.LastTry, s.st.Damaged = now.Unix(), damaged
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

// ---- web page. TinyNAS has already checked that this is the admin ----

var snapRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func cleanPath(p string) (string, error) {
	if p == "" {
		p = "/shares"
	}
	if path.Clean(p) != p || p != "/shares" && !strings.HasPrefix(p, "/shares/") {
		return "", errors.New("Invalid file path")
	}
	return p, nil
}

func (s *server) canRestore() bool {
	fi, err := os.Stat(restoreDir)
	return err == nil && fi.IsDir()
}

func (s *server) handler() http.Handler {
	m := http.NewServeMux()
	reply := func(w http.ResponseWriter, r *http.Request, v any, err error) {
		host.Reply(w, r, v, err, "problem", "text")
	}
	ok := map[string]bool{"ok": true}
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'")
		w.Write(host.Page(r, page))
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
		reply(w, r, map[string]any{"problem": problem, "job": s.job, "done": s.done, "last_ok": s.st.LastOK, "error": s.st.Error, "history": append([]entry{}, s.st.History...),
			"shares": shares, "url": s.cfg.Settings["url"], "at": s.cfg.Settings["at"], "restore": s.cfg.Settings["restore"], "can_restore": s.canRestore()}, nil)
	})
	m.HandleFunc("POST /api/backup", func(w http.ResponseWriter, r *http.Request) {
		err := s.begin("backup")
		if err == nil {
			go s.backup()
		}
		reply(w, r, ok, err)
	})
	m.HandleFunc("GET /api/snapshots", func(w http.ResponseWriter, r *http.Request) {
		if s.bad != nil {
			reply(w, r, nil, s.bad)
			return
		}
		l, err := s.r.snapshots(r.Context())
		if exitCode(err) == 10 {
			l, err = []snapshot{}, nil
		}
		reply(w, r, l, err)
	})
	m.HandleFunc("GET /api/ls", func(w http.ResponseWriter, r *http.Request) {
		p, err := cleanPath(r.URL.Query().Get("path"))
		if snap := r.URL.Query().Get("snap"); err == nil && s.bad == nil && snapRe.MatchString(snap) {
			l, more, err := s.r.ls(r.Context(), snap, p)
			reply(w, r, map[string]any{"entries": l, "more": more}, err)
			return
		}
		reply(w, r, nil, errors.Join(err, s.bad, errors.New("Choose a backup")))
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
			err = errors.New("Invalid data")
		case perr != nil:
			err = perr
		case !s.canRestore():
			err = errors.New("First choose the share for restored files in the plugin's settings")
		default:
			err = s.begin("restore")
		}
		if err == nil {
			go func() {
				dir := "Restored " + time.Now().UTC().Format("2006-01-02 150405")
				err := s.r.restore(s.ctx, q.Snap, p, q.Dir, path.Join(restoreDir, dir))
				s.finish("restore", fmt.Sprintf("Restored %s into the folder “%s” in the share %s", strings.TrimPrefix(p, "/shares/"), dir, s.cfg.Settings["restore"]), err)
			}()
		}
		reply(w, r, ok, err)
	})
	return m
}

func main() {
	c := host.Load()
	host.Translations(manifest)
	ctx, cancel := context.WithCancel(context.Background())
	s := &server{cfg: c, ctx: ctx, path: stateFile}
	s.r, s.bad = newRestic(c)
	if b, err := os.ReadFile(stateFile); err == nil && json.Unmarshal(b, &s.st) != nil {
		log.Print("could not read the old history, starting a new one")
	}
	s.report()
	go func() { <-host.Stop(); cancel() }()
	loop := make(chan struct{})
	go func() { s.loop(); close(loop) }()
	if err := host.Serve(s.handler()); err != nil {
		log.Fatal(err)
	}
	cancel()
	<-loop // wait for restic to unlock the destination
}
