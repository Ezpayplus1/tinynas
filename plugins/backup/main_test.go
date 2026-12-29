package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tinynas-plugins/host"
)

func TestDue(t *testing.T) {
	at := func(s string) time.Time {
		x, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, c := range []struct {
		now, last, err string
		want           bool
	}{
		{"2027-01-10 12:00", "", "", true},                   // first time
		{"1970-01-10 12:00", "", "", false},                  // clock not set
		{"2027-01-10 18:59", "2027-01-09 19:01", "", false},  // not time yet
		{"2027-01-10 19:00", "2027-01-09 19:01", "", true},   // it is time
		{"2027-01-10 19:30", "2027-01-10 19:05", "", false},  // already done
		{"2027-01-12 08:00", "2027-01-09 19:01", "", true},   // the machine was off for days
		{"2027-01-10 19:30", "2027-01-10 19:05", "x", false}, // just failed
		{"2027-01-10 20:10", "2027-01-10 19:05", "x", true},  // an hour later, try again
		{"2027-01-10 12:00", "2030-01-01 00:00", "", true},   // the noted time is wrong
	} {
		st := saved{Error: c.err}
		if c.last != "" {
			st.LastTry = at(c.last).Unix()
		}
		if got := due(at(c.now), "19:00", st); got != c.want {
			t.Error(c, got)
		}
	}
}

func TestDamageAndPartialStayVisible(t *testing.T) {
	d := t.TempDir()
	t.Setenv("TINYNAS_STATUS", d+"/status")
	os.WriteFile(d+"/restic", []byte("#!/bin/sh\necho \"$1\" >> "+d+"/calls\ncase $1 in\nbackup) echo '{\"message_type\":\"summary\",\"snapshot_id\":\"x\"}'; [ -f "+d+"/unreadable ] && exit 3;;\ncheck) [ -f "+d+"/damaged ] && echo 'Fatal: repository contains errors' >&2 && exit 1; [ -f "+d+"/offline ] && exit 1;;\nforget) exit 1;;\nesac\nexit 0\n"), 0755)
	s := &server{ctx: context.Background(), path: d + "/state", r: restic{bin: d + "/restic"}}
	run := func(flags ...string) (level, calls string) {
		os.Remove(d + "/calls")
		for _, f := range []string{"damaged", "offline", "unreadable"} {
			if os.Remove(d + "/" + f); slices.Contains(flags, f) {
				os.WriteFile(d+"/"+f, nil, 0644)
			}
		}
		if err := s.begin("backup"); err != nil {
			t.Fatal(err)
		}
		s.backup()
		b, _ := os.ReadFile(d + "/status")
		c, _ := os.ReadFile(d + "/calls")
		var st struct{ Level string }
		json.Unmarshal(b, &st)
		return st.Level, string(c)
	}
	for i, want := range []string{"warn", "warn", "error"} { // couldn't check: the third in a row goes to the phone
		if level, calls := run("offline"); level != want || !strings.Contains(calls, "check") || strings.Contains(calls, "forget") {
			t.Errorf("offline, try %d: %s, ran %q", i+1, level, calls)
		}
	}
	later := time.Now().UTC().Add(2 * time.Hour)
	at := later.Add(time.Hour).Format("15:04")
	if !due(later, at, s.st) {
		t.Error("offline must be tried again after an hour")
	}
	s.st = saved{}
	if level, calls := run("damaged"); level != "error" || strings.Contains(calls, "forget") || due(later, at, s.st) || !due(later.Add(2*time.Hour), at, s.st) {
		t.Errorf("damage goes to the phone at once and is checked again at the daily time: %s, ran %q", level, calls)
	}
	if level, calls := run(); level != "ok" || !strings.Contains(calls, "check") { // forget fails here like at an append-only destination
		t.Error("repaired:", level, calls)
	}
	if level, calls := run("unreadable"); level != "warn" || strings.Contains(calls, "check") {
		t.Error("some files not read:", level, calls)
	}
	if level, _ := run(); level != "ok" {
		t.Error("all files read again:", level)
	}
}

func TestDestination(t *testing.T) {
	c := func(kind, url string) host.Config {
		return host.Config{Settings: map[string]string{"kind": kind, "url": url, "user": "u", "secret": "s", "password": "p"}}
	}
	for _, x := range [][2]string{{"s3", "ftp://x/b"}, {"s3", "https://x/"}, {"rest", "https://u:p@x/"}, {"rest", "x"}, {"", "https://x/b"}} {
		if _, err := newRestic(c(x[0], x[1])); err == nil {
			t.Error("accepted", x)
		}
	}
	r, err := newRestic(c("rest", "http://100.1.2.3:8000/nas"))
	if err != nil || !strings.Contains(strings.Join(r.env, "\n"), "RESTIC_REPOSITORY=rest:http://100.1.2.3:8000/nas/\n") {
		t.Error(err)
	}
}

func TestCleanPath(t *testing.T) {
	for p, ok := range map[string]bool{"": true, "/shares/รูป/a": true, "/data": false, "/shares/../data": false, "/sharesx": false} {
		if _, err := cleanPath(p); (err == nil) != ok {
			t.Error(p, err)
		}
	}
}

// runs the real restic with storage in a folder: back up, delete old ones, check, list and restore
func TestReach(t *testing.T) {
	reachPause = 0
	r := func(u string) error { d, _ := url.Parse(u); return restic{dest: d}.reach(context.Background()) }
	plain, secure := httptest.NewServer(nil), httptest.NewTLSServer(nil)
	defer plain.Close()
	defer secure.Close()
	if err := r(plain.URL + "/x/"); err != nil {
		t.Error(err)
	}
	for u, want := range map[string]string{secure.URL: "certificate", "http://127.0.0.1:1/": "refused the connection"} {
		if err := r(u); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(u, err)
		}
	}
}

