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

// hostRules: ownVPN = tailscale0 เป็นของเรา ไม่ใช่ของเครื่อง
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
	for _, p := range set.Containers { // พอร์ตของคอนเทนเนอร์เป็นเรื่องของเครื่อง เปิดเพิ่มแค่ทาง VPN ของ NAS
		if p.VPN && ownVPN {
			add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
	}
	if ownVPN { // VPN ของ NAS ต้องไม่พาคนนอกไปถึงบริการอื่นของเครื่อง เช่น SSH
		add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchProto(f.icmp))
		add(expr.VerdictAccept, matchIface(vpnIface), matchSrc(f.vpn), matchTCPFlags(expr.CmpOpNeq))
		add(expr.VerdictDrop, matchIface(vpnIface))
	}
	add(expr.VerdictDrop, matchPort(https.Proto, expr.CmpOpEq, https.Port))
	for _, p := range open {
		add(expr.VerdictDrop, matchSrc(f.vpn), matchPort(p.Proto, expr.CmpOpEq, p.Port)) // ช่วงของ VPN ใน IPv6 ซ้อนอยู่ในที่อยู่ภายใน
		for _, n := range f.lan {
			add(expr.VerdictAccept, matchSrc(n), matchPort(p.Proto, expr.CmpOpEq, p.Port))
		}
		add(expr.VerdictDrop, matchPort(p.Proto, expr.CmpOpEq, p.Port))
	}
	return
}

// hostForward กันไม่ให้ VPN ของ NAS พาไปถึงคอนเทนเนอร์ของเครื่อง ซึ่ง Docker เปิดพอร์ตด้วยการส่งต่อ จึงไม่ผ่านกฎของ input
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

// keepFirewall ใส่กฎกลับเมื่อโปรแกรมอื่นล้างทั้งหมด เช่น nft flush ruleset และปรับตามช่วง IPv6 ของบ้าน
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
	if !slices.Equal(h.lan6, lanPrefixes6()) { // ผู้ให้บริการเปลี่ยนช่วง IPv6 ของบ้าน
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
	return net.Listen("tcp", ":"+strconv.Itoa(port)) // ทั้ง IPv4 และ IPv6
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
