package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"syscall"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
)

// The firewall on an existing Linux: it only covers the NAS ports, other ports are left alone.
// This table lives next to the existing firewall (ufw, firewalld, nftables). If either side says no, the packet is dropped

// hostRules: ownVPN = tailscale0 is ours, not the machine's
func hostRules(f ipFamily, httpPort, httpsPort int, smbVPN, ownVPN bool, set fwSet) (rules [][]expr.Any) {
	add := func(verdict expr.VerdictKind, parts ...[]expr.Any) {
		rules = append(rules, append(slices.Concat(parts...), &expr.Verdict{Kind: verdict}))
	}
	https := fwPort{6, uint16(httpsPort), true}
	open := append([]fwPort{{6, uint16(httpPort), true}, {6, 445, smbVPN}}, set.Plugins...)

	add(expr.VerdictAccept, matchIface("lo"))
	for _, p := range append([]fwPort{https}, open...) {
		if p.VPN {
			add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
	}
	for _, p := range set.Containers { // container ports belong to the machine. Only the way over the NAS's VPN is added
		if p.VPN && ownVPN {
			add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
	}
	if ownVPN { // the NAS's VPN must not lead people to other services of the machine, such as SSH
		add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchProto(f.icmp))
		add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchTCPFlags(expr.CmpOpNeq))
		add(expr.VerdictDrop, matchIface(vpnIface))
	}
	add(expr.VerdictDrop, matchPort(https.Proto, expr.CmpOpEq, https.Port))
	for _, p := range open {
		add(expr.VerdictDrop, matchSrc(f.vpn), matchPort(p.Proto, expr.CmpOpEq, p.Port)) // the IPv6 VPN range is inside the private range
		for _, n := range f.lan {
			add(expr.VerdictAccept, matchSrc(n), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
		add(expr.VerdictDrop, matchPort(p.Proto, expr.CmpOpEq, p.Port))
	}
	return
}

// hostForward keeps the NAS's VPN away from the machine's containers. Docker opens their ports by forwarding, which skips the input rules
func hostForward(ownVPN, docker bool) (rules [][]expr.Any) {
	if ownVPN && !docker {
		drop := &expr.Verdict{Kind: expr.VerdictDrop}
		rules = [][]expr.Any{append(append(matchIface(vpnIface), matchTCPFlags(expr.CmpOpEq)...), drop), append(append(matchIface(vpnIface), matchProto(17)...), drop)}
	}
	return
}

const fwTable = "tinynas"

func (h *Host) installLocked() error {
	lan6 := lanPrefixes6()
	err := writeRules(families(lan6), func(f ipFamily) [][]expr.Any {
		return hostRules(f, h.HTTP, h.HTTPS, h.smbVPN, !h.hostVPN, h.plugins)
	}, hostForward(!h.hostVPN, h.plugins.Docker))
	if err == nil {
		h.lan6 = lan6
	}
	return err
}

func (h *Host) setPluginPorts(p fwSet) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.plugins
	h.plugins = p
	err := h.installLocked()
	if err != nil {
		h.plugins = old
	}
	return err
}

// smbOverVPN: if the kernel can't tell who came over VPN, rights per person are impossible, so it is only open when everyone has the VPN right
func (h *Host) smbOverVPN(c Config) bool {
	return h.peers || len(c.Users) > 0 && !slices.ContainsFunc(c.Users, func(u User) bool { return !u.VPN })
}

func (h *Host) setUsers(c Config) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	on := h.smbOverVPN(c)
	if on == h.smbVPN {
		return nil
	}
	h.smbVPN = on
	err := h.installLocked()
	if err != nil {
		h.smbVPN = !on
	}
	return err
}

// keepFirewall puts the rules back when another program clears everything, such as nft flush ruleset, and follows the home IPv6 range
func (h *Host) keepFirewall() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, err := nftConn()
	if err != nil {
		return err
	}
	for _, f := range []nftables.TableFamily{nftables.TableFamilyIPv4, nftables.TableFamilyIPv6} {
		ts, err := c.ListTablesOfFamily(f)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(ts, func(t *nftables.Table) bool { return t.Name == fwTable }) {
			logf("firewall rules were removed by another program, adding them back")
			return h.installLocked()
		}
	}
	if !slices.Equal(h.lan6, lanPrefixes6()) { // the provider changed the home IPv6 range
		return h.installLocked()
	}
	return nil
}

func removeHostFirewall() {
	c, err := nftConn()
	if err != nil {
		return
	}
	for _, f := range []nftables.TableFamily{nftables.TableFamilyIPv4, nftables.TableFamilyIPv6} {
		c.AddTable(&nftables.Table{Family: f, Name: fwTable}) // deleting a table that doesn't exist is an error, so create it first
		c.DelTable(&nftables.Table{Family: f, Name: fwTable})
	}
	c.Flush()
}

// ---- Tailscale already on the machine ----

const hostTSSock = hostRoot + "/run/tailscale/tailscaled.sock"

// hostHasTailscale looks for the program, not its state, because at boot that service may not be up yet.
// Two tailscaled on one machine fight over routes, so the machine's own is used if there is one
func hostHasTailscale() bool {
	for _, p := range []string{"/usr/sbin/tailscaled", "/usr/bin/tailscaled", "/usr/local/sbin/tailscaled", "/usr/local/bin/tailscaled", "/run/tailscale/tailscaled.sock"} {
		if _, err := os.Stat(hostRoot + p); err == nil {
			return true
		}
	}
	return false
}

func usesHostVPN() bool { return hosted != nil && hosted.hostVPN }

// ---- ports ----

func listenWeb(port int) (net.Listener, error) {
	return net.Listen("tcp", ":"+strconv.Itoa(port)) // both IPv4 and IPv6
}

// portTaken tells whether another program holds the port
func portTaken(proto byte, port uint16) bool {
	addr := fmt.Sprintf(":%d", port)
	var err error
	if proto == 17 {
		var c net.PacketConn
		if c, err = net.ListenPacket("udp", addr); err == nil {
			c.Close()
		}
	} else {
		var l net.Listener
		if l, err = net.Listen("tcp", addr); err == nil {
			l.Close()
		}
	}
	return errors.Is(err, syscall.EADDRINUSE)
}

// hostIPs are the addresses people at home can open the NAS with, without the inner networks of Docker or virtual machines
func hostIPs() []string {
	var first, rest []string
	gws := gateways(sysStr("/proc/net/route"))
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		_, err := os.Stat("/sys/class/net/" + i.Name + "/device")
		if i.Name == vpnIface || i.Flags&net.FlagUp == 0 || err != nil && gws[i.Name] == "" {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip == nil || ip.To4() == nil || ip.IsLoopback() {
				continue
			}
			if gws[i.Name] != "" {
				first = append(first, ip.String())
			} else {
				rest = append(rest, ip.String())
			}
		}
	}
	return append(first, rest...)
}