func TestResticRoundTrip(t *testing.T) {
	bin := os.Getenv("RESTIC_BIN")
	if bin == "" {
		if bin, _ = exec.LookPath("restic"); bin == "" {
			t.Skip("set RESTIC_BIN to test with the real restic")
		}
	}
	dir, ctx := t.TempDir(), context.Background()
	src := dir + "/shares/รูป"
	os.MkdirAll(src+"/ปี 2026", 0755)
	os.WriteFile(src+"/ปี 2026/a[1]*.jpg", []byte("hello"), 0644)
	os.WriteFile(src+"/ปี 2026/a1x.jpg", []byte("other"), 0644)
	os.WriteFile(src+"/.tinynas-upload-abc", []byte("partial"), 0644)
	env := func(pw string) []string {
		return append(os.Environ(), "RESTIC_REPOSITORY="+dir+"/repo", "RESTIC_PASSWORD="+pw, "RESTIC_CACHE_DIR="+dir+"/cache")
	}
	r := restic{bin: bin, env: env("one"), shares: []string{src}, keep: [3]int{1, 0, 0}}
	if _, err := r.snapshots(ctx); exitCode(err) != 10 {
		t.Fatal("no storage yet:", err)
	}
	sum, partial, err := r.backup(ctx, func(float64) {})
	if err != nil || partial || sum.New != 2 {
		t.Fatal(sum, partial, err)
	}
	for range 5 {
		if _, _, err := r.backup(ctx, func(float64) {}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.forget(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := r.check(ctx); err != nil {
		t.Fatal(err)
	}
	packs, _ := filepath.Glob(dir + "/repo/data/*/*")
	os.Rename(packs[0], dir+"/pack")
	if err := r.check(ctx); err == nil || !strings.Contains(err.Error(), "repository contains errors") { // backup() looks for these words
		t.Error("a missing file at the destination:", err)
	}
	os.Rename(dir+"/pack", packs[0])
	l, err := r.snapshots(ctx)
	if err != nil || len(l) != 3 {
		t.Fatal("the last 3 must remain:", len(l), err)
	}
	e, _, err := r.ls(ctx, l[0].ID, src+"/ปี 2026")
	if err != nil || len(e) != 2 || e[0].Size != 5 {
		t.Fatal(e, err)
	}
	if err := r.restore(ctx, l[0].ID, src+"/ปี 2026/a[1]*.jpg", false, dir+"/one"); err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.Glob(dir + "/one/*")
	if b, _ := os.ReadFile(dir + "/one/a[1]*.jpg"); string(b) != "hello" || len(got) != 1 {
		t.Error("restore one file", string(b), got)
	}
	if err := r.restore(ctx, l[0].ID, src, true, dir+"/all"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dir + "/all/ปี 2026/a1x.jpg"); string(b) != "other" {
		t.Error("restore a whole folder", string(b))
	}
	if err := r.restore(ctx, l[0].ID, src, true, dir+"/all"); err == nil {
		t.Error("restored over an existing folder")
	}
	r.env = env("two")
	if _, _, err := r.backup(ctx, func(float64) {}); exitCode(err) != 12 {
		t.Error("a wrong password must not create new storage:", err)
	}
}
