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
		"20010db8000100020000000000000000 40 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eth0\n" + // again
		"20010db8000900000000000000000000 30 " + zero + " 00 " + zero + " 00000100 00000001 00000000 00000001 eth0\n" + // too wide for a LAN
		"20010db8000300000000000000000000 40 " + zero + " 00 fe800000000000000000000000000001 00000100 00000001 00000000 00000003 eth0\n" + // through a router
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
			t.Errorf("%s want %v", ip, want)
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
		{"web from the same range", usb, packet{"eth0", near, 6, 80, true}, true},
		{"web from the internet", usb, packet{"eth0", far, 6, 80, true}, false},
		{"SMB from the internet", usb, packet{"eth0", far, 6, 445, true}, false},
		{"SMB from link-local", usb, packet{"eth0", "fe80::1", 6, 445, true}, true},
		{"SMB from ULA", usb, packet{"eth0", "fd00::1", 6, 445, true}, true},
		{"an undeclared port, from home", usb, packet{"eth0", near, 6, 9999, true}, false},
		{"undeclared UDP", usb, packet{"eth0", near, 17, 5353, false}, false},
		{"direct Tailscale from the internet", usb, packet{"eth0", far, 17, 41641, false}, true},
		{"reply to an outgoing connection", usb, packet{"eth0", far, 6, 50000, false}, true},
		{"DNS reply", usb, packet{"eth0", far, 17, 40000, false}, true},
		{"router advertisement", usb, packet{"eth0", "fe80::1", 58, 0, false}, true},
		{"fragment", usb, packet{"eth0", near, 44, 80, false}, false},
		{"HTTPS from home is not open", usb, packet{"eth0", near, 6, 443, true}, false},
		{"HTTPS over VPN", usb, packet{vpnIface, vpn, 6, 443, true}, true},
		{"plugin not open to VPN", usb, packet{vpnIface, vpn, 17, 1900, false}, false},
		{"fake VPN address from the LAN cable", usb, packet{"eth0", vpn, 6, 445, true}, false},
		{"from this machine itself", usb, packet{"lo", "::1", 6, 445, true}, true},

		{"Linux: web from the same range", host(false, true), packet{"eth0", near, 6, 80, true}, true},
		{"Linux: web from the internet", host(false, true), packet{"eth0", far, 6, 80, true}, false},
		{"Linux: SSH is up to the machine", host(false, true), packet{"eth0", far, 6, 22, true}, true},
		{"Linux: fragments are up to the machine", host(false, true), packet{"eth0", far, 44, 80, false}, true},
		{"Linux: SSH over our VPN", host(true, true), packet{vpnIface, vpn, 6, 22, true}, false},
		{"Linux: SSH over the machine's VPN", host(true, false), packet{vpnIface, vpn, 6, 22, true}, true},
		{"Linux: SMB over VPN when people can't be told apart", host(false, false), packet{vpnIface, vpn, 6, 445, true}, false},
		{"Linux: SMB over VPN", host(true, false), packet{vpnIface, vpn, 6, 445, true}, true},
		{"Linux: fake VPN address", host(true, true), packet{"eth0", vpn, 6, 445, true}, false},
	} {
		if got := verdict(t, c.rules, c.p); got != c.want {
			t.Errorf("%s: got %v", c.what, got)
		}
	}
}
