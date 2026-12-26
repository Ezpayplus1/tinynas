package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/nftables/expr"
)

func TestContainerPorts(t *testing.T) {
	got := containerPorts([]string{"8096/tcp", "53/udp", "80/tcp", "443/tcp", "445/tcp", "68/udp", "41641/udp", "80/udp", "0/tcp", "70000/tcp", "x", "9/icmp", "8096/tcp", "-1/tcp"}, true)
	want := []fwPort{{17, 53, true}, {17, 80, true}, {6, 8096, true}}
	if !slices.Equal(got, want) {
		t.Errorf("ได้ %v", got)
	}
	var many []string
	for i := range 1000 {
		many = append(many, "9"+string(rune('0'+i/100))+string(rune('0'+i/10%10))+string(rune('0'+i%10))+"/tcp")
	}
	if n := len(containerPorts(many, false)); n != 256 {
		t.Errorf("ต้องมีเพดาน ได้ %d", n)
	}
}

func TestDockerManifest(t *testing.T) {
	ok := Manifest{API: 1, ID: "docker", Name: "Docker", Version: "1.0.0", Arch: "amd64", Exec: []string{"bin/docker"}, MemoryMB: 256, Network: true, Shares: "rw", Docker: true, Web: &PluginWeb{Port: 8200, Auth: "admin"}}
	if err := ok.check(); err != nil {
		t.Fatal(err)
	}
	for _, auth := range []string{"none", "user"} {
		m := ok
		m.Web = &PluginWeb{Port: 8200, Auth: auth}
		if m.check() == nil {
			t.Errorf("หน้าเว็บแบบ %s ต้องใช้คู่กับสิทธิ์ docker ไม่ได้", auth)
		}
	}
	m := ok
	m.ID, m.Name, m.Web = "docker2", "อีกตัว", &PluginWeb{Port: 8201, Auth: "admin"}
	if err := m.clash([]installed{{Manifest: ok}}); err == nil || !strings.Contains(err.Error(), "Docker") {
		t.Errorf("ติดตั้งสองตัวไม่ได้: %v", err)
	}
	if ok.clash([]installed{{Manifest: ok}}) != nil {
		t.Error("อัปเดตตัวเดิมต้องได้")
	}
	if ok.permissions()[0] != "docker" {
		t.Error("ต้องบอกสิทธิ์นี้ก่อนอย่างอื่น")
	}
}

func TestDockerPlan(t *testing.T) {
	p := installed{Manifest: Manifest{ID: "docker", Exec: []string{"bin/docker"}, Shares: "rw", Docker: true}, dir: pluginDir + "/docker"}
	conf := func(s sandboxSpec) (c struct{ Docker dockerInfo }) { json.Unmarshal(s.Config, &c); return }
	s, problem := p.plan(Config{})
	if problem != "" || s.Docker != dockerOwn || !conf(s).Docker.Own || conf(s).Docker.Data != "/data" || len(s.Binds) != 0 {
		t.Errorf("TinyNAS OS: %q %+v", problem, s)
	}
	defer func() { hosted = nil }()
	hosted = &Host{WebUpdate: true}
	s, problem = p.plan(Config{})
	at := "/srv/tinynas/.plugins/docker/data"
	if problem != "" || s.Docker != dockerHost || conf(s).Docker != (dockerInfo{false, at, "/srv/tinynas", nasID}) || !slices.Contains(s.Binds, sandboxBind{pluginDir + "/docker/data", at, true}) {
		t.Errorf("Linux: %q %+v", problem, s)
	}
	hosted = &Host{}
	if _, problem = p.plan(Config{}); !strings.Contains(problem, "เจ้าของเครื่อง") {
		t.Errorf("เจ้าของเครื่องปิดไว้แล้วต้องใช้ไม่ได้: %q", problem)
	}
}

func TestDockerMemory(t *testing.T) {
	for total, want := range map[uint64]uint64{512: 256, 1024: 512, 2048: 1536, 8192: 6144} {
		if got := dockerMemory(total << 20); got != want<<20 {
			t.Errorf("%d MB: ได้ %d", total, got>>20)
		}
	}
}

func TestHostForward(t *testing.T) {
	drop := func(rules [][]expr.Any, p packet) bool { return !verdict(t, rules, p) }
	rules := hostForward(true, false)
	if !drop(rules, packet{vpnIface, "100.64.0.9", 6, 8096, true}) || !drop(rules, packet{vpnIface, "100.64.0.9", 17, 53, false}) {
		t.Error("คนใน VPN ต้องไปไม่ถึงคอนเทนเนอร์ของเครื่อง")
	}
	if drop(rules, packet{vpnIface, "100.64.0.9", 6, 40000, false}) || drop(rules, packet{"eth0", "8.8.8.8", 6, 8096, true}) {
		t.Error("ต้องไม่ยุ่งกับคำตอบและเครือข่ายอื่นของเครื่อง")
	}
	if len(hostForward(false, false))+len(hostForward(true, true)) != 0 {
		t.Error("ใช้ VPN ของเครื่อง หรือเปิดปลั๊กอินให้ VPN แล้ว ต้องไม่กั้น")
	}
}

func TestRelayDocker(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.sock"), filepath.Join(dir, "out.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := relayDocker(ctx, in, out, os.Getuid()); err != nil {
		t.Fatal(err)
	}
	talk := func() string {
		c, err := net.Dial("unix", in)
		if err != nil {
			return err.Error()
		}
		defer c.Close()
		c.Write([]byte("สวัสดี"))
		c.(*net.UnixConn).CloseWrite()
		b, _ := io.ReadAll(c)
		return string(b)
	}
	if got := talk(); got != "" {
		t.Errorf("ยังไม่มี Docker ต้องปิดเฉย ๆ ได้ %q", got)
	}
	l, err := net.Listen("unix", out) // เจ้าของเครื่องเพิ่งติดตั้ง Docker
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(c) // ต้องได้รับสัญญาณว่าอีกฝั่งส่งจบแล้ว
		c.Write(append([]byte("ได้รับ "), b...))
		c.Close()
	}()
	if got := talk(); got != "ได้รับ สวัสดี" {
		t.Errorf("ได้ %q", got)
	}
	cancel()
	for range 100 {
		if _, err := net.Dial("unix", in); err != nil {
			return
		}
	}
	t.Error("หยุดปลั๊กอินแล้วต้องไม่รับต่อ")
}
