package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExpired(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var s []time.Time
	for i := range 24 * 60 { // every hour for 60 days
		s = append(s, base.Add(-time.Duration(i)*time.Hour))
	}
	gone := expired(s)
	if left := len(s) - len(gone); left != keepHourly+keepDaily-2 { // the first two days count the same as the hourly ones
		t.Fatal(left)
	}
	if slices.Contains(gone, s[0]) || slices.Contains(gone, s[23]) {
		t.Fatal("the newest one must stay")
	}
	// the clock jumps to the future: old restore points must not be deleted
	few := []time.Time{base.AddDate(9, 0, 0), base, base.Add(-time.Hour), base.AddDate(0, 0, -1)}
	if g := expired(few); len(g) != 0 {
		t.Fatal(g)
	}
}

// files deleted by mistake at 10:10, then many restore points made by hand. The automatic one from 10:00 that still has the files must stay
func TestPanicSnapshotsKeepTheGoodOne(t *testing.T) {
	good := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, presses := range []int{3, 10, 200} {
		s := []time.Time{good, good.Add(-time.Hour)}
		for i := range presses {
			s = append([]time.Time{good.Add(10*time.Minute + time.Duration(i)*time.Second)}, s...)
		}
		if g := expired(s); slices.Contains(g, good) || slices.Contains(g, good.Add(-time.Hour)) {
			t.Errorf("after pressing %d times the good one is gone", presses)
		}
	}
}

func snapFixture(t *testing.T) (snap, live *os.Root, s, l string) {
	d := t.TempDir()
	s, l = filepath.Join(d, "s"), filepath.Join(d, "l")
	os.MkdirAll(s+"/sub", 0755)
	os.MkdirAll(l+"/sub", 0755)
	os.WriteFile(d+"/secret", []byte("x"), 0600)
	for _, n := range []string{"same", "changed", "gone"} {
		os.WriteFile(s+"/sub/"+n, []byte("old "+n), 0600)
	}
	fi, _ := os.Stat(s + "/sub/same")
	os.WriteFile(l+"/sub/same", []byte("old same"), 0600)
	os.Chtimes(l+"/sub/same", fi.ModTime(), fi.ModTime())
	os.WriteFile(l+"/sub/changed", []byte("new contents"), 0600)
	os.Symlink("../../secret", s+"/sub/link")
	os.Symlink("../..", s+"/up")
	snap, _ = os.OpenRoot(s)
	live, _ = os.OpenRoot(l)
	return
}

func TestBrowse(t *testing.T) {
	snap, live, _, _ := snapFixture(t)
	e, _, err := browse(snap, live, "sub")
	got := map[string]string{}
	for _, x := range e {
		got[x.Name] = x.State
	}
	if err != nil || len(got) != 3 || got["same"] != "same" || got["changed"] != "changed" || got["gone"] != "deleted" {
		t.Fatal(got, err)
	}
	if _, _, err := browse(snap, live, "up"); err == nil {
		t.Fatal("a symlink out of the share must fail")
	}
	for _, p := range []string{"..", "../x", "/etc", "a/../..", "a//b", "./a", "a/"} {
		if _, err := cleanRel(p); err == nil {
			t.Error(p)
		}
	}
}

func TestRestoreNeverOverwrites(t *testing.T) {
	_, live, _, l := snapFixture(t)
	const label = "2026-12-24 22.00"
	if got, _ := restoreTarget(live, "docs", "sub/gone", label, false); got != "sub/gone" {
		t.Error(got)
	}
	got, _ := restoreTarget(live, "docs", "sub/changed", label, false)
	if got != "sub/changed (restored 2026-12-24 22.00)" {
		t.Error(got)
	}
	os.WriteFile(l+"/"+got, nil, 0600)
	if again, _ := restoreTarget(live, "docs", "sub/changed", label, false); again == got || again == "" {
		t.Error(again)
	}
	if got, _ := restoreTarget(live, "docs", ".", label, true); got != "docs (restored 2026-12-24 22.00)" {
		t.Error(got)
	}
	if n := restoreName(strings.Repeat("ก", 84)+".jpg", label, false, 0); len(n) > 255 || !strings.HasSuffix(n, ".jpg") || strings.ContainsRune(n, '\uFFFD') {
		t.Error(len(n), n)
	}
	if labelRe.MatchString("../x") || !labelRe.MatchString(label) {
		t.Error("label")
	}
}

