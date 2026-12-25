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

// ไฟร์วอลล์บน Linux ที่มีอยู่แล้ว: คุมเฉพาะพอร์ตของ NAS พอร์ตอื่นของเครื่องไม่ถูกแตะ
// ตารางนี้อยู่คู่กับไฟร์วอลล์เดิม (ufw, firewalld, nftables) ถ้าฝั่งไหนไม่ให้ผ่าน แพ็กเก็ตนั้นก็ไม่ผ่าน

// hostRules คืนกฎของ IPv4 และ IPv6 ownVPN = tailscale0 เป็นของเรา ไม่ใช่ของเครื่อง
func hostRules(httpPort, httpsPort int, smbVPN, ownVPN bool, plugins []fwPort) (v4, v6 [][]expr.Any) {
	rule := func(verdict expr.VerdictKind, parts ...[]expr.Any) []expr.Any {
		return append(slices.Concat(parts...), &expr.Verdict{Kind: verdict})
	}
	add := func(r []expr.Any) { v4 = append(v4, r) }
	https := fwPort{6, uint16(httpsPort), true}
	open := append([]fwPort{{6, uint16(httpPort), true}, {6, 445, smbVPN}}, plugins...)
	all := append([]fwPort{https}, open...)

	add(rule(expr.VerdictAccept, matchIface("lo")))
	for _, p := range all {
		if p.VPN {
			add(rule(expr.VerdictAccept, matchIface(vpnIface), matchSrc(vpnNet), matchPort(p.Proto, expr.CmpOpEq, p.Port)))
		}
	}
	if ownVPN { // VPN ของ NAS ต้องไม่พาคนนอกไปถึงบริการอื่นของเครื่อง เช่น SSH
		add(rule(expr.VerdictAccept, matchIface(vpnIface), matchSrc(vpnNet), matchProto(1)))
		add(rule(expr.VerdictAccept, matchIface(vpnIface), matchSrc(vpnNet), matchTCPFlags(expr.CmpOpNeq)))
		add(rule(expr.VerdictDrop, matchIface(vpnIface)))
	}
	add(rule(expr.VerdictDrop, matchPort(https.Proto, expr.CmpOpEq, https.Port)))
	for _, p := range open {
		for _, n := range lanNets {
			add(rule(expr.VerdictAccept, matchSrc(n), matchPort(p.Proto, expr.CmpOpEq, p.Port)))
		}
		add(rule(expr.VerdictDrop, matchPort(p.Proto, expr.CmpOpEq, p.Port)))
	}

	// IPv6 ในบ้านส่วนใหญ่เป็นที่อยู่สาธารณะที่เข้าถึงได้จากทั่วโลก พอร์ตของ NAS จึงรับเฉพาะ IPv4
	v6 = append(v6, rule(expr.VerdictAccept, matchIface("lo")))
	if ownVPN {
		v6 = append(v6, rule(expr.VerdictDrop, matchIface(vpnIface)))
	}
	for _, p := range all {
		v6 = append(v6, rule(expr.VerdictDrop, matchPort(p.Proto, expr.CmpOpEq, p.Port)))
	}
	return
}

const fwTable = "tinynas"

func (h *Host) installLocked() error {
	c, err := nftables.New()
	if err != nil {
		return err
	}
	v4, v6 := hostRules(h.HTTP, h.HTTPS, h.smbVPN, !h.hostVPN, h.plugins)
	accept := nftables.ChainPolicyAccept
	for fam, rules := range map[nftables.TableFamily][][]expr.Any{nftables.TableFamilyIPv4: v4, nftables.TableFamilyIPv6: v6} {
		t := c.AddTable(&nftables.Table{Family: fam, Name: fwTable})
		ch := c.AddChain(&nftables.Chain{Name: "input", Table: t, Type: nftables.ChainTypeFilter,
			Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
		c.FlushChain(ch)
		for _, r := range rules {
			c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: r})
		}
	}
	return c.Flush()
}

func (h *Host) setPluginPorts(p []fwPort) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.plugins
	h.plugins = slices.Clone(p)
	err := h.installLocked()
	if err != nil {
		h.plugins = old
	}
	return err
}

// smbOverVPN: ถ้าเคอร์เนลบอกไม่ได้ว่าใครต่อมาจาก VPN ก็แยกสิทธิ์รายคนไม่ได้ จึงเปิดเมื่อทุกคนมีสิทธิ์ VPN เท่านั้น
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

// keepFirewall ใส่กฎกลับเมื่อโปรแกรมอื่นล้างทั้งหมด เช่น nft flush ruleset
func (h *Host) keepFirewall() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, err := nftables.New()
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
	return nil
}

func removeHostFirewall() {
	c, err := nftables.New()
	if err != nil {
		return
	}
	for _, f := range []nftables.TableFamily{nftables.TableFamilyIPv4, nftables.TableFamilyIPv6} {
		c.AddTable(&nftables.Table{Family: f, Name: fwTable}) // ลบตารางที่ไม่มีอยู่ถือว่าผิด จึงสร้างก่อนเสมอ
		c.DelTable(&nftables.Table{Family: f, Name: fwTable})
	}
	c.Flush()
}

// ---- Tailscale ที่ลงไว้ในเครื่องอยู่แล้ว ----

const hostTSSock = hostRoot + "/run/tailscale/tailscaled.sock"

// hostHasTailscale ดูจากโปรแกรม ไม่ใช่จากสถานะ เพราะตอนบูตบริการนั้นอาจยังไม่ขึ้น
// tailscaled สองตัวในเครื่องเดียวแย่งเส้นทางกันเอง จึงใช้ของเครื่องถ้ามี
func hostHasTailscale() bool {
	for _, p := range []string{"/usr/sbin/tailscaled", "/usr/bin/tailscaled", "/usr/local/sbin/tailscaled", "/usr/local/bin/tailscaled", "/run/tailscale/tailscaled.sock"} {
		if _, err := os.Stat(hostRoot + p); err == nil {
			return true
		}
	}
	return false
}

func usesHostVPN() bool { return hosted != nil && hosted.hostVPN }

// ---- พอร์ต ----

func listenWeb(port int) (net.Listener, error) {
	return net.Listen("tcp4", ":"+strconv.Itoa(port))
}

// portTaken บอกว่าโปรแกรมอื่นถือพอร์ตอยู่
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

// hostIPs คือที่อยู่ที่คนในบ้านใช้เปิด NAS ได้ ไม่รวมเครือข่ายภายในของ Docker หรือเครื่องเสมือน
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
