package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// NetConfig ว่าง = DHCP ทุกพอร์ต ผูกกับ MAC เพราะชื่อพอร์ตเปลี่ยนได้เมื่อเพิ่มการ์ด
type NetConfig struct {
	MAC     string   `json:"mac,omitempty"`
	IP      string   `json:"ip,omitempty"` // แบบ 192.168.1.10/24
	Gateway string   `json:"gateway,omitempty"`
	DNS     []string `json:"dns,omitempty"`
}

const netTrialTime = 2 * time.Minute

// lease ตรวจค่าทั้งหมดและแปลงเป็นรูปแบบเดียวกับที่ได้จาก DHCP
func (c NetConfig) lease() (l lease, err error) {
	p, err := netip.ParsePrefix(c.IP)
	if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 {
		return l, errors.New("IP ต้องเป็นแบบ 192.168.1.10/24")
	}
	ip := p.Addr()
	inLAN := slices.ContainsFunc([]string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}, func(n string) bool {
		return netip.MustParsePrefix(n).Contains(ip)
	})
	if !inLAN { // ไฟร์วอลล์รับเฉพาะช่วงเหล่านี้ IP อื่นจะล็อกตัวเองออก
		return l, errors.New("ใช้ได้เฉพาะ IP ในบ้าน (10.x, 172.16-31.x, 192.168.x)")
	}
	mask := net.CIDRMask(p.Bits(), 32)
	b, first := ip.As4(), p.Masked().Addr().As4()
	host := binary.BigEndian.Uint32(b[:]) - binary.BigEndian.Uint32(first[:])
	if host == 0 || host == 1<<(32-p.Bits())-1 {
		return l, errors.New("IP นี้เป็นเลขสงวนของวงแลน เลือกเลขอื่น")
	}
	l.IP, l.Mask = net.IP(ip.AsSlice()), net.IP(mask)
	gw, err := netip.ParseAddr(c.Gateway)
	if err != nil || !p.Contains(gw) || gw == ip {
		return l, errors.New("เราเตอร์ต้องอยู่วงเดียวกับ IP และไม่ซ้ำกัน")
	}
	l.Router = net.IP(gw.AsSlice())
	if len(c.DNS) > 3 {
		return l, errors.New("ใส่ DNS ได้ไม่เกิน 3 ตัว")
	}
	for _, d := range c.DNS {
		a, err := netip.ParseAddr(d)
		if err != nil || !a.Is4() || a.IsUnspecified() || a.IsMulticast() {
			return l, errors.New("DNS ไม่ถูกต้อง: " + d)
		}
		l.DNS = append(l.DNS, net.IP(a.AsSlice()))
	}
	return l, nil
}

type netTrial struct {
	old, want NetConfig
	ip        string // ที่อยู่ที่ผู้ใช้ต้องเปิด
	until     time.Time
	started   bool // ค่าใหม่เริ่มใช้แล้ว คำขอก่อนหน้านี้ไม่นับเป็นการยืนยัน
}

type Network struct {
	mu      sync.Mutex
	cfg     NetConfig
	gen     int // เพิ่มทุกครั้งที่ค่าเปลี่ยน พอร์ตแลนจะเริ่มใหม่
	applied int // gen ล่าสุดที่ตั้งลงพอร์ตสำเร็จ
	trial   *netTrial
	notice  string
	standby map[string]string
}

func (n *Network) setStandby(name, by string) {
	n.mu.Lock()
	if n.standby == nil {
		n.standby = map[string]string{}
	}
	n.standby[name] = by
	n.mu.Unlock()
}

func (n *Network) set(c NetConfig) {
	n.mu.Lock()
	n.cfg = c
	n.gen++
	n.mu.Unlock()
}

func (n *Network) current() (NetConfig, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cfg, n.gen
}

func (n *Network) markApplied(gen int) {
	n.mu.Lock()
	n.applied = gen
	n.mu.Unlock()
}

// begin ใช้ค่าใหม่แบบชั่วคราว ถ้าไม่มีใครยืนยันภายในเวลา จะคืนค่าเดิม
func (n *Network) begin(want NetConfig, ip string, delay, limit time.Duration) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.trial != nil {
		return errors.New("กำลังรอยืนยันการเปลี่ยน IP ครั้งก่อนอยู่")
	}
	t := &netTrial{old: n.cfg, want: want, ip: ip, until: time.Now().Add(delay + limit)}
	n.trial, n.notice = t, ""
	time.AfterFunc(delay, func() { // ให้คำตอบออกไปก่อน
		n.set(want)
		n.mu.Lock()
		t.started = true
		n.mu.Unlock()
	})
	time.AfterFunc(delay+limit, func() {
		n.mu.Lock()
		expired := n.trial == t
		if expired {
			n.trial = nil
			n.notice = "ไม่มีใครเข้าหน้าเว็บผ่าน " + t.ip + " ภายในเวลา จึงกลับไปใช้ค่าเครือข่ายเดิม"
		}
		n.mu.Unlock()
		if expired {
			logf("network change was not confirmed, reverting")
			n.set(t.old)
		}
	})
	return nil
}

