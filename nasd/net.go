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

func dropLease(name string) { ifAddr(name, syscall.SIOCSIFADDR, net.IPv4zero) } // remove the address and its routes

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
	if first { // routes of static IPs come before ports with DHCP
		r.metric = 1
	}
	if isWifi(name) { // if a cable is connected, use it first
		r.metric += 2
	}
	r.dst[0], r.gw[0], r.mask[0] = syscall.AF_INET, syscall.AF_INET, syscall.AF_INET
	copy(r.gw[4:], l.Router.To4())
	return ioctl(syscall.SIOCADDRT, unsafe.Pointer(&r))
}

// writeResolv sets the router's DNS servers. If it gave none, the router itself is asked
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

// carrier tells whether a port can send data. Wi-Fi reports carrier before the password is checked, so look at the state set by wpa_supplicant
func carrier(name string) bool {
	if isWifi(name) {
		return sysStr("/sys/class/net", name, "operstate") == "up"
	}
	return sysStr("/sys/class/net", name, "carrier") == "1"
}

// wiredTo finds a connected cable port in the same network as ip. Two ports in one network make answers leave the wrong way, so Wi-Fi gives way to the cable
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

// dhcpExchange sends and waits for the wanted answer, up to 3 times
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
	return lease{}, errors.New("No answer from DHCP")
}

var errNak = errors.New("The router refused the previous IP address")

func acquire(name string, mac net.HardwareAddr) (lease, error) {
	xid := rand.Uint32()
	o, err := dhcpExchange(name, dhcpPacket(dhcpDiscover, xid, mac, nil, nil, nil), xid, mac, dhcpOffer)
	if err != nil {
		return o, err
	}
	return dhcpExchange(name, dhcpPacket(dhcpRequest, xid, mac, nil, o.IP, o.Server), xid, mac, dhcpAck)
}

// serve takes care of one LAN port for as long as the machine runs, with DHCP or a static IP
func (n *Network) serve(name string, changed func()) {
	wifi := isWifi(name)
	if wifi {
		setIPv6(name, false) // until we know it doesn't clash with the cable
	} else {
		ifUp(name) // Wi-Fi is brought up by wpa_supplicant itself
	}
	n.setStandby(name, "")
	for {
		ifc, err := net.InterfaceByName(name)
		if err != nil {
			return // the USB LAN adapter was unplugged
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
		if fixed || cfg.IP == "" || !hasMAC(cfg.MAC) { // DNS servers set by the user win over those of other ports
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
		renew, told := time.Now().Add(l.Time/2), lanNameNow()
		for !stale() && (fixed || time.Now().Before(expire)) {
			time.Sleep(time.Second)
			if wired() != "" { // a cable was just connected
				dropLease(name)
				setIPv6(name, false)
				break
			}
			if fixed || time.Now().Before(renew) && told == lanNameNow() { // a new name is told to the router at once
				continue
			}
			told = lanNameNow()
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
	for time.Since(began) < 16*time.Second { // wait for the settings from the USB drive, so it doesn't start with DHCP and switch later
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
			key := name + sysStr("/sys/class/net", name, "ifindex") // plugging in again gives a new number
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

// resetNet is the way out when a wrong IP locks you out: put a file named reset-network on the USB drive and boot
func resetNet(c *Config) {
	files, _ := filepath.Glob(bootDir + "/[rR][eE][sS][eE][tT]-[nN][eE][tT][wW][oO][rR][kK]*") // Windows likes to add .txt by itself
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
		if !ownPort(i.Name) { // such as Docker's inner networks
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
