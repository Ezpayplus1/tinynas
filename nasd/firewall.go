package main

import (
	"errors"
	"net"
	"slices"
	"sync"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

// ipFamily is what differs between the IPv4 and IPv6 rules
type ipFamily struct {
	table nftables.TableFamily
	lan   []string // addresses that count as home
	vpn   string
	icmp  byte
}

const vpnNet6 = "fd7a:115c:a1e0::/48"

func families(lan6 []string) []ipFamily {
	return []ipFamily{
		{nftables.TableFamilyIPv4, []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16"}, "100.64.0.0/10", 1},
		// IPv6 addresses at home are mostly public and reachable from anywhere, so apart from private ones only the ranges on the same LAN are accepted (lan6)
		{nftables.TableFamilyIPv6, append([]string{"::1/128", "fe80::/10", "fc00::/7"}, lan6...), vpnNet6, 58},
	}
}

// fwPort is a port open to the home network, and to VPN when vpn is true
type fwPort struct {
	Proto byte // 6 = TCP, 17 = UDP
	Port  uint16
	VPN   bool
}

func matchIface(name string) []expr.Any {
	b := make([]byte, 16)
	copy(b, name)
	return []expr.Any{&expr.Meta{Key: expr.MetaKeyIIFNAME, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: b}}
}

func matchSrc(cidr string) []expr.Any {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	at, size := uint32(12), uint32(4)
	if len(n.IP) == net.IPv6len {
		at, size = 8, 16
	}
	return []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: at, Len: size},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: size, Mask: n.Mask, Xor: make([]byte, size)},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: n.IP},
	}
}

// matchFragment: the kernel checks IPv6 rules before joining fragments, and later fragments have no port to look at, so none are accepted (IPv4 is joined first)
func matchFragment() []expr.Any {
	return []expr.Any{&expr.Exthdr{DestRegister: 1, Type: 44, Len: 1, Flags: unix.NFT_EXTHDR_F_PRESENT, Op: expr.ExthdrOpIpv6},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{1}}}
}

func matchProto(p byte) []expr.Any {
	return []expr.Any{&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{p}}}
}

func matchPort(proto byte, op expr.CmpOp, port uint16) []expr.Any {
	return append(matchProto(proto),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: op, Register: 1, Data: binaryutil.BigEndian.PutUint16(port)})
}

// matchTCPFlags looks at SYN and ACK: only SYN means the other side is starting a connection. Anything else answers an existing one
func matchTCPFlags(op expr.CmpOp) []expr.Any {
	return append(matchProto(6),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 13, Len: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 1, Mask: []byte{0x12}, Xor: []byte{0}},
		&expr.Cmp{Op: op, Register: 1, Data: []byte{0x02}})
}

// firewallRules: over VPN only the web page, SMB, ping and plugins allowed by the admin. Elsewhere only home addresses
// HTTPS is only for VPN, because the certificate only fits the VPN name
// Undeclared ports are all closed, so a plugin can't accept connections without the admin knowing
func firewallRules(f ipFamily, plugins []fwPort) (rules [][]expr.Any) {
	add := func(verdict expr.VerdictKind, parts ...[]expr.Any) {
		var r []expr.Any
		for _, p := range parts {
			r = append(r, p...)
		}
		rules = append(rules, append(r, &expr.Verdict{Kind: verdict}))
	}
	add(expr.VerdictAccept, matchIface("lo"))
	open := append([]fwPort{{6, 80, true}, {6, 445, true}}, plugins...)
	for _, p := range append([]fwPort{{6, 443, true}}, open...) {
		if p.VPN {
			add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
	}
	add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchProto(f.icmp))
	add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchTCPFlags(expr.CmpOpNeq)) // such as backing up to another machine on the VPN
	add(expr.VerdictDrop, matchIface(vpnIface))
	add(expr.VerdictDrop, matchSrc(f.vpn)) // fake VPN addresses from the LAN cable
	if f.table == nftables.TableFamilyIPv6 {
		add(expr.VerdictDrop, matchFragment())
	}
	add(expr.VerdictDrop, matchPort(6, expr.CmpOpEq, 443))
	for _, p := range open {
		for _, n := range f.lan {
			add(expr.VerdictAccept, matchSrc(n), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
		add(expr.VerdictDrop, matchPort(p.Proto, expr.CmpOpEq, p.Port))
	}
	add(expr.VerdictDrop, matchTCPFlags(expr.CmpOpEq))
	for _, p := range []uint16{68, 41641} { // DHCP and Tailscale
		add(expr.VerdictAccept, matchPort(17, expr.CmpOpEq, p))
	}
	add(expr.VerdictDrop, matchPort(17, expr.CmpOpLt, 32768)) // from 32768 up are answers to questions this machine asked
	return
}

// fw is the set of rules in use in TinyNAS OS (on an existing Linux it is in Host)
var fw struct {
	sync.Mutex
	set  fwSet
	lan6 []string
}

// installFirewall swaps the whole set at once, so there is no moment without rules
func installFirewall(set fwSet) error {
	if hosted != nil {
		return hosted.setPluginPorts(set)
	}
	fw.Lock()
	defer fw.Unlock()
	lan6 := lanPrefixes6()
	open := slices.Concat(set.Plugins, set.Containers)
	err := writeRules(families(lan6), func(f ipFamily) [][]expr.Any { return firewallRules(f, open) }, nil)
	if err == nil {
		fw.set, fw.lan6 = set, lan6
	}
	return err
}

// followLAN6 updates the rules when the internet provider changes the home IPv6 range
func followLAN6() {
	fw.Lock()
	set, same := fw.set, slices.Equal(fw.lan6, lanPrefixes6())
	fw.Unlock()
	if !same {
		if err := installFirewall(set); err != nil {
			logf("firewall: %v", err)
		}
	}
}

// nftConn: all rules go in one message, and the kernel answers every rule before we start reading.
// The normal buffer takes about ten ports. This number is a limit, no memory is set aside
func nftConn() (*nftables.Conn, error) {
	const size = 16 << 20
	return nftables.New(nftables.WithSockOptions(func(c *netlink.Conn) error {
		return errors.Join(c.SetReadBuffer(size), c.SetWriteBuffer(size))
	}))
}

// writeRules: empty forward = leave passing packets alone
func writeRules(fams []ipFamily, rules func(ipFamily) [][]expr.Any, forward [][]expr.Any) error {
	c, err := nftConn()
	if err != nil {
		return err
	}
	accept := nftables.ChainPolicyAccept
	for _, f := range fams {
		t := c.AddTable(&nftables.Table{Family: f.table, Name: fwTable})
		ch := c.AddChain(&nftables.Chain{Name: "input", Table: t, Type: nftables.ChainTypeFilter,
			Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
		c.FlushChain(ch)
		for _, r := range rules(f) {
			c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: r})
		}
		ch = c.AddChain(&nftables.Chain{Name: "forward", Table: t, Type: nftables.ChainTypeFilter,
			Hooknum: nftables.ChainHookForward, Priority: nftables.ChainPriorityFilter, Policy: &accept})
		c.FlushChain(ch)
		for _, r := range forward {
			c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: r})
		}
	}
	return c.Flush()
}
