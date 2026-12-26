package main

import (
	"bytes"
	"net/netip"
	"os"
	"slices"
	"testing"

	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

func asHost(t *testing.T, h *Host) {
	hosted = h
	t.Cleanup(func() { hosted = nil })
}

func TestParseMounts(t *testing.T) {
	ms := parseMounts(`29 1 253:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw,discard
40 29 0:36 /@home /home rw,noatime shared:5 master:2 - btrfs /dev/sdb2 rw,space_cache=v2
41 29 8:1 / /mnt/my\040disk\134x ro - xfs /dev/sda1 rw
ขยะ
42 29 0:5 /`)
	want := []mountLine{
		{"253:1", "/", "/", "rw,relatime", "ext4", "/dev/vda1"},
		{"0:36", "/@home", "/home", "rw,noatime", "btrfs", "/dev/sdb2"},
		{"8:1", "/", `/mnt/my disk\x`, "ro", "xfs", "/dev/sda1"},
	}
	if !slices.Equal(ms, want) {
		t.Fatalf("ได้ %+v", ms)
	}
}

func TestKernelTellsPeer(t *testing.T) {
	for r, want := range map[string]bool{"5.15.0-100-generic": true, "6.8.0-155-generic": true, "6.17.9": true, "6.18.0": false, "6.18.44-tinynas": false, "7.0.0-48-generic": false} {
		if kernelTellsPeer(r) != want {
			t.Errorf("%s: ต้องได้ %v", r, want)
		}
	}
}

func TestSMBOverVPN(t *testing.T) {
	on, off := User{Name: "a", VPN: true}, User{Name: "b"}
	for _, c := range []struct {
		peers bool
		users []User
		want  bool
	}{{true, []User{off}, true}, {false, nil, false}, {false, []User{on}, true}, {false, []User{on, off}, false}} {
		if got := (&Host{peers: c.peers}).smbOverVPN(Config{Users: c.users}); got != c.want {
			t.Errorf("peers=%v users=%v: ได้ %v", c.peers, c.users, got)
		}
	}
}

func TestHostNames(t *testing.T) {
	if hostOK("localhost:8080", "") {
		t.Error("TinyNAS OS ไม่รับ localhost")
	}
	asHost(t, &Host{HTTP: 8080, HTTPS: 443})
	for h, want := range map[string]bool{"localhost:8080": true, hostname() + ".local": true, hostname() + ":8080": true, "192.168.1.5:8080": true, "evil.example": false, hostname() + ".evil.example": false, "localhost.evil.example": false} {
		if hostOK(h, "") != want {
			t.Errorf("%s: ต้องได้ %v", h, want)
		}
	}
}

func TestHostBlocked(t *testing.T) {
	if hostBlocked("/api/net") {
		t.Error("TinyNAS OS ต้องตั้ง IP ได้")
	}
	for _, h := range []*Host{{}, {Slot: "a"}, {WebUpdate: true}, {Slot: "a", WebUpdate: true}} {
		asHost(t, h)
		off := h.Slot == "" || !h.WebUpdate
		for p, want := range map[string]bool{"/api/net": true, "/api/update": off, "/api/update/switch": off, "/api/pool": false, "/api/power": false} {
			if hostBlocked(p) != want {
				t.Errorf("%+v %s: ต้องได้ %v", h, p, want)
			}
		}
	}
}

// ---- จำลองแพ็กเก็ตผ่านกฎจริงของไฟร์วอลล์ ----

type packet struct {
	in, src string
	proto   byte
	port    uint16
	syn     bool
}

// verdict รันกฎทีละข้อเหมือนเคอร์เนล ถ้าไม่มีข้อไหนตรงถือว่าผ่าน
func verdict(t *testing.T, rules [][]expr.Any, p packet) bool {
	t.Helper()
	src := netip.MustParseAddr(p.src).AsSlice()
rule:
	for _, r := range rules {
		regs := map[uint32][]byte{}
		for _, e := range r {
			switch e := e.(type) {
			case *expr.Meta:
				switch e.Key {
				case expr.MetaKeyIIFNAME:
					b := make([]byte, 16)
					copy(b, p.in)
					regs[e.Register] = b
				case expr.MetaKeyL4PROTO:
					regs[e.Register] = []byte{p.proto}
				default:
					t.Fatalf("ไม่รู้จัก meta %v", e.Key)
				}
			case *expr.Payload:
				switch {
				case e.Base == expr.PayloadBaseNetworkHeader && (e.Offset == 12 && e.Len == 4 || e.Offset == 8 && e.Len == 16) && int(e.Len) == len(src):
					regs[e.DestRegister] = src
				case e.Base == expr.PayloadBaseTransportHeader && e.Offset == 2 && e.Len == 2:
					regs[e.DestRegister] = []byte{byte(p.port >> 8), byte(p.port)}
				case e.Base == expr.PayloadBaseTransportHeader && e.Offset == 13 && e.Len == 1:
					f := byte(0x10)
					if p.syn {
						f = 2
					}
					regs[e.DestRegister] = []byte{f}
				default:
					t.Fatalf("ไม่รู้จัก payload %+v", e)
				}
			case *expr.Exthdr:
				regs[e.DestRegister] = []byte{0}
				if p.proto == e.Type { // ในตัวจำลองนี้ชิ้นส่วนใช้เลขโปรโตคอลของหัวต่อ
					regs[e.DestRegister][0] = 1
				}
			case *expr.Bitwise:
				b := slices.Clone(regs[e.SourceRegister])
				for i := range b {
					b[i] = b[i]&e.Mask[i] ^ e.Xor[i]
				}
				regs[e.DestRegister] = b
			case *expr.Cmp:
				v := regs[e.Register]
				if len(v) > len(e.Data) {
					v = v[:len(e.Data)]
				}
				if e.Op == expr.CmpOpLt {
					if bytes.Compare(v, e.Data) >= 0 {
						continue rule
					}
				} else if slices.Equal(v, e.Data) != (e.Op == expr.CmpOpEq) {
					continue rule
				}
			case *expr.Verdict:
				return e.Kind == expr.VerdictAccept
			default:
				t.Fatalf("ไม่รู้จัก %T", e)
			}
		}
	}
	return true
}

func TestHostRules(t *testing.T) {
	const lan, far, vpn = "192.168.1.20", "203.0.113.9", "100.64.0.7"
	plug := []fwPort{{6, 8081, true}, {17, 1900, false}}
	for _, c := range []struct {
		what        string
		smbVPN, own bool
		p           packet
		want        bool
	}{
		{"หน้าเว็บจากในบ้าน", false, true, packet{"eth0", lan, 6, 8080, true}, true},
		{"หน้าเว็บจากนอกบ้าน", false, true, packet{"eth0", far, 6, 8080, true}, false},
		{"SMB จากในบ้าน", false, true, packet{"eth0", lan, 6, 445, true}, true},
		{"SMB จากนอกบ้าน", true, true, packet{"eth0", far, 6, 445, true}, false},
		{"SSH จากนอกบ้านเป็นเรื่องของเครื่อง", false, true, packet{"eth0", far, 6, 22, true}, true},
		{"เว็บเดิมของเครื่องที่พอร์ต 80", false, true, packet{"eth0", far, 6, 80, true}, true},
		{"HTTPS จากในบ้านไม่เปิด", false, true, packet{"eth0", lan, 6, 443, true}, false},
		{"HTTPS ผ่าน VPN", false, true, packet{vpnIface, vpn, 6, 443, true}, true},
		{"หน้าเว็บผ่าน VPN", false, true, packet{vpnIface, vpn, 6, 8080, true}, true},
		{"SMB ผ่าน VPN เมื่อแยกคนไม่ได้", false, true, packet{vpnIface, vpn, 6, 445, true}, false},
		{"SMB ผ่าน VPN", true, true, packet{vpnIface, vpn, 6, 445, true}, true},
		{"SSH ผ่าน VPN ของเรา", true, true, packet{vpnIface, vpn, 6, 22, true}, false},
		{"UDP ผ่าน VPN ของเรา", true, true, packet{vpnIface, vpn, 17, 53, false}, false},
		{"ping ผ่าน VPN ของเรา", true, true, packet{vpnIface, vpn, 1, 0, false}, true},
		{"คำตอบของสายที่ออกไปผ่าน VPN ของเรา", true, true, packet{vpnIface, vpn, 6, 50000, false}, true},
		{"SSH ผ่าน VPN ของเครื่อง", false, false, packet{vpnIface, vpn, 6, 22, true}, true},
		{"SMB ผ่าน VPN ของเครื่องเมื่อแยกคนไม่ได้", false, false, packet{vpnIface, vpn, 6, 445, true}, false},
		{"ที่อยู่ VPN ปลอมจากสายแลน", true, true, packet{"eth0", vpn, 6, 445, true}, false},
		{"จากเครื่องนี้เอง", false, true, packet{"lo", "127.0.0.1", 6, 445, true}, true},
		{"ปลั๊กอินผ่าน VPN", false, true, packet{vpnIface, vpn, 6, 8081, true}, true},
		{"ปลั๊กอินที่ไม่เปิดให้ VPN ของเครื่อง", false, false, packet{vpnIface, vpn, 17, 1900, false}, false},
		{"ปลั๊กอินจากนอกบ้าน", false, true, packet{"eth0", far, 17, 1900, false}, false},
		{"คอนเทนเนอร์ผ่าน VPN ของเรา", false, true, packet{vpnIface, vpn, 6, 8096, true}, true},
		{"คอนเทนเนอร์ที่ไม่เปิดให้ VPN", false, true, packet{vpnIface, vpn, 6, 9000, true}, false},
		{"คอนเทนเนอร์จากนอกบ้านเป็นเรื่องของเครื่อง", false, true, packet{"eth0", far, 6, 8096, true}, true},
	} {
		v4 := hostRules(families(nil)[0], 8080, 443, c.smbVPN, c.own, fwSet{Plugins: plug, Containers: []fwPort{{6, 8096, true}, {6, 9000, false}}})
		if got := verdict(t, v4, c.p); got != c.want {
			t.Errorf("%s: ได้ %v", c.what, got)
		}
	}
}

func TestPortTaken(t *testing.T) {
	l, err := listenWeb(0)
	if err != nil {
		t.Fatal(err)
	}
	p := uint16(netip.MustParseAddrPort(l.Addr().String()).Port())
	if !portTaken(6, p) || portTaken(17, p) {
		t.Error("ต้องรู้ว่าพอร์ต TCP ถูกใช้ และ UDP เลขเดียวกันยังว่าง")
	}
	l.Close()
	if portTaken(6, p) {
		t.Error("ปิดแล้วพอร์ตต้องว่าง")
	}
}

func TestKeepFree(t *testing.T) {
	if keepFree(20e9) != 5e9 || keepFree(1000e9) != 50e9 {
		t.Error("ต้องเหลือที่ให้เครื่องอย่างน้อย 5 GB หรือ 5%")
	}
}

func TestDiskOf(t *testing.T) {
	ds, _ := os.ReadDir("/sys/block")
	for _, d := range ds {
		if diskOf(d.Name()) != d.Name() {
			t.Errorf("%s: ได้ %q", d.Name(), diskOf(d.Name()))
		}
	}
	if diskOf("ไม่มี") != "" {
		t.Error("ดิสก์ที่ไม่มีต้องได้ค่าว่าง")
	}
}

func TestIsNTFS(t *testing.T) {
	for h, want := range map[string]bool{"\xebR\x90NTFS    \x00": true, "\xebX\x90-FVE-FS-\x00": true, "\xebX\x90MSDOS5.0\x00": false, "": false} {
		if isNTFS([]byte(h)) != want {
			t.Errorf("%q: ต้องได้ %v", h, want)
		}
	}
}

// seccompRun รันตัวกรองเหมือนเคอร์เนล
func seccompRun(t *testing.T, nr, arch, arg0 uint32) uint32 {
	t.Helper()
	var a uint32
	f := seccompFilter()
	for pc := 0; pc < len(f); pc++ {
		switch i := f[pc]; i.Code {
		case unix.BPF_LD | unix.BPF_W | unix.BPF_ABS:
			a = map[uint32]uint32{0: nr, 4: arch, 16: arg0}[i.K]
		case unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K:
			if a == i.K {
				pc += int(i.Jt)
			} else {
				pc += int(i.Jf)
			}
		case unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K:
			if a >= i.K {
				pc += int(i.Jt)
			} else {
				pc += int(i.Jf)
			}
		case unix.BPF_RET | unix.BPF_K:
			return i.K
		}
	}
	t.Fatal("ตัวกรองไม่จบ")
	return 0
}

func TestSeccompFilter(t *testing.T) {
	const x64, i386 = unix.AUDIT_ARCH_X86_64, unix.AUDIT_ARCH_I386
	for _, n := range denied {
		if seccompRun(t, n, x64, 0) == unix.SECCOMP_RET_ALLOW {
			t.Errorf("syscall %d ต้องถูกห้าม", n)
		}
	}
	for _, n := range []uint32{unix.SYS_READ, unix.SYS_OPENAT, unix.SYS_CLONE, unix.SYS_EXECVE, unix.SYS_FUTEX, unix.SYS_EPOLL_PWAIT, unix.SYS_OPENAT2} {
		if seccompRun(t, n, x64, 0) != unix.SECCOMP_RET_ALLOW {
			t.Errorf("syscall %d ต้องใช้ได้", n)
		}
	}
	for d, want := range map[uint32]bool{unix.AF_UNIX: true, unix.AF_INET: true, unix.AF_INET6: true, unix.AF_NETLINK: true, unix.AF_ALG: false, unix.AF_VSOCK: false, unix.AF_PACKET: false} {
		if (seccompRun(t, unix.SYS_SOCKET, x64, d) == unix.SECCOMP_RET_ALLOW) != want {
			t.Errorf("socket แบบ %d: ต้องได้ %v", d, want)
		}
	}
	if seccompRun(t, unix.SYS_READ, i386, 0) == unix.SECCOMP_RET_ALLOW || seccompRun(t, 0x40000000|unix.SYS_READ, x64, 0) == unix.SECCOMP_RET_ALLOW {
		t.Error("ABI อื่นต้องใช้ไม่ได้ เพราะเลข syscall คนละชุด")
	}
}
