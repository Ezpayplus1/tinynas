package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func disk(name, seq, use, fsid string, devid, num, gen uint64) Disk {
	d := Disk{Name: name, Seq: seq, Use: use}
	if fsid != "" {
		d.super = &superblock{FSID: fsid, DevID: devid, NumDevices: num, Generation: gen}
	}
	return d
}

func TestCheckTargets(t *testing.T) {
	ds := []Disk{disk("sda", "1", "boot", "", 0, 0, 0), disk("sdb", "2", "", "", 0, 0, 0), disk("sdc", "3", "", "", 0, 0, 0), disk("sdd", "4", "pool", "", 0, 0, 0)}
	pick := func(ns ...string) (out []Disk) {
		for _, n := range ns {
			a, b, _ := strings.Cut(n, ":")
			out = append(out, Disk{Name: a, Seq: b})
		}
		return
	}
	if n, err := checkTargets(ds, pick("sdb:2", "sdc:3"), " sdb  sdc "); err != nil || len(n) != 2 {
		t.Fatal(n, err)
	}
	for _, c := range []struct {
		want    []Disk
		confirm string
	}{
		{pick("sdb:2"), ""}, {pick("sdb:2"), "sdc"}, {pick("sda:1"), "sda"}, {pick("sdd:4"), "sdd"},
		{pick("sdb:9"), "sdb"}, {pick("sdz:1"), "sdz"}, {pick("sdb:2", "sdb:2"), "sdb sdb"}, {nil, ""}, {pick("sdb:2", "sdc:3"), "sdb"},
	} {
		if _, err := checkTargets(ds, c.want, c.confirm); err == nil {
			t.Errorf("must refuse %+v %q", c.want, c.confirm)
		}
	}
}

func TestMembersPrefersNewest(t *testing.T) {
	ds := []Disk{disk("sda", "", "", "x", 1, 2, 50), disk("sdb", "", "", "x", 2, 2, 10), disk("sdc", "", "", "x", 2, 2, 50), disk("sdd", "", "", "y", 1, 1, 99)}
	m, want := members(ds, "x")
	if len(m) != 2 || want != 2 || m[2].Name != "sdc" {
		t.Fatal(m, want)
	}
	if m, _ := members(ds, "none"); len(m) != 0 {
		t.Fatal(m)
	}
}

func TestDHCP(t *testing.T) {
	mac := net.HardwareAddr{2, 0, 0, 0, 0, 1}
	p := dhcpPacket(dhcpRequest, 7, mac, nil, net.IPv4(10, 0, 0, 5), net.IPv4(10, 0, 0, 1))
	if len(p) < 300 || p[10] != 0x80 || binary.BigEndian.Uint32(p[4:]) != 7 {
		t.Fatal(p)
	}
	r := make([]byte, 240)
	r[0] = 2
	binary.BigEndian.PutUint32(r[4:], 7)
	copy(r[16:], []byte{10, 0, 0, 5})
	copy(r[28:], mac)
	copy(r[236:], dhcpCookie)
	full := append(append([]byte{}, r...), 53, 1, dhcpAck, 1, 4, 255, 255, 255, 0, 3, 4, 10, 0, 0, 1, 51, 4, 0, 0, 14, 16, 255)
	typ, l, err := parseDHCP(full, 7, mac)
	if err != nil || typ != dhcpAck || l.IP.String() != "10.0.0.5" || l.Router.String() != "10.0.0.1" || l.Time != time.Hour {
		t.Fatal(typ, l, err)
	}
	if _, _, err := parseDHCP(full, 8, mac); err == nil {
		t.Fatal("a wrong xid must be refused")
	}
	for i := range full { // a message cut in the middle must not panic
		parseDHCP(full[:i], 7, mac)
	}
	if _, _, err := parseDHCP(append(r, 53, 200, 1), 7, mac); err == nil {
		t.Fatal("too long must be refused")
	}
}

func TestMkfsArgs(t *testing.T) {
	a, _ := mkfsArgs([]string{"sdb", "sdc"}, "")
	if !strings.Contains(strings.Join(a, " "), "-d raid1 -m raid1 /dev/sdb /dev/sdc") {
		t.Fatal(a)
	}
	for in, want := range map[string]string{"a": "-d single -m dup /dev/a", "a b c": "-d raid1 -m raid1 /dev/a", "a b/single": "-d single -m raid1 /dev/a", "a b/raid0": "-d raid0 -m raid1", "a b c/raid1c3": "-d raid1c3 -m raid1c3", "a b c d/raid10": "-d raid10 -m raid1",
		"a/raid1": "", "a b/raid1c3": "", "a b c/raid10": "", "a b c/raid5": "", "a b/-x": ""} {
		names, level, _ := strings.Cut(in, "/")
		a, err := mkfsArgs(strings.Fields(names), level)
		if (err != nil) != (want == "") || !strings.Contains(strings.Join(a, " "), want) {
			t.Errorf("%s: %v %v", in, a, err)
		}
	}
}

func TestWipe(t *testing.T) {
	p := t.TempDir() + "/disk"
	b := bytes.Repeat([]byte{0xaa}, 8<<20)
	if err := errors.Join(os.WriteFile(p, b, 0600), wipe(p)); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if len(got) != len(b) || !allZero(got[:2<<20]) || !allZero(got[6<<20:]) || !bytes.Equal(got[2<<20:6<<20], b[2<<20:6<<20]) {
		t.Error("must wipe only the first 2 MB and the last 2 MB")
	}
}
