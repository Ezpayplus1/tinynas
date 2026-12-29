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
	ms := parseMounts("29 1 253:1 / / rw,relatime shared:1 - ext4 /dev/vda1 rw,discard\n40 29 0:36 /@home /home rw,noatime shared:5 master:2 - btrfs /dev/sdb2 rw,space_cache=v2\n41 29 8:1 / /mnt/my\\040disk\\134x ro - xfs /dev/sda1 rw\njunk\n42 29 0:5 /")
	want := []mountLine{
		{"253:1", "/", "/", "rw,relatime", "ext4", "/dev/vda1"},
		{"0:36", "/@home", "/home", "rw,noatime", "btrfs", "/dev/sdb2"},
		{"8:1", "/", `/mnt/my disk\x`, "ro", "xfs", "/dev/sda1"},
	}
	if !slices.Equal(ms, want) {
		t.Fatalf("got %+v", ms)
	}
}

func TestKernelTellsPeer(t *testing.T) {
	for r, want := range map[string]bool{"5.15.0-100-generic": true, "6.8.0-155-generic": true, "6.17.9": true, "6.18.0": false, "6.18.44-tinynas": false, "7.0.0-48-generic": false} {
		if kernelTellsPeer(r) != want {
			t.Errorf("%s: want %v", r, want)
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
			t.Errorf("peers=%v users=%v: got %v", c.peers, c.users, got)
		}
	}
}

func TestHostNames(t *testing.T) {
	if hostOK("localhost:8080", "") {
		t.Error("TinyNAS OS does not accept localhost")
	}
	asHost(t, &Host{HTTP: 8080, HTTPS: 443})
	for h, want := range map[string]bool{"localhost:8080": true, hostname() + ".local": true, hostname() + ":8080": true, "192.168.1.5:8080": true, "evil.example": false, hostname() + ".evil.example": false, "localhost.evil.example": false} {
		if hostOK(h, "") != want {
			t.Errorf("%s: want %v", h, want)
		}
	}
}

func TestHostBlocked(t *testing.T) {
	if hostBlocked("/api/net") {
		t.Error("TinyNAS OS must be able to set the IP")
	}
	for _, h := range []*Host{{}, {Slot: "a"}, {WebUpdate: true}, {Slot: "a", WebUpdate: true}} {
		asHost(t, h)
		off := h.Slot == "" || !h.WebUpdate
		for p, want := range map[string]bool{"/api/net": true, "/api/update": off, "/api/update/switch": off, "/api/pool": false, "/api/power": false} {
			if hostBlocked(p) != want {
				t.Errorf("%+v %s: want %v", h, p, want)
			}
		}
	}
}

// ---- run packets through the real firewall rules ----

type packet struct {
	in, src string
	proto   byte
	port    uint16
	syn     bool
}

// verdict goes through the rules one by one like the kernel. If none matches the packet passes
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
					t.Fatalf("unknown meta %v", e.Key)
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
					t.Fatalf("unknown payload %+v", e)
				}
			case *expr.Exthdr:
				regs[e.DestRegister] = []byte{0}
				if p.proto == e.Type { // here a fragment has the protocol number of its extension header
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
				t.Fatalf("unknown %T", e)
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
		{"web page from home", false, true, packet{"eth0", lan, 6, 8080, true}, true},
		{"web page from outside", false, true, packet{"eth0", far, 6, 8080, true}, false},
		{"SMB from home", false, true, packet{"eth0", lan, 6, 445, true}, true},
		{"SMB from outside", true, true, packet{"eth0", far, 6, 445, true}, false},
		{"SSH from outside is up to the machine", false, true, packet{"eth0", far, 6, 22, true}, true},
		{"the machine's own website on port 80", false, true, packet{"eth0", far, 6, 80, true}, true},
		{"HTTPS from home is not open", false, true, packet{"eth0", lan, 6, 443, true}, false},
		{"HTTPS over VPN", false, true, packet{vpnIface, vpn, 6, 443, true}, true},
		{"web page over VPN", false, true, packet{vpnIface, vpn, 6, 8080, true}, true},
		{"SMB over VPN when people can't be told apart", false, true, packet{vpnIface, vpn, 6, 445, true}, false},
		{"SMB over VPN", true, true, packet{vpnIface, vpn, 6, 445, true}, true},
		{"SSH over our VPN", true, true, packet{vpnIface, vpn, 6, 22, true}, false},
		{"UDP over our VPN", true, true, packet{vpnIface, vpn, 17, 53, false}, false},
		{"ping over our VPN", true, true, packet{vpnIface, vpn, 1, 0, false}, true},
		{"reply to an outgoing connection over our VPN", true, true, packet{vpnIface, vpn, 6, 50000, false}, true},
		{"SSH over the machine's VPN", false, false, packet{vpnIface, vpn, 6, 22, true}, true},
		{"SMB over the machine's VPN when people can't be told apart", false, false, packet{vpnIface, vpn, 6, 445, true}, false},
		{"fake VPN address from the LAN cable", true, true, packet{"eth0", vpn, 6, 445, true}, false},
		{"from this machine itself", false, true, packet{"lo", "127.0.0.1", 6, 445, true}, true},
		{"plugin over VPN", false, true, packet{vpnIface, vpn, 6, 8081, true}, true},
		{"plugin not open to the machine's VPN", false, false, packet{vpnIface, vpn, 17, 1900, false}, false},
		{"plugin from outside", false, true, packet{"eth0", far, 17, 1900, false}, false},
		{"container over our VPN", false, true, packet{vpnIface, vpn, 6, 8096, true}, true},
		{"container not open to VPN", false, true, packet{vpnIface, vpn, 6, 9000, true}, false},
		{"container from outside is up to the machine", false, true, packet{"eth0", far, 6, 8096, true}, true},
	} {
		v4 := hostRules(families(nil)[0], 8080, 443, c.smbVPN, c.own, fwSet{Plugins: plug, Containers: []fwPort{{6, 8096, true}, {6, 9000, false}}})
		if got := verdict(t, v4, c.p); got != c.want {
			t.Errorf("%s: got %v", c.what, got)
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
		t.Error("must see that the TCP port is used and the same UDP number is free")
	}
	l.Close()
	if portTaken(6, p) {
		t.Error("the port must be free after closing")
	}
}