func judgeJSON(t *testing.T, s string) DiskHealth {
	var r smartReport
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		t.Fatal(err)
	}
	return judge(r)
}

func TestJudge(t *testing.T) {
	for want, s := range map[string]string{
		"ok":      `{"smart_status":{"passed":true},"temperature":{"current":35},"power_on_time":{"hours":9},"ata_smart_attributes":{"table":[{"id":5,"raw":{"value":0}},{"id":9,"raw":{"value":900}}]}}`,
		"warn":    `{"smart_status":{"passed":true},"ata_smart_attributes":{"table":[{"id":197,"raw":{"value":8}}]}}`,
		"fail":    `{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"critical_warning":4,"percentage_used":2}}`,
		"unknown": `{"smartctl":{"exit_status":2}}`,
	} {
		if h := judgeJSON(t, s); h.Level != want {
			t.Errorf("%s: %+v", want, h)
		}
	}
}

// after the pool is unmounted, a care round still running must not write into the empty folder under it
func TestNothingWritesAfterPoolCloses(t *testing.T) {
	if _, err := os.Lstat(poolState); err == nil {
		t.Skip("" + poolState + " already there")
	}
	t.Cleanup(func() { os.RemoveAll(poolState) })
	a := &App{}
	a.closePool()
	go a.scrub.load(time.Now())
	go a.snaps.create(time.Now(), true)
	time.Sleep(200 * time.Millisecond)
	for _, d := range []string{poolState, snapDir} {
		if _, err := os.Lstat(d); err == nil {
			t.Errorf("%s was written after the pool was unmounted", d)
		}
	}
}

func TestParseScrub(t *testing.T) {
	c, u := parseScrub("\tcsum_errors: 9\n\tcorrected_errors: 7\n\tuncorrectable_errors: 2\n\tunverified_errors: 0\n")
	if c != 7 || u != 2 {
		t.Fatal(c, u)
	}
	now := time.Now()
	if (ScrubStatus{Last: now.Add(-29 * 24 * time.Hour)}).due(now) || !(ScrubStatus{Last: now.Add(-31 * 24 * time.Hour)}).due(now) || !(ScrubStatus{Last: now.AddDate(5, 0, 0)}).due(now) {
		t.Fatal("scheduled")
	}
}

func TestNotifierDoesNotSpam(t *testing.T) {
	var n Notifier
	now := time.Now()
	count := func(d time.Duration, text string) int {
		n.queue = nil
		n.update(now.Add(d), []Alert{{Key: "a", Text: text}})
		return len(n.queue)
	}
	for _, c := range []struct {
		at   time.Duration
		text string
		want int
	}{{0, "1", 1}, {time.Minute, "1", 0}, {2 * time.Minute, "2", 0}, {6 * time.Hour, "3", 1}, {7 * time.Hour, "3", 0}, {8 * 24 * time.Hour, "3", 1}} {
		if got := count(c.at, c.text); got != c.want {
			t.Errorf("%v %s: %d", c.at, c.text, got)
		}
	}
}

func TestFindAlerts(t *testing.T) {
	now := time.Now()
	d := []Disk{{Name: "sda", Seq: "1"}}
	if a := findAlerts(now, true, PoolStatus{State: "ok", Total: 100, Free: 50}, d, map[string]DiskHealth{"sda/1": {Level: "ok"}}, ScrubStatus{Checked: true}, VPNStatus{State: "off"}); len(a) != 0 {
		t.Fatal(a)
	}
	exp := now.Add(48 * time.Hour)
	a := findAlerts(now, true, PoolStatus{State: "degraded", Total: 100, Free: 5, Errors: 2}, d, map[string]DiskHealth{"sda/1": {Level: "fail"}}, ScrubStatus{Checked: true, Uncorrectable: 1}, VPNStatus{State: "on", Expires: &exp})
	if len(a) != 6 {
		t.Fatal(a)
	}
}
