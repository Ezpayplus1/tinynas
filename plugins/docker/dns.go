package main

import (
	"fmt"
	"net/netip"
	"slices"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
)

// คอนเทนเนอร์ในแอปเดียวกันเรียกหากันด้วยชื่อผ่าน DNS ของ dockerd ที่ 127.0.0.11:53 ซึ่งตัวจริงฟังอยู่พอร์ตอื่น
// dockerd เรียกโปรแกรม iptables ใน network namespace ของคอนเทนเนอร์เพื่อโยงพอร์ตให้ TinyNAS ไม่มี iptables
// โปรแกรมนี้จึงรับหน้าที่แทนเมื่อถูกเรียกด้วยชื่อ iptables รู้จักแค่คำสั่งชุดนั้น (resolver_unix.go ของ moby) อย่างอื่นถือว่าผิดพลาด

type dnsRule struct {
	out   bool // ขาไปหา DNS ไม่ใช่ขากลับ
	proto byte
	match uint16
	to    netip.AddrPort // ขากลับมีแค่พอร์ต
	ip    netip.Addr
}

// parseDNSRule: -I DOCKER_OUTPUT -d IP -p udp --dport 53 -j DNAT --to-destination IP:PORT หรือ -I DOCKER_POSTROUTING -s IP -p udp --sport PORT -j SNAT --to-source :53
func parseDNSRule(args []string) (r dnsRule, err error) {
	if len(args) != 12 {
		return r, fmt.Errorf("ไม่รู้จักคำสั่ง %q", args)
	}
	proto := map[string]byte{"tcp": 6, "udp": 17}[args[5]]
	shape := slices.Clone(args)
	for _, i := range []int{3, 5, 7, 11} {
		shape[i] = ""
	}
	r.proto, r.out = proto, slices.Equal(shape, []string{"-I", "DOCKER_OUTPUT", "-d", "", "-p", "", "--dport", "", "-j", "DNAT", "--to-destination", ""})
	if !r.out && !slices.Equal(shape, []string{"-I", "DOCKER_POSTROUTING", "-s", "", "-p", "", "--sport", "", "-j", "SNAT", "--to-source", ""}) || proto == 0 {
		return r, fmt.Errorf("ไม่รู้จักคำสั่ง %q", args)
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
		err = fmt.Errorf("ไม่รู้จักคำสั่ง %q", args)
	}
	return r, err
}

func fakeIptables(args []string) error {
	args = slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--wait" })
	if len(args) < 4 || args[0] != "-t" || args[1] != "nat" {
		return fmt.Errorf("ไม่รู้จักคำสั่ง %q", args)
	}
	args = args[2:]
	c, err := nftables.New()
	if err != nil {
		return err
	}
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "docker-dns"})
	switch {
	case args[0] == "-C":
		return fmt.Errorf("ยังไม่มีกฎ") // ให้ dockerd สร้างใหม่ทุกครั้ง
	case args[0] == "-N" && args[1] == "DOCKER_OUTPUT": // คำสั่งแรกของชุด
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
