package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"
	"time"

	"tinynas-plugins/host"
)

// restic ทำงานหนักทั้งหมด: เข้ารหัส ตัดส่วนซ้ำ และคุยกับปลายทาง ส่วนนี้แค่เรียกและแปลผล

const hostTag = "tinynas"

type restic struct {
	bin    string
	dest   *url.URL
	env    []string
	shares []string // ที่อยู่ในกล่องของปลั๊กอิน
	keep   [3]int
}

func newRestic(c host.Config) (r restic, err error) {
	u, err := url.Parse(strings.TrimSpace(c.Settings["url"]))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return r, errors.New("ที่อยู่ปลายทางต้องขึ้นต้นด้วย https:// หรือ http:// และไม่มีรหัสอยู่ในนั้น")
	}
	r.bin, r.dest = "/app/bin/restic", u
	r.env = append(os.Environ(), "RESTIC_PASSWORD="+c.Settings["password"], "RESTIC_CACHE_DIR=/data/cache", "RESTIC_PROGRESS_FPS=0.5")
	user, secret := c.Settings["user"], c.Settings["secret"]
	switch c.Settings["kind"] {
	case "s3":
		if strings.Trim(u.Path, "/") == "" {
			return r, errors.New("ที่อยู่แบบ S3 ต้องมีชื่อ bucket ต่อท้าย")
		}
		if user == "" || secret == "" {
			return r, errors.New("ใส่ Key ID และ Secret key ของปลายทาง")
		}
		r.env = append(r.env, "RESTIC_REPOSITORY=s3:"+u.String(), "AWS_ACCESS_KEY_ID="+user, "AWS_SECRET_ACCESS_KEY="+secret)
	case "rest":
		if !strings.HasSuffix(u.Path, "/") {
			u.Path += "/"
		}
		r.env = append(r.env, "RESTIC_REPOSITORY=rest:"+u.String(), "RESTIC_REST_USERNAME="+user, "RESTIC_REST_PASSWORD="+secret)
	default:
		return r, errors.New("เลือกชนิดปลายทาง")
	}
	for _, s := range c.Shares {
		r.shares = append(r.shares, s.Path)
	}
	r.keep = [3]int{c.Int("daily"), c.Int("weekly"), c.Int("monthly")}
	return r, nil
}

type exitError struct {
	code int
	text string
}

func (e exitError) Error() string {
	switch e.code {
	case 11:
		return "ปลายทางถูกงานอื่นล็อกอยู่"
	case 12:
		return "รหัสเข้ารหัสไม่ตรงกับที่ใช้ตอนสำรองครั้งแรก"
	}
	if e.text == "" {
		return fmt.Sprintf("restic หยุดด้วยรหัส %d", e.code)
	}
	return e.text
}

func exitCode(err error) int {
	var e exitError
	if errors.As(err, &e) {
		return e.code
	}
	return -1
}

// run เรียก restic แล้วส่งผลทีละบรรทัดให้ line ข้อความผิดพลาดรวมไว้ใน error
func (r restic) run(ctx context.Context, line func([]byte), args ...string) error {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Env = r.env
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) } // ให้ปลดล็อกปลายทางก่อนจบ
	cmd.WaitDelay = 8 * time.Second
	var bad bytes.Buffer
	cmd.Stderr = &tail{b: &bad}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	br := bufio.NewReaderSize(out, 64<<10)
	for {
		b, err := br.ReadBytes('\n')
		if len(b) > 0 && line != nil {
			line(b)
		}
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return errors.New("ถูกหยุดกลางทาง")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitError{ee.ExitCode(), lastMessage(bad.String())}
	}
	return err
}

type tail struct{ b *bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	if t.b.Len() > 16<<10 {
		t.b.Next(t.b.Len() - 8<<10)
	}
	return t.b.Write(p)
}

// lastMessage ดึงข้อความจาก JSON ของ restic ถ้ามี ไม่เช่นนั้นใช้บรรทัดสุดท้าย
func lastMessage(s string) (out string) {
	for _, l := range strings.Split(s, "\n") {
		var m struct {
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(l), &m) == nil && m.Message+m.Error.Message != "" {
			out = m.Message + m.Error.Message
		} else if l = strings.TrimSpace(l); l != "" && l[0] != '{' {
			out = l
		}
	}
	if r := []rune(out); len(r) > 300 {
		out = string(r[:300])
	}
	return strings.TrimPrefix(out, "Fatal: ")
}

type summary struct {
	Type     string  `json:"message_type"`
	Percent  float64 `json:"percent_done"`
	New      int     `json:"files_new"`
	Changed  int     `json:"files_changed"`
	Added    uint64  `json:"data_added_packed"`
	Files    int     `json:"total_files_processed"`
	Bytes    uint64  `json:"total_bytes_processed"`
	Snapshot string  `json:"snapshot_id"`
}

var reachPause = 3 * time.Second

