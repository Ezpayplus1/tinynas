package main

import (
	"net"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
)

var lanNets = []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16"}

const vpnNet = "100.64.0.0/10"

// fwPort คือพอร์ตที่เปิดรับจากในบ้าน และจาก VPN ถ้า VPN เป็นจริง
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
	return []expr.Any{
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 12, Len: 4},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: n.Mask, Xor: make([]byte, 4)},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: n.IP.To4()},
	}
}

func matchProto(p byte) []expr.Any {
	return []expr.Any{&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{p}}}
}

func matchPort(proto byte, op expr.CmpOp, port uint16) []expr.Any {
	return append(matchProto(proto),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: op, Register: 1, Data: binaryutil.BigEndian.PutUint16(port)})
}

// matchTCPFlags เทียบ SYN กับ ACK: มีแค่ SYN คือฝั่งโน้นเริ่มต่อเข้ามา อย่างอื่นคือคำตอบของการต่อที่มีอยู่แล้ว
func matchTCPFlags(op expr.CmpOp) []expr.Any {
	return append(matchProto(6),
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 13, Len: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 1, Mask: []byte{0x12}, Xor: []byte{0}},
		&expr.Cmp{Op: op, Register: 1, Data: []byte{0x02}})
}

// firewallRules: ขา VPN เข้าได้แค่เว็บ, SMB, ping และปลั๊กอินที่ผู้ดูแลอนุญาต ขาอื่นเข้าได้เฉพาะ IP ในบ้าน
// HTTPS มีเฉพาะขา VPN เพราะใบรับรองใช้ได้กับชื่อใน VPN เท่านั้น
// พอร์ตที่ไม่ได้ประกาศถูกปิดทั้งหมด ปลั๊กอินจึงเปิดรับจากภายนอกโดยที่ผู้ดูแลไม่รู้ไม่ได้
func firewallRules(plugins []fwPort) (rules [][]expr.Any) {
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
			add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(vpnNet), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
	}
	add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(vpnNet), matchProto(1))
	add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(vpnNet), matchTCPFlags(expr.CmpOpNeq)) // เช่นสำรองข้อมูลไปอีกเครื่องใน VPN
	add(expr.VerdictDrop, matchIface(vpnIface))
	add(expr.VerdictDrop, matchPort(6, expr.CmpOpEq, 443))
	for _, p := range open {
		for _, n := range lanNets {
			add(expr.VerdictAccept, matchSrc(n), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
		add(expr.VerdictDrop, matchPort(p.Proto, expr.CmpOpEq, p.Port))
	}
	add(expr.VerdictDrop, matchTCPFlags(expr.CmpOpEq))
	for _, p := range []uint16{68, 41641} { // DHCP และ Tailscale
		add(expr.VerdictAccept, matchPort(17, expr.CmpOpEq, p))
	}
	add(expr.VerdictDrop, matchPort(17, expr.CmpOpLt, 32768)) // ตั้งแต่ 32768 คือคำตอบของคำถามที่เครื่องนี้ส่งไป
	return
}

// installFirewall เปลี่ยนกฎทั้งชุดในครั้งเดียว ไม่มีช่วงที่ไม่มีกฎ
func installFirewall(plugins []fwPort) error {
	if hosted != nil {
		return hosted.setPluginPorts(plugins)
	}
	c, err := nftables.New()
	if err != nil {
		return err
	}
	accept := nftables.ChainPolicyAccept
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: "tinynas"})
	ch := c.AddChain(&nftables.Chain{Name: "input", Table: t, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
	c.FlushChain(ch)
	for _, r := range firewallRules(plugins) {
		c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: r})
	}
	return c.Flush()
}
