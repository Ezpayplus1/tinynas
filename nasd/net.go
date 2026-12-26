package main

import (
	"errors"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func ioctl(req uintptr, arg unsafe.Pointer) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

func ifAddr(name string, req uintptr, ip net.IP) error {
	var r [40]byte
	copy(r[:15], name)
	r[16] = syscall.AF_INET
	copy(r[20:24], ip.To4())
	return ioctl(req, unsafe.Pointer(&r))
}

func ifUp(name string) error {
	var r [40]byte
	copy(r[:15], name)
	if err := ioctl(syscall.SIOCGIFFLAGS, unsafe.Pointer(&r)); err != nil {
		return err
	}
	r[16] |= syscall.IFF_UP
	return ioctl(syscall.SIOCSIFFLAGS, unsafe.Pointer(&r))
}

type rtentry struct {
	_                 uint64
	dst, gw, mask     [16]byte
	flags             uint16
	_                 int16
	_                 uint64
	_                 [4]int16
	metric            int16
	dev               *byte
	mtu, window, irtt uint64
}

func dropLease(name string) { ifAddr(name, syscall.SIOCSIFADDR, net.IPv4zero) } // ลบที่อยู่พร้อมเส้นทาง

func setLease(name string, l lease, first bool) error {
	dropLease(name)
	if err := ifAddr(name, syscall.SIOCSIFADDR, l.IP); err != nil {
		return err
	}
	if err := ifAddr(name, syscall.SIOCSIFNETMASK, l.Mask); err != nil {
		return err
	}
	if l.Router == nil {
		return nil
	}
	dev := append([]byte(name), 0)
	r := rtentry{flags: syscall.RTF_UP | syscall.RTF_GATEWAY, dev: &dev[0], metric: 2}
	if first { // เส้นทางของ IP คงที่มาก่อนพอร์ตที่ใช้ DHCP
		r.metric = 1
	}
	if isWifi(name) { // มีสายแลนก็ออกทางสายก่อน
		r.metric += 2
	}
	r.dst[0], r.gw[0], r.mask[0] = syscall.AF_INET, syscall.AF_INET, syscall.AF_INET
	copy(r.gw[4:], l.Router.To4())
	return ioctl(syscall.SIOCADDRT, unsafe.Pointer(&r))
}

// writeResolv ตั้ง DNS จากเราเตอร์ ถ้าไม่ได้ให้มาจะถามเราเตอร์เอง
func writeResolv(l lease) error {
	dns := l.DNS
	if len(dns) == 0 && l.Router != nil {
		dns = []net.IP{l.Router}
	}
	var b strings.Builder
	for _, ip := range dns {
		b.WriteString("nameserver " + ip.String() + "\n")
	}
	return os.WriteFile("/etc/resolv.conf", []byte(b.String()), 0644)
}

// carrier บอกว่าพอร์ตพร้อมส่งข้อมูล Wi-Fi ขึ้น carrier ก่อนรหัสผ่าน จึงดูสถานะที่ wpa_supplicant ตั้งให้
func carrier(name string) bool {
	if isWifi(name) {
		return sysStr("/sys/class/net", name, "operstate") == "up"
	}
	return sysStr("/sys/class/net", name, "carrier") == "1"
}

// wiredTo หาสายแลนที่ต่ออยู่และอยู่วงเดียวกับ ip สองพอร์ตในวงเดียวกันทำให้คำตอบออกผิดทาง Wi-Fi จึงหลีกให้สาย
func wiredTo(ip net.IP, all []Port) string {
	for _, p := range all {
		if _, n, err := net.ParseCIDR(p.IP); err == nil && !p.Wifi && p.Up && n.Contains(ip) {
			return p.Name
		}
	}
	return ""
}

func setIPv6(name string, on bool) {
	v := "1"
	if on {
		v = "0"
	}
	f := "/proc/sys/net/ipv6/conf/" + name + "/disable_ipv6"
	if sysStr(f) != v {
		os.WriteFile(f, []byte(v), 0644)
	}
}

// dhcpExchange ส่งแล้วรอคำตอบที่ต้องการ ลองซ้ำ 3 ครั้ง
func dhcpExchange(name string, pkt []byte, xid uint32, mac net.HardwareAddr, ok byte) (lease, error) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return lease{}, err
	}
	defer syscall.Close(fd)
	syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	if err := syscall.SetsockoptString(fd, syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, name); err != nil {
		return lease{}, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Port: 68}); err != nil {
		return lease{}, err
	}
	buf := make([]byte, 1500)
	for try := range 3 {
		if err := syscall.Sendto(fd, pkt, 0, &syscall.SockaddrInet4{Port: 67, Addr: [4]byte{255, 255, 255, 255}}); err != nil {
			return lease{}, err
		}
		for end := time.Now().Add(time.Duration(2<<try) * time.Second); ; {
			left := time.Until(end)
			if left <= 0 {
				break
			}
			tv := syscall.NsecToTimeval(int64(max(left, time.Millisecond)))
			syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
			n, _, err := syscall.Recvfrom(fd, buf, 0)
			if err != nil {
				continue
			}
			typ, l, err := parseDHCP(buf[:n], xid, mac)
			if err == nil && typ == ok {
				return l, nil
			}
			if err == nil && typ == dhcpNak {
				return l, errNak
			}
		}
	}
	return lease{}, errors.New("ไม่มีคำตอบจาก DHCP")
}

var errNak = errors.New("เราเตอร์ปฏิเสธ IP เดิม")

