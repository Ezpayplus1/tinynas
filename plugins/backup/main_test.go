package main

import (
	"context"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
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
		{"2027-01-10 12:00", "", "", true},                   // ครั้งแรก
		{"1970-01-10 12:00", "", "", false},                  // นาฬิกายังไม่ตั้ง
		{"2027-01-10 18:59", "2027-01-09 19:01", "", false},  // ยังไม่ถึงเวลา
		{"2027-01-10 19:00", "2027-01-09 19:01", "", true},   // ถึงเวลา
		{"2027-01-10 19:30", "2027-01-10 19:05", "", false},  // ทำไปแล้ว
		{"2027-01-12 08:00", "2027-01-09 19:01", "", true},   // เครื่องปิดไปหลายวัน
		{"2027-01-10 19:30", "2027-01-10 19:05", "x", false}, // เพิ่งล้มเหลว
		{"2027-01-10 20:10", "2027-01-10 19:05", "x", true},  // ครบชั่วโมงลองใหม่
		{"2027-01-10 12:00", "2030-01-01 00:00", "", true},   // เวลาที่จดไว้ผิด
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

func TestDestination(t *testing.T) {
	c := func(kind, url string) host.Config {
		return host.Config{Settings: map[string]string{"kind": kind, "url": url, "user": "u", "secret": "s", "password": "p"}}
	}
	for _, x := range [][2]string{{"s3", "ftp://x/b"}, {"s3", "https://x/"}, {"rest", "https://u:p@x/"}, {"rest", "x"}, {"", "https://x/b"}} {
		if _, err := newRestic(c(x[0], x[1])); err == nil {
			t.Error("ยอมรับ", x)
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

// ใช้ restic จริงกับที่เก็บในโฟลเดอร์: สำรอง ลบชุดเก่า ตรวจ ดูรายการ และกู้
func TestReach(t *testing.T) {
	reachPause = 0
	r := func(u string) error { d, _ := url.Parse(u); return restic{dest: d}.reach(context.Background()) }
	plain, secure := httptest.NewServer(nil), httptest.NewTLSServer(nil)
	defer plain.Close()
	defer secure.Close()
	if err := r(plain.URL + "/x/"); err != nil {
		t.Error(err)
	}
	for u, want := range map[string]string{secure.URL: "ใบรับรอง", "http://127.0.0.1:1/": "ไม่รับการเชื่อมต่อ"} {
		if err := r(u); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(u, err)
		}
	}
}

func TestResticRoundTrip(t *testing.T) {
	bin := os.Getenv("RESTIC_BIN")
	if bin == "" {
		if bin, _ = exec.LookPath("restic"); bin == "" {
			t.Skip("ตั้ง RESTIC_BIN เพื่อทดสอบกับ restic จริง")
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
		t.Fatal("ยังไม่มีที่เก็บ:", err)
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
	l, err := r.snapshots(ctx)
	if err != nil || len(l) != 3 {
		t.Fatal("ต้องเหลือ 3 ชุดล่าสุด:", len(l), err)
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
		t.Error("กู้ไฟล์เดียว", string(b), got)
	}
	if err := r.restore(ctx, l[0].ID, src, true, dir+"/all"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dir + "/all/ปี 2026/a1x.jpg"); string(b) != "other" {
		t.Error("กู้ทั้งโฟลเดอร์", string(b))
	}
	if err := r.restore(ctx, l[0].ID, src, true, dir+"/all"); err == nil {
		t.Error("กู้ทับโฟลเดอร์เดิม")
	}
	r.env = env("two")
	if _, _, err := r.backup(ctx, func(float64) {}); exitCode(err) != 12 {
		t.Error("รหัสผิดต้องไม่สร้างที่เก็บใหม่:", err)
	}
}