// reach ตรวจว่าต่อปลายทางได้ก่อนเรียก restic เพราะ restic ลองซ้ำเงียบ ๆ นานถึง 15 นาที
// ผู้ใช้ที่พิมพ์ที่อยู่ผิดต้องรู้ตั้งแต่ครั้งแรก
func (r restic) reach(ctx context.Context) (err error) {
	if r.dest == nil {
		return nil // ที่เก็บในเครื่อง ใช้เฉพาะตอนทดสอบ
	}
	host, port := r.dest.Hostname(), r.dest.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[r.dest.Scheme]
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return errors.New("ถูกหยุดกลางทาง")
			case <-time.After(reachPause):
			}
		}
		var c net.Conn
		if r.dest.Scheme == "https" {
			c, err = (&tls.Dialer{NetDialer: &d}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		} else {
			c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		}
		if err == nil {
			c.Close()
			return nil
		}
	}
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &cert):
		return fmt.Errorf("ใบรับรองของปลายทางใช้ไม่ได้: %w", cert.Err)
	case errors.As(err, &dns) && dns.IsNotFound:
		return fmt.Errorf("ไม่พบที่อยู่ปลายทาง %s ตรวจตัวสะกด", host)
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("ปลายทาง %s ไม่รับการเชื่อมต่อ ตรวจที่อยู่และพอร์ต", net.JoinHostPort(host, port))
	}
	return fmt.Errorf("ติดต่อปลายทาง %s ไม่ได้ ตรวจอินเทอร์เน็ตและที่อยู่", host)
}

// ensure เตรียมที่เก็บปลายทาง สร้างให้เฉพาะเมื่อปลายทางตอบชัดว่ายังไม่มี
func (r restic) ensure(ctx context.Context) error {
	if err := r.reach(ctx); err != nil {
		return err
	}
	err := r.run(ctx, nil, "cat", "config", "--no-lock")
	if exitCode(err) == 10 {
		return r.run(ctx, nil, "init")
	}
	return err
}

// backup คืน partial เมื่อสำรองได้แต่มีบางไฟล์อ่านไม่ได้
func (r restic) backup(ctx context.Context, progress func(float64)) (sum summary, partial bool, err error) {
	if err := r.ensure(ctx); err != nil {
		return sum, false, err
	}
	r.run(ctx, nil, "unlock") // ลบเฉพาะล็อกที่ค้างจากไฟดับ
	args := append([]string{"backup", "--json", "--host", hostTag, "--exclude", ".tinynas-upload-*"}, r.shares...)
	err = r.run(ctx, func(b []byte) {
		var m summary
		if json.Unmarshal(b, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			progress(m.Percent)
		case "summary":
			sum = m
		}
	}, args...)
	if exitCode(err) == 3 && sum.Snapshot != "" {
		return sum, true, nil
	}
	return sum, false, err
}

// forget ลบชุดเก่าตามที่ตั้ง และเก็บ 3 ชุดล่าสุดไว้เสมอแม้ตั้งเป็นศูนย์ทั้งหมด
func (r restic) forget(ctx context.Context, prune bool) error {
	args := []string{"forget", "--host", hostTag, "--group-by", "host", "--keep-last", "3"}
	for i, f := range []string{"--keep-daily", "--keep-weekly", "--keep-monthly"} {
		if r.keep[i] > 0 {
			args = append(args, f, fmt.Sprint(r.keep[i]))
		}
	}
	if prune {
		args = append(args, "--prune")
	}
	return r.run(ctx, nil, args...)
}

func (r restic) check(ctx context.Context) error { return r.run(ctx, nil, "check") }

type snapshot struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Paths []string  `json:"paths"`
}

func (r restic) snapshots(ctx context.Context) (out []snapshot, err error) {
	if err := r.reach(ctx); err != nil {
		return nil, err
	}
	out = []snapshot{}
	var b bytes.Buffer
	if err := r.run(ctx, func(l []byte) { b.Write(l) }, "snapshots", "--json", "--no-lock", "--host", hostTag); err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b.Bytes(), &out)
}

type node struct {
	Struct string    `json:"struct_type"`
	Name   string    `json:"name"`
	Type   string    `json:"type"`
	Path   string    `json:"path"`
	Size   uint64    `json:"size"`
	Time   time.Time `json:"mtime"`
}

const listMax = 2000

func (r restic) ls(ctx context.Context, snap, dir string) (out []node, more bool, err error) {
	if err := r.reach(ctx); err != nil {
		return nil, false, err
	}
	out = []node{}
	err = r.run(ctx, func(b []byte) {
		var n node
		if json.Unmarshal(b, &n) != nil || n.Struct != "node" || path.Dir(n.Path) != dir {
			return
		}
		if len(out) == listMax {
			more = true
			return
		}
		out = append(out, n)
	}, "ls", "--json", "--no-lock", snap, dir)
	return
}

// restore วางไฟล์ใน dst ซึ่งต้องเป็นโฟลเดอร์ใหม่ จึงไม่มีทางทับของเดิม
func (r restic) restore(ctx context.Context, snap, p string, dir bool, dst string) error {
	if err := r.reach(ctx); err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0770); err != nil {
		return err
	}
	from, args := p, []string(nil)
	if !dir { // restic กู้เป็นโฟลเดอร์ ไฟล์เดียวจึงต้องกรองชื่อ
		from = path.Dir(p)
		args = []string{"--include", "/" + strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(path.Base(p))}
	}
	err := r.run(ctx, nil, append([]string{"restore", snap + ":" + from, "--target", dst, "--no-lock"}, args...)...)
	if err != nil {
		os.Remove(dst) // ลบเฉพาะเมื่อว่าง ถ้ากู้ได้บางส่วนให้เก็บไว้
	}
	return err
}
