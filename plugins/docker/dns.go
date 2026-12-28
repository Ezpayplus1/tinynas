package main

import (
	"fmt"
	"net/netip"
	"slices"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
)

// Containers of one app find each other by name through dockerd's DNS at 127.0.0.11:53, which really listens on another port.
// dockerd calls the program iptables in the container's network namespace to connect the ports, and TinyNAS has no iptables.
// So this program does the job when it is called by the name iptables. It only knows that set of commands (moby's resolver_unix.go), anything else is an error

type dnsRule struct {
	out   bool // on the way to the DNS, not back
	proto byte
	match uint16
	to    netip.AddrPort // the way back only has a port
	ip    netip.Addr
}

// parseDNSRule: -I DOCKER_OUTPUT -d IP -p udp --dport 53 -j DNAT --to-destination IP:PORT or -I DOCKER_POSTROUTING -s IP -p udp --sport PORT -j SNAT --to-source :53
func parseDNSRule(args []string) (r dnsRule, err error) {
	if len(args) != 12 {
		return r, fmt.Errorf("unknown command %q", args)
	}
	proto := map[string]byte{"tcp": 6, "udp": 17}[args[5]]
	shape := slices.Clone(args)
	for _, i := range []int{3, 5, 7, 11} {
		shape[i] = ""
	}
	r.proto, r.out = proto, slices.Equal(shape, []string{"-I", "DOCKER_OUTPUT", "-d", "", "-p", "", "--dport", "", "-j", "DNAT", "--to-destination", ""})
	if !r.out && !slices.Equal(shape, []string{"-I", "DOCKER_POSTROUTING", "-s", "", "-p", "", "--sport", "", "-j", "SNAT", "--to-source", ""}) || proto == 0 {
		return r, fmt.Errorf("unknown command %q", args)
	}
	to := args[11]
	if !r.out {
		to = "0.0.0.0" + to
	}
	var m netip.AddrPort
	if m, err = netip.ParseAddrPort(args[3] + ":" + args[7]); err != nil {
		return r, err
	}
	r.ip, r.match = m.Addr(), m.Port()
	r.to, err = netip.ParseAddrPort(to)
	if err == nil && (!r.ip.Is4() || !r.to.Addr().Is4()) {
		err = fmt.Errorf("unknown command %q", args)
	}
	return r, err
}

func fakeIptables(args []string) error {
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--wait" })
	if len(args) < 4 || args[0] != "-t" || args[1] != "nat" {
		return fmt.Errorf("unknown command %q", args)
	}
	args = args[2:]
	c, err := nftables.New()
	if err != nil {
		return err
	}
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "docker-dns"})
	switch {
	case args[0] == "-C":
		return fmt.Errorf("there are no rules yet") // make dockerd create them again every time
	case args[0] == "-N" && args[1] == "DOCKER_OUTPUT": // first command of the set
		c.FlushTable(t)
		return c.Flush()
	case args[0] == "-N", args[0] == "-I" && (args[1] == "OUTPUT" || args[1] == "POSTROUTING"):
		return nil
	}
	r, err := parseDNSRule(args)
	if err != nil {
		return err
	}
	ch := &nftables.Chain{Name: "to", Table: t, Type: nftables.ChainTypeNAT, Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityNATDest}
	kind, addrAt, portAt := expr.NATTypeDestNAT, uint32(16), uint32(2)
	if !r.out {
		ch = &nftables.Chain{Name: "from", Table: t, Type: nftables.ChainTypeNAT, Hooknum: nftables.ChainHookPostrouting, Priority: nftables.ChainPriorityNATSource}
		kind, addrAt, portAt = expr.NATTypeSourceNAT, 12, 0
	}
	e := []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: addrAt, Len: 4}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: r.ip.AsSlice()},
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{r.proto}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: portAt, Len: 2}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.BigEndian.PutUint16(r.match)},
		&expr.Immediate{Register: 2, Data: binaryutil.BigEndian.PutUint16(r.to.Port())},
	}
	nat := &expr.NAT{Type: kind, Family: uint32(nftables.TableFamilyIPv4), RegProtoMin: 2, Specified: true}
	if r.out {
		e = append(e, &expr.Immediate{Register: 1, Data: r.to.Addr().AsSlice()})
		nat.RegAddrMin = 1
	}
	c.AddRule(&nftables.Rule{Table: t, Chain: c.AddChain(ch), Exprs: append(e, nat)})
	return c.Flush()
}