func acquire(name string, mac net.HardwareAddr) (lease, error) {
	xid := rand.Uint32()
	o, err := dhcpExchange(name, dhcpPacket(dhcpDiscover, xid, mac, nil, nil, nil), xid, mac, dhcpOffer)
	if err != nil {
		return o, err
	}
	return dhcpExchange(name, dhcpPacket(dhcpRequest, xid, mac, nil, o.IP, o.Server), xid, mac, dhcpAck)
}

// serve ดูแลพอร์ตแลนหนึ่งพอร์ตตลอดอายุเครื่อง ทั้งแบบ DHCP และ IP คงที่
func (n *Network) serve(name string, changed func()) {
	wifi := isWifi(name)
	if wifi {
		setIPv6(name, false) // จนกว่าจะรู้ว่าไม่ชนกับสายแลน
	} else {
		ifUp(name) // ส่วน Wi-Fi นั้น wpa_supplicant เปิดเอง
	}
	n.setStandby(name, "")
	for {
		ifc, err := net.InterfaceByName(name)
		if err != nil {
			return // USB LAN ถูกถอด
		}
		if !carrier(name) {
			time.Sleep(time.Second)
			continue
		}
		mac := ifc.HardwareAddr
		cfg, gen := n.current()
		fixed := cfg.IP != "" && strings.EqualFold(cfg.MAC, mac.String())
		stale := func() bool { _, g := n.current(); return g != gen || !carrier(name) }
		var l lease
		if fixed {
			l, err = cfg.lease()
		} else {
			l, err = acquire(name, mac)
		}
		if stale() {
			continue
		}
		wired := func() string {
			if !wifi {
				return ""
			}
			return wiredTo(l.IP, ports())
		}
		if by := wired(); err == nil && by != "" {
			n.setStandby(name, by)
			for !stale() && wired() != "" {
				time.Sleep(time.Second)
			}
			n.setStandby(name, "")
			continue
		}
		if err == nil {
			err = setLease(name, l, fixed)
		}
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		if fixed || cfg.IP == "" || !hasMAC(cfg.MAC) { // DNS ที่ผู้ใช้ตั้งเองสำคัญกว่าของพอร์ตอื่น
			if err := writeResolv(l); err != nil {
				logf("resolv.conf: %v", err)
			}
			n.markApplied(gen)
		}
		if wifi {
			setIPv6(name, true)
		}
		changed()
		expire := time.Now().Add(l.Time)
		renew := time.Now().Add(l.Time / 2)
		for !stale() && (fixed || time.Now().Before(expire)) {
			time.Sleep(time.Second)
			if wired() != "" { // เพิ่งเสียบสายแลน
				dropLease(name)
				setIPv6(name, false)
				break
			}
			if fixed || time.Now().Before(renew) {
				continue
			}
			xid := rand.Uint32()
			got, err := dhcpExchange(name, dhcpPacket(dhcpRequest, xid, mac, l.IP, nil, nil), xid, mac, dhcpAck)
			if err == nil && got.IP.Equal(l.IP) {
				expire, renew = time.Now().Add(got.Time), time.Now().Add(got.Time/2)
			} else if err == errNak || err == nil {
				break
			} else {
				renew = time.Now().Add(max(time.Until(expire)/2, 30*time.Second))
			}
		}
		ifAddr(name, syscall.SIOCSIFADDR, net.IPv4zero)
		changed()
	}
}

func hasMAC(mac string) bool {
	ifs, _ := net.Interfaces()
	return slices.ContainsFunc(ifs, func(i net.Interface) bool { return strings.EqualFold(i.HardwareAddr.String(), mac) })
}

func (n *Network) watch(changed func()) {
	ifUp("lo")
	ifAddr("lo", syscall.SIOCSIFADDR, net.IPv4(127, 0, 0, 1))
	began := time.Now()
	for time.Since(began) < 16*time.Second { // รอค่าจาก USB ก่อน ไม่ให้ขอ DHCP แล้วสลับทีหลัง
		if _, gen := n.current(); gen > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	seen := map[string]bool{}
	warned := false
	for ; ; time.Sleep(3 * time.Second) {
		followLAN6()
		ents, _ := os.ReadDir("/sys/class/net")
		now := map[string]bool{}
		for _, e := range ents {
			name := e.Name()
			if !ownPort(name) {
				continue
			}
			key := name + sysStr("/sys/class/net", name, "ifindex") // ถอดเสียบใหม่ได้เลขใหม่
			now[key] = true
			if !seen[key] {
				go n.serve(name, changed)
			}
		}
		seen = now
		if len(now) == 0 && !warned && time.Since(began) > 20*time.Second {
			warned = true
			logf("no supported network card found. Unsupported PCI devices: %s", strings.Join(append(deadNICs(), "(end)"), " "))
		}
	}
}

// resetNet คือทางออกเมื่อตั้ง IP แล้วเข้าไม่ได้: วางไฟล์ reset-network บน USB แล้วบูต
func resetNet(c *Config) {
	files, _ := filepath.Glob(bootDir + "/[rR][eE][sS][eE][tT]-[nN][eE][tT][wW][oO][rR][kK]*") // Windows มักเติม .txt ให้เอง
	if len(files) == 0 {
		return
	}
	n := *c
	n.Net = NetConfig{}
	if err := saveToBoot(n); err != nil {
		logf("reset network: %v", err)
	} else {
		withBootWritable(func() error {
			for _, f := range files {
				os.Remove(f)
			}
			return nil
		})
	}
	*c = n
	logf("network settings were reset to DHCP")
}

func myIPs() (out []string) {
	if hosted != nil {
		return hostIPs()
	}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if !ownPort(i.Name) { // เช่นเครือข่ายภายในของ Docker
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ip, _, _ := strings.Cut(a.String(), "/")
			if p := net.ParseIP(ip); p != nil && p.To4() != nil {
				out = append(out, ip)
			}
		}
	}
	return
}