func TestKeepFree(t *testing.T) {
	if keepFree(20e9) != 5e9 || keepFree(1000e9) != 50e9 {
		t.Error("must leave the machine at least 5 GB or 5%")
	}
}

func TestDiskOf(t *testing.T) {
	ds, _ := os.ReadDir("/sys/block")
	for _, d := range ds {
		if diskOf(d.Name()) != d.Name() {
			t.Errorf("%s: got %q", d.Name(), diskOf(d.Name()))
		}
	}
	if diskOf("none") != "" {
		t.Error("a missing disk must give an empty value")
	}
}

func TestIsNTFS(t *testing.T) {
	for h, want := range map[string]bool{"\xebR\x90NTFS    \x00": true, "\xebX\x90-FVE-FS-\x00": true, "\xebX\x90MSDOS5.0\x00": false, "": false} {
		if isNTFS([]byte(h)) != want {
			t.Errorf("%q: want %v", h, want)
		}
	}
}

// seccompRun runs the filter like the kernel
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
		case unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K:
			if a&i.K != 0 {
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
	t.Fatal("filter does not end")
	return 0
}

func TestSeccompFilter(t *testing.T) {
	const x64, i386 = unix.AUDIT_ARCH_X86_64, unix.AUDIT_ARCH_I386
	for _, n := range denied {
		if seccompRun(t, n, x64, 0) == unix.SECCOMP_RET_ALLOW {
			t.Errorf("syscall %d must be blocked", n)
		}
	}
	for _, n := range []uint32{unix.SYS_READ, unix.SYS_OPENAT, unix.SYS_EXECVE, unix.SYS_FUTEX, unix.SYS_EPOLL_PWAIT, unix.SYS_OPENAT2} {
		if seccompRun(t, n, x64, 0) != unix.SECCOMP_RET_ALLOW {
			t.Errorf("syscall %d must work", n)
		}
	}
	const thread, fork = unix.CLONE_VM | unix.CLONE_FS | unix.CLONE_FILES | unix.CLONE_SIGHAND | unix.CLONE_THREAD | unix.CLONE_SYSVSEM | unix.CLONE_SETTLS | unix.CLONE_PARENT_SETTID | unix.CLONE_CHILD_CLEARTID, unix.CLONE_CHILD_SETTID | unix.CLONE_CHILD_CLEARTID | uint32(unix.SIGCHLD)
	for flags, want := range map[uint32]bool{thread: true, fork: true, unix.CLONE_VFORK | unix.CLONE_VM | uint32(unix.SIGCHLD): true, unix.CLONE_NEWUSER: false, unix.CLONE_NEWNET | uint32(unix.SIGCHLD): false, unix.CLONE_NEWNS | fork: false} {
		if (seccompRun(t, unix.SYS_CLONE, x64, flags) == unix.SECCOMP_RET_ALLOW) != want {
			t.Errorf("clone %#x: want %v", flags, want)
		}
	}
	if got := seccompRun(t, unix.SYS_CLONE3, x64, 0); got != unix.SECCOMP_RET_ERRNO|uint32(unix.ENOSYS) {
		t.Errorf("clone3 must look missing, so programs use clone: %#x", got)
	}
	for d, want := range map[uint32]bool{unix.AF_UNIX: true, unix.AF_INET: true, unix.AF_INET6: true, unix.AF_NETLINK: true, unix.AF_ALG: false, unix.AF_VSOCK: false, unix.AF_PACKET: false} {
		if (seccompRun(t, unix.SYS_SOCKET, x64, d) == unix.SECCOMP_RET_ALLOW) != want {
			t.Errorf("socket %d: want %v", d, want)
		}
	}
	if seccompRun(t, unix.SYS_READ, i386, 0) == unix.SECCOMP_RET_ALLOW || seccompRun(t, 0x40000000|unix.SYS_READ, x64, 0) == unix.SECCOMP_RET_ALLOW {
		t.Error("another ABI must not work, because its syscall numbers differ")
	}
}
