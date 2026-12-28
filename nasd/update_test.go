package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

type part struct{ name, body string }

func bundle(ps ...part) []byte {
	var b bytes.Buffer
	t := tar.NewWriter(&b)
	for _, p := range ps {
		t.WriteHeader(&tar.Header{Name: p.name, Size: int64(len(p.body)), Mode: 0644, Typeflag: tar.TypeReg})
		t.Write([]byte(p.body))
	}
	t.Close()
	return b.Bytes()
}

func info(name, arch, ver, kernel, ts string) part {
	return part{"info.json", fmt.Sprintf(`{"name":%q,"arch":%q,"version":%q,"files":{"kernel":"%x","tailscaled.gz":"%x"}}`,
		name, arch, ver, sha256.Sum256([]byte(kernel)), sha256.Sum256([]byte(ts)))}
}

func TestSpool(t *testing.T) {
	k, s := part{"kernel", "KERNEL"}, part{"tailscaled.gz", "TS"}
	good := info("tinynas", "amd64", "0.4.1", "KERNEL", "TS")
	dir := t.TempDir()
	got, err := spool(bytes.NewReader(bundle(good, k, s)), dir)
	if err != nil || got.Version != "0.4.1" {
		t.Fatal(got, err)
	}
	if _, err := verifySlot(dir); err != nil {
		t.Fatal(err)
	}
	whole := bundle(good, k, s)
	for what, b := range map[string][]byte{
		"end missing":             whole[:1800],
		"file content is wrong":   bundle(good, part{"kernel", "KERNEx"}, s),
		"file missing":            bundle(good, k),
		"wrong order":             bundle(k, good, s),
		"name escapes the folder": bundle(good, part{"../kernel", "KERNEL"}, s),
		"from another program":    bundle(info("other", "amd64", "1", "KERNEL", "TS"), k, s),
		"other type":              bundle(info("tinynas", "arm64", "1", "KERNEL", "TS"), k, s),
		"strange version number":  bundle(info("tinynas", "amd64", "<b>", "KERNEL", "TS"), k, s),
		"not a tar":               []byte(strings.Repeat("x", 4000)),
		"empty":                   nil,
	} {
		d := t.TempDir()
		if _, err := spool(bytes.NewReader(b), d); err == nil {
			t.Error(what)
		}
		if _, err := os.Stat(d + "/info.json"); err == nil {
			t.Error(what, "an incomplete slot must have no info.json")
		}
	}
}

func plain(write func() error) error { return write() }

func TestInstallSlotInterrupted(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	spool(bytes.NewReader(bundle(info("tinynas", "amd64", "2", "K", "T"), part{"kernel", "K"}, part{"tailscaled.gz", "T"})), src)
	if err := installSlot(src, dst, plain); err != nil {
		t.Fatal(err)
	}
	if s, err := verifySlot(dst); err != nil || s.Version != "2" {
		t.Fatal(s, err)
	}
	os.Remove(src + "/tailscaled.gz") // not finished
	if installSlot(src, dst, plain) == nil {
		t.Fatal("must fail")
	}
	if _, err := readSlot(dst); err == nil {
		t.Fatal("a slot that was not fully written must be unusable")
	}
	installSlot(src, dst, plain)
	os.WriteFile(dst+"/info.json", []byte(info("tinynas", "amd64", "2", "K", "T").body), 0600)
	os.WriteFile(dst+"/kernel", []byte("X"), 0600)
	if _, err := verifySlot(dst); err == nil {
		t.Fatal("must detect the damaged file")
	}
}

func TestGrubEnv(t *testing.T) {
	for _, tr := range []string{"", "b"} {
		b := grubEnv("a", tr)
		if len(b) != 1024 || !bytes.HasPrefix(b, []byte("# GRUB Environment Block\nslot=a\n")) || bytes.Contains(b, []byte("trial=b\n")) != (tr == "b") {
			t.Fatalf("%q", b[:60])
		}
	}
	var u Updater
	u.init("console=tty0 tinynas.slot=b tinynas.trial=300")
	if u.slot != "b" || u.other() != "a" || !u.testing() {
		t.Fatal(u.slot)
	}
	var v Updater
	if v.init("quiet"); v.slot != "a" || v.testing() {
		t.Fatal(v.slot)
	}
}

