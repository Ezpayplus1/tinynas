package main

import (
	"net"
	"slices"
	"testing"

	"github.com/google/nftables/expr"
)

func TestRoutes6(t *testing.T) {
	const zero = "00000000000000000000000000000000"
	routes := "20010db8000100020000000000000000 40 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eth0\n" +
		"20010db8000100020000000000000000 40 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eth0\n" + // ซ้ำ
		"20010db8000900000000000000000000 30 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eth0\n" + // กว้างเกินวงแลน
		"20010db8000300000000000000000000 40 " + zero + " 00 fe800000000000000000000000000001 00000100 00000001 00000000 00000003 eth0\n" + // ผ่านเราเตอร์
		"20010db8000400000000000000000000 40 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 ppp0\n" +
		"fe800000000000000000000000000000 40 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eth0\n" +
		zero + " 00 " + zero + " 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003 eth0\n" +
		zero + " 00 " + zero + " 00 " + zero + " ffffffff 00000001 00000000 00200200 lo\n" +
		"20010db8000100020000000000000005 80 " + zero + " 00 " + zero + " 00000000 00000002 00000000 80200001 eth0"
	lan := func(n string) bool { return n == "eth0" }
	if got := parseRoutes6(routes, lan); !slices.Equal(got, []string{"2001:db8:1:2::/64"}) {
		t.Error(got)
	}
	addrs := "20010db8000100020000000000000005 02 40 00 80 eth0\nfe800000000000000000000000000005 02 40 20 80 eth0\n20010db8000100020000000000000006 02 40 00 01 eth0\n20010db8000100020000000000000007 02 40 00 20 eth0\nfd000000000000000000000000000001 02 40 00 00 eth0\nfd7a115ca1e000000000000000000001 03 80 00 80 tailscale0"
	if got := parseAddrs6(addrs, lan); !slices.Equal(got, []string{"2001:db8:1:2::5", "fd00::1"}) {
		t.Error(got)
	}
}

func TestIsVPN(t *testing.T) {
	for ip, want := range map[string]bool{"100.64.0.1": true, "::ffff:100.64.0.1": true, "100.128.0.1": false, "192.168.1.1": false, "fd7a:115c:a1e0::5": true, "fd7a:115c:a1e1::5": false, "fe80::1": false, "2001:db8::1": false} {
		if isVPN(net.ParseIP(ip)) != want {
			t.Errorf("%s ต้องได้ %v", ip, want)
		}
	}
}

func TestRules6(t *testing.T) {
	const near, far, vpn = "2001:db8:1:2::9", "2001:db8:1:3::9", "fd7a:115c:a1e0::7"
	fam := families([]string{"2001:db8:1:2::/64"})[1]
	plug := []fwPort{{6, 8081, true}, {17, 1900, false}}
	usb := firewallRules(fam, plug)
	host := func(smbVPN, own bool) [][]expr.Any { return hostRules(fam, 80, 443, smbVPN, own, fwSet{Plugins: plug}) }
	for _, c := range []struct {
		what  string
		rules [][]expr.Any
		p     packet
		want  bool
	}{
		{"เว็บจากช่วงเดียวกัน", usb, packet{"eth0", near, 6, 80, true}, true},
		{"เว็บจากอินเทอร์เน็ต", usb, packet{"eth0", far, 6, 80, true}, false},
		{"SMB จากอินเทอร์เน็ต", usb, packet{"eth0", far, 6, 445, true}, false},
		{"SMB จาก link-local", usb, packet{"eth0", "fe80::1", 6, 445, true}, true},
		{"SMB จาก ULA", usb, packet{"eth0", "fd00::1", 6, 445, true}, true},
		{"พอร์ตที่ไม่ได้ประกาศ จากในบ้าน", usb, packet{"eth0", near, 6, 9999, true}, false},
		{"UDP ที่ไม่ได้ประกาศ", usb, packet{"eth0", near, 17, 5353, false}, false},
		{"Tailscale ต่อตรงจากอินเทอร์เน็ต", usb, packet{"eth0", far, 17, 41641, false}, true},
		{"คำตอบของสายที่ออกไป", usb, packet{"eth0", far, 6, 50000, false}, true},
		{"คำตอบ DNS", usb, packet{"eth0", far, 17, 40000, false}, true},
		{"ประกาศของเราเตอร์", usb, packet{"eth0", "fe80::1", 58, 0, false}, true},
		{"ชิ้นส่วน", usb, packet{"eth0", near, 44, 80, false}, false},
		{"HTTPS จากในบ้านไม่เปิด", usb, packet{"eth0", near, 6, 443, true}, false},
		{"HTTPS ผ่าน VPN", usb, packet{vpnIface, vpn, 6, 443, true}, true},
		{"ปลั๊กอินที่ไม่เปิดให้ VPN", usb, packet{vpnIface, vpn, 17, 1900, false}, false},
		{"ที่อยู่ VPN ปลอมจากสายแลน", usb, packet{"eth0", vpn, 6, 445, true}, false},
		{"จากเครื่องนี้เอง", usb, packet{"lo", "::1", 6, 445, true}, true},

		{"Linux: เว็บจากช่วงเดียวกัน", host(false, true), packet{"eth0", near, 6, 80, true}, true},
		{"Linux: เว็บจากอินเทอร์เน็ต", host(false, true), packet{"eth0", far, 6, 80, true}, false},
		{"Linux: SSH เป็นเรื่องของเครื่อง", host(false, true), packet{"eth0", far, 6, 22, true}, true},
		{"Linux: ชิ้นส่วนเป็นเรื่องของเครื่อง", host(false, true), packet{"eth0", far, 44, 80, false}, true},
		{"Linux: SSH ผ่าน VPN ของเรา", host(true, true), packet{vpnIface, vpn, 6, 22, true}, false},
		{"Linux: SSH ผ่าน VPN ของเครื่อง", host(true, false), packet{vpnIface, vpn, 6, 22, true}, true},
		{"Linux: SMB ผ่าน VPN เมื่อแยกคนไม่ได้", host(false, false), packet{vpnIface, vpn, 6, 445, true}, false},
		{"Linux: SMB ผ่าน VPN", host(true, false), packet{vpnIface, vpn, 6, 445, true}, true},
		{"Linux: ที่อยู่ VPN ปลอม", host(true, true), packet{"eth0", vpn, 6, 445, true}, false},
	} {
		if got := verdict(t, c.rules, c.p); got != c.want {
			t.Errorf("%s: ได้ %v", c.what, got)
		}
	}
}