// take รับคำยืนยัน คืน nil ถ้าคำขอนี้ไม่ได้พิสูจน์ว่าที่อยู่ใหม่ใช้ได้
func (n *Network) take(local net.IP) *netTrial {
	n.mu.Lock()
	defer n.mu.Unlock()
	t := n.trial
	if t == nil || !t.started || n.applied != n.gen {
		return nil
	}
	if t.want.IP != "" && local.String() != t.ip && !isVPN(local) {
		return nil // เข้ามาทางพอร์ตอื่น
	}
	n.trial = nil
	return t
}

var vpnPrefixes = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix(vpnNet6)}

func isVPN(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && slices.ContainsFunc(vpnPrefixes, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
}

func (a *App) confirmNet(r *http.Request) {
	la, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if la == nil {
		return
	}
	t := a.net.take(la.IP)
	if t == nil {
		return
	}
	go func() {
		a.op.Lock()
		defer a.op.Unlock()
		if err := a.update(false, func(c *Config) error { c.Net = t.want; return nil }); err != nil {
			logf("save network: %v", err)
			a.net.set(t.old)
			a.net.mu.Lock()
			a.net.notice = "บันทึกค่าเครือข่ายไม่ได้ จึงกลับไปใช้ค่าเดิม: " + err.Error()
			a.net.mu.Unlock()
		}
	}()
}

// ---- พอร์ตแลน ----

type Port struct {
	Name    string `json:"name"`
	MAC     string `json:"mac"`
	Up      bool   `json:"up"`
	Speed   string `json:"speed,omitempty"` // Mb/s
	IP      string `json:"ip,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	Driver  string `json:"driver,omitempty"`
	Wifi    bool   `json:"wifi,omitempty"`
	Standby string `json:"standby,omitempty"` // พักไว้เพราะสายแลนพอร์ตนี้ต่อวงเดียวกันอยู่
}

func ports() []Port {
	out := []Port{}
	gws := gateways(sysStr("/proc/net/route"))
	ents, _ := os.ReadDir("/sys/class/net")
	for _, e := range ents {
		n := e.Name()
		if !ownPort(n) {
			continue
		}
		p := Port{Name: n, MAC: sysStr("/sys/class/net", n, "address"), Up: carrier(n), Gateway: gws[n], Wifi: isWifi(n)}
		if s := sysStr("/sys/class/net", n, "speed"); p.Up && s != "" && s[0] != '-' {
			p.Speed = s
		}
		if l, err := os.Readlink("/sys/class/net/" + n + "/device/driver"); err == nil {
			p.Driver = filepath.Base(l)
		}
		if ifc, err := net.InterfaceByName(n); err == nil {
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if x, ok := a.(*net.IPNet); ok && x.IP.To4() != nil {
					p.IP = x.String()
				}
			}
		}
		out = append(out, p)
	}
	return out
}

func gateways(route string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(route, "\n") {
		f := strings.Fields(l)
		var gw uint32
		if len(f) < 3 || f[1] != "00000000" {
			continue
		}
		if n, _ := fmt.Sscanf(f[2], "%X", &gw); n == 1 && gw != 0 && out[f[0]] == "" {
			out[f[0]] = net.IPv4(byte(gw), byte(gw>>8), byte(gw>>16), byte(gw>>24)).String()
		}
	}
	return out
}

// deadNICs คืนรหัส PCI ของการ์ดแลนที่ไม่มีไดรเวอร์ เพื่อแสดงบนจอให้ผู้ใช้แจ้งได้
func deadNICs() (out []string) {
	devs, _ := filepath.Glob("/sys/bus/pci/devices/*")
	for _, d := range devs {
		if !strings.HasPrefix(sysStr(d, "class"), "0x02") {
			continue
		}
		if _, err := os.Stat(d + "/driver"); err != nil {
			out = append(out, strings.TrimPrefix(sysStr(d, "vendor"), "0x")+":"+strings.TrimPrefix(sysStr(d, "device"), "0x"))
		}
	}
	return
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

func arpRequest(mac net.HardwareAddr, src, dst net.IP) []byte {
	b := make([]byte, 42, 60)
	copy(b, []byte{255, 255, 255, 255, 255, 255})
	copy(b[6:], mac)
	copy(b[12:], []byte{8, 6, 0, 1, 8, 0, 6, 4, 0, 1})
	copy(b[22:], mac)
	copy(b[28:], src.To4())
	copy(b[38:], dst.To4())
	return b[:60]
}

func arpAnswer(b []byte, want net.IP) bool {
	return len(b) >= 42 && b[12] == 8 && b[13] == 6 && b[21] == 2 && net.IP(b[28:32]).Equal(want)
}

// arpFind ถามว่ามีเครื่องไหนใช้ IP นี้อยู่หรือไม่
func arpFind(ifc *net.Interface, src, ip net.IP) (bool, error) {
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, int(htons(syscall.ETH_P_ARP)))
	if err != nil {
		return false, err
	}
	defer syscall.Close(fd)
	to := &syscall.SockaddrLinklayer{Protocol: htons(syscall.ETH_P_ARP), Ifindex: ifc.Index}
	if err := syscall.Bind(fd, to); err != nil {
		return false, err
	}
	buf := make([]byte, 1500)
	for range 3 {
		if _, err := syscall.Write(fd, arpRequest(ifc.HardwareAddr, src, ip)); err != nil {
			return false, err
		}
		for end := time.Now().Add(400 * time.Millisecond); ; {
			left := time.Until(end)
			if left <= 0 {
				break
			}
			tv := syscall.NsecToTimeval(int64(max(left, time.Millisecond)))
			syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
			if n, err := syscall.Read(fd, buf); err == nil && arpAnswer(buf[:n], ip) {
				return true, nil
			}
		}
	}
	return false, nil
}

// checkNet ตรวจกับวงแลนจริงก่อนใช้ คืน IP ที่ผู้ใช้ต้องเปิดต่อ
func checkNet(c *NetConfig, all []Port) (string, error) {
	i := slices.IndexFunc(all, func(p Port) bool { return c.MAC == "" && p.IP != "" || c.MAC != "" && strings.EqualFold(p.MAC, c.MAC) })
	if i < 0 {
		return "", errors.New("ไม่พบพอร์ตแลนนี้")
	}
	port := all[i]
	if !port.Up {
		return "", errors.New("พอร์ต " + port.Name + " ไม่ได้เชื่อมต่อ")
	}
	ifc, err := net.InterfaceByName(port.Name)
	if err != nil {
		return "", err
	}
	if c.IP == "" {
		*c = NetConfig{}
		xid := rand.Uint32()
		o, err := dhcpExchange(port.Name, dhcpPacket(dhcpDiscover, xid, ifc.HardwareAddr, nil, nil, nil), xid, ifc.HardwareAddr, dhcpOffer)
		if err != nil {
			return "", errors.New("เราเตอร์ไม่แจก IP จึงยังใช้ค่าเดิม")
		}
		return o.IP.String(), nil
	}
	c.MAC = port.MAC
	l, err := c.lease()
	if err != nil {
		return "", err
	}
	mine, _, _ := strings.Cut(port.IP, "/")
	src := net.ParseIP(mine)
	if mine != l.IP.String() {
		if slices.ContainsFunc(all, func(p Port) bool { return strings.HasPrefix(p.IP, l.IP.String()+"/") }) {
			return "", errors.New("อีกพอร์ตของ NAS ใช้ IP นี้อยู่")
		}
		if used, err := arpFind(ifc, net.IPv4zero, l.IP); err != nil {
			return "", err
		} else if used {
			return "", errors.New("มีเครื่องอื่นใช้ " + l.IP.String() + " อยู่แล้ว เลือกเลขอื่น")
		}
	}
	if src == nil {
		src = net.IPv4zero
	}
	if found, err := arpFind(ifc, src, l.Router); err != nil {
		return "", err
	} else if !found {
		return "", errors.New("ไม่พบเราเตอร์ที่ " + l.Router.String() + " ในวงแลน")
	}
	return l.IP.String(), nil
}

func (a *App) netStatus() map[string]any {
	var wifi *wifiStatus
	if hosted == nil {
		wifi = a.wifi.status()
	}
	a.net.mu.Lock()
	defer a.net.mu.Unlock()
	all := ports()
	for i := range all {
		all[i].Standby = a.net.standby[all[i].Name]
	}
	m := map[string]any{"config": a.net.cfg, "ports": all, "notice": a.net.notice, "wifi": wifi}
	if t := a.net.trial; t != nil {
		m["trial"] = map[string]any{"ip": t.ip, "left": int(time.Until(t.until).Seconds())}
	}
	return m
}

func (a *App) netRoutes(m *http.ServeMux, locked func(func(req) error) func(http.ResponseWriter, req) error, body func(http.ResponseWriter, *http.Request) (req, bool)) {
	m.HandleFunc("POST /api/net", func(w http.ResponseWriter, r *http.Request) {
		q, ok := body(w, r)
		if !ok {
			return
		}
		var ip string
		err := locked(func(q req) (err error) {
			if ip, err = checkNet(&q.Net, ports()); err != nil {
				return err
			}
			return a.net.begin(q.Net, ip, time.Second, netTrialTime)
		})(w, q)
		reply(w, map[string]any{"ip": ip, "seconds": int(netTrialTime.Seconds())}, err)
	})
}