func TestStaticIPChecks(t *testing.T) {
	good := NetConfig{IP: "192.168.1.10/24", Gateway: "192.168.1.1", DNS: []string{"1.1.1.1"}}
	l, err := good.lease()
	if err != nil || l.IP.String() != "192.168.1.10" || l.Mask.String() != "255.255.255.0" || l.Router.String() != "192.168.1.1" || len(l.DNS) != 1 {
		t.Fatal(l, err)
	}
	for _, c := range []NetConfig{
		{IP: "192.168.1.10", Gateway: "192.168.1.1"}, {IP: "192.168.1.0/24", Gateway: "192.168.1.1"},
		{IP: "192.168.1.255/24", Gateway: "192.168.1.1"}, {IP: "192.168.1.10/24", Gateway: "192.168.2.1"},
		{IP: "192.168.1.10/24", Gateway: "192.168.1.10"}, {IP: "192.168.1.10/24"}, {IP: "8.8.8.8/24", Gateway: "8.8.8.1"},
		{IP: "100.64.0.5/24", Gateway: "100.64.0.1"}, {IP: "192.168.1.10/32", Gateway: "192.168.1.10"}, {IP: "fe80::1/64", Gateway: "fe80::2"},
		{IP: "192.168.1.10/24", Gateway: "192.168.1.1", DNS: []string{"x\nnameserver 6.6.6.6"}},
	} {
		if _, err := c.lease(); err == nil {
			t.Error(c)
		}
	}
	if g := gateways("Iface\tDestination\tGateway\neth0\t00000000\t0202000A\neth0\t0002000A\t00000000\n"); g["eth0"] != "10.0.2.2" {
		t.Error(g)
	}
}

func TestNetworkTrial(t *testing.T) {
	want := NetConfig{IP: "192.168.1.10/24", Gateway: "192.168.1.1"}
	newIP, oldIP, vpn := net.ParseIP("192.168.1.10"), net.ParseIP("192.168.1.77"), net.ParseIP("100.64.0.9")
	fresh := func(limit time.Duration) *Network {
		n := &Network{}
		n.set(NetConfig{})
		n.markApplied(1)
		if err := n.begin(want, "192.168.1.10", 20*time.Millisecond, limit); err != nil {
			t.Fatal(err)
		}
		return n
	}
	n := fresh(time.Minute)
	if n.take(newIP) != nil {
		t.Fatal("the new value is not in use yet, must not confirm")
	}
	time.Sleep(60 * time.Millisecond)
	if n.take(newIP) != nil {
		t.Fatal("the port is not set up yet, must not confirm")
	}
	n.markApplied(2)
	if n.take(oldIP) != nil {
		t.Fatal("came in through another address, must not confirm")
	}
	if n.begin(want, "x", 0, time.Minute) == nil {
		t.Fatal("two at once must not work")
	}
	if n.take(newIP) == nil || n.take(newIP) != nil {
		t.Fatal("can be confirmed only once")
	}
	n = fresh(time.Minute)
	time.Sleep(60 * time.Millisecond)
	n.markApplied(2)
	if n.take(vpn) == nil {
		t.Fatal("coming in over VPN also proves that the network works")
	}
	n = fresh(80 * time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	if c, _ := n.current(); c.IP != "" || n.notice == "" || n.take(newIP) != nil {
		t.Fatal("must go back to the old value after the time is up", c)
	}
}

func TestARP(t *testing.T) {
	mac := net.HardwareAddr{2, 0, 0, 0, 0, 1}
	ip := net.IPv4(192, 168, 1, 10)
	q := arpRequest(mac, net.IPv4zero, ip)
	if len(q) != 60 || arpAnswer(q, ip) {
		t.Fatal("our own question must not count as an answer")
	}
	q[21] = 2
	copy(q[28:], ip.To4())
	if !arpAnswer(q, ip) || arpAnswer(q, net.IPv4(192, 168, 1, 11)) || arpAnswer(q[:20], ip) {
		t.Fatal("answer")
	}
}
