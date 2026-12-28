package main

import (
	"encoding/hex"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
)

// At home the kernel sets IPv6 itself from the router's announcements (SLAAC). Here we only read what it got

// isLANPort: a real LAN port or a bridge, not VPN, Docker or a direct line to the provider (ppp)
func isLANPort(name string) bool {
	dir := "/sys/class/net/" + name
	if name == "lo" || name == vpnIface || sysStr(dir, "type") != "1" {
		return false
	}
	if _, err := os.Stat(dir + "/device"); err == nil {
		return true
	}
	return hosted != nil && gateways(sysStr("/proc/net/route"))[name] != ""
}

func parseHex6(s string) (netip.Addr, bool) {
	b, err := hex.DecodeString(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return netip.AddrFromSlice(b)
}

var global6 = netip.MustParsePrefix("2000::/3")

// parseRoutes6 finds public ranges directly on the LAN, which are routes without a router (/proc/net/ipv6_route)
func parseRoutes6(s string, lan func(string) bool) (out []string) {
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) != 10 {
			continue
		}
		dst, ok := parseHex6(f[0])
		bits, err := strconv.ParseUint(f[1], 16, 8)
		if !ok || err != nil || bits < 64 || bits > 127 || !global6.Contains(dst) || strings.Trim(f[4], "0") != "" || !lan(f[9]) {
			continue
		}
		if p := netip.PrefixFrom(dst, int(bits)).Masked().String(); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return
}

func lanPrefixes6() []string { return parseRoutes6(sysStr("/proc/net/ipv6_route"), isLANPort) }

// parseAddrs6 are addresses the NAS can be opened with for long: not temporary, expiring or not ready ones (/proc/net/if_inet6)
func parseAddrs6(s string, lan func(string) bool) (out []string) {
	const temporary, deprecated, failed, tentative = 0x01, 0x20, 0x08, 0x40
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) != 6 || f[3] != "00" || !lan(f[5]) {
			continue
		}
		ip, ok := parseHex6(f[0])
		flags, err := strconv.ParseUint(f[4], 16, 32)
		if ok && err == nil && flags&(temporary|deprecated|failed|tentative) == 0 {
			out = append(out, ip.String())
		}
	}
	return
}

func myIP6s() []string { return parseAddrs6(sysStr("/proc/net/if_inet6"), isLANPort) }
