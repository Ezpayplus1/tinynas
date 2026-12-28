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
		t.Errorf("got %v", got)
	}
	var many []string
	for i := range 1000 {
		many = append(many, "9"+string(rune('0'+i/100))+string(rune('0'+i/10%10))+string(rune('0'+i%10))+"/tcp")
	}
	if n := len(containerPorts(many, false)); n != 256 {
		t.Errorf("there must be a limit, got %d", n)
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
			t.Errorf("web page with auth %s must not work together with docker", auth)
		}
	}
	m := ok
	m.ID, m.Name, m.Web = "docker2", "another one", &PluginWeb{Port: 8201, Auth: "admin"}
	if err := m.clash([]installed{{Manifest: ok}}); err == nil || !strings.Contains(err.Error(), "Docker") {
		t.Errorf("two can't be installed: %v", err)
	}
	if ok.clash([]installed{{Manifest: ok}}) != nil {
		t.Error("updating the same one must work")
	}
	if ok.permissions()[0] != "docker" {
		t.Error("this right must be shown before the others")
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
	if _, problem = p.plan(Config{}); !strings.Contains(problem, "machine's owner") {
		t.Errorf("must not work when the machine owner turned it off: %q", problem)
	}
}

func TestDockerMemory(t *testing.T) {
	for total, want := range map[uint64]uint64{512: 256, 1024: 512, 2048: 1536, 8192: 6144} {
		if got := dockerMemory(total << 20); got != want<<20 {
			t.Errorf("%d MB: got %d", total, got>>20)
		}
	}
}

func TestHostForward(t *testing.T) {
	drop := func(rules [][]expr.Any, p packet) bool { return !verdict(t, rules, p) }
	rules := hostForward(true, false)
	if !drop(rules, packet{vpnIface, "100.64.0.9", 6, 8096, true}) || !drop(rules, packet{vpnIface, "100.64.0.9", 17, 53, false}) {
		t.Error("people on the VPN must not reach the machine's own containers")
	}
	if drop(rules, packet{vpnIface, "100.64.0.9", 6, 40000, false}) || drop(rules, packet{"eth0", "8.8.8.8", 6, 8096, true}) {
		t.Error("must not touch replies and other networks of the machine")
	}
	if len(hostForward(false, false))+len(hostForward(true, true)) != 0 {
		t.Error("with the machine's own VPN, or when the plugin is open to VPN, nothing must be blocked")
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
		t.Errorf("with no Docker yet it must just close, got %q", got)
	}
	l, err := net.Listen("unix", out) // the machine's owner just installed Docker
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(c) // must notice that the other side finished sending
		c.Write(append([]byte("ได้รับ "), b...))
		c.Close()
	}()
	if got := talk(); got != "ได้รับ สวัสดี" {
		t.Errorf("got %q", got)
	}
	cancel()
	for range 100 {
		if _, err := net.Dial("unix", in); err != nil {
			return
		}
	}
	t.Error("must stop accepting after the plugin stops")
}
