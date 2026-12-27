package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// UPS ที่ต่อ USB: อ่านสถานะตรงจากอุปกรณ์ผ่าน usbfs แล้วปิดเครื่องเองก่อนแบตหมด
// รู้จักสองแบบ: HID Power Device (APC, CyberPower, Eaton ฯลฯ) และ Megatec Q1 ผ่านชิป Cypress 0665:5161 ที่ UPS ราคาประหยัดใช้กัน
// ใช้เฉพาะแบบ USB บน Linux ที่มีอยู่แล้ว เจ้าของเครื่องเป็นคนดูแลเรื่องไฟเอง

const (
	upsEvery       = 5 * time.Second
	upsPercent     = 30
	upsMinutes     = 5 // ใช้เมื่อ UPS บอกเปอร์เซ็นต์ไม่ได้
	upsRuntime     = 5 * time.Minute
	upsLost        = time.Minute // ขาดการติดต่อระหว่างใช้แบต
	usbDevicesPath = "/sys/bus/usb/devices"
)

type UPSConfig struct {
	Percent int `json:"percent,omitempty"` // ปิดเครื่องเมื่อแบตเหลือเท่านี้ 0 = ค่าปกติ
	Minutes int `json:"minutes,omitempty"` // ปิดเครื่องเมื่อใช้แบตนานเท่านี้ 0 = ดูจากแบตอย่างเดียว
}

func (c UPSConfig) percent() int {
	if c.Percent > 0 {
		return c.Percent
	}
	return upsPercent
}

// upsState คือค่าที่อ่านได้หนึ่งครั้ง ค่าติดลบคือ UPS ไม่ได้บอก
type upsState struct {
	OnBattery bool          `json:"on_battery"`
	Low       bool          `json:"low"`
	Percent   int           `json:"percent"`
	Runtime   time.Duration `json:"-"`
	Seconds   int           `json:"seconds"`
}

// verdict คืนเหตุผลที่ต้องปิดเครื่องตอนนี้ ว่างคือยังอยู่ต่อได้
func (s upsState) verdict(c UPSConfig, onBattery time.Duration) string {
	limit := time.Duration(c.Minutes) * time.Minute
	if limit == 0 && s.Percent < 0 && s.Runtime < 0 {
		limit = upsMinutes * time.Minute
	}
	switch {
	case !s.OnBattery:
		return ""
	case s.Low:
		return "UPS แจ้งว่าแบตใกล้หมด"
	case s.Percent >= 0 && s.Percent <= c.percent():
		return fmt.Sprintf("แบตของ UPS เหลือ %d%%", s.Percent)
	case s.Runtime >= 0 && s.Runtime <= upsRuntime:
		return "UPS จ่ายไฟได้อีกไม่ถึง 5 นาที"
	case limit > 0 && onBattery >= limit:
		return fmt.Sprintf("ไฟดับนานเกิน %d นาที", int(limit/time.Minute))
	}
	return ""
}

type upsReader interface {
	read() (upsState, error)
	close()
}

type UPS struct {
	mu      sync.Mutex
	name    string // ว่าง = ไม่มี UPS
	st      upsState
	battery time.Time // ใช้แบตตั้งแต่เมื่อไร
	why     string    // กำลังจะปิดเครื่องเพราะ
}

func (u *UPS) set(f func()) {
	u.mu.Lock()
	f()
	u.mu.Unlock()
}

func (u *UPS) run(a *App) {
	var dev upsReader
	var name string
	var seen time.Time // อ่านได้ครั้งล่าสุด
	bad := 0
	for ; !a.closing.Load(); time.Sleep(upsEvery) {
		if dev == nil {
			if dev, name = findUPS(); dev != nil {
				logf("UPS: %s", name)
			}
		}
		var st upsState
		err := errors.New("no UPS")
		if dev != nil {
			if st, err = dev.read(); err != nil {
				if bad++; bad >= 3 {
					logf("UPS: %v", err)
					dev.close()
					dev, bad = nil, 0
				}
			} else {
				bad = 0
			}
		}
		var why, event string
		now := time.Now()
		u.set(func() {
			if err != nil {
				switch {
				case !u.battery.IsZero() && now.Sub(seen) > upsLost:
					why = "ติดต่อ UPS ไม่ได้ระหว่างไฟดับ"
				case u.battery.IsZero() && dev == nil:
					u.name = ""
				}
				return
			}
			seen, u.name = now, name
			st.Seconds = int(max(st.Runtime, -1) / time.Second)
			if st.Runtime < 0 {
				st.Seconds = -1
			}
			if st.OnBattery && u.battery.IsZero() {
				u.battery = now
				event = "ไฟดับ NAS ใช้แบตจาก UPS อยู่"
				if st.Percent >= 0 {
					event += fmt.Sprintf(" แบตเหลือ %d%%", st.Percent)
				}
			} else if !st.OnBattery && !u.battery.IsZero() {
				u.battery = time.Time{}
				event = "ไฟกลับมาแล้ว NAS ทำงานตามปกติ"
			}
			if u.st = st; st.OnBattery {
				why = st.verdict(a.config().UPS, now.Sub(u.battery))
			}
		})
		if event != "" {
			logf("UPS: on battery %v, %d%%", st.OnBattery, st.Percent)
			a.notifier.event(Alert{Title: map[bool]string{true: "ไฟดับ", false: "ไฟกลับมาแล้ว"}[st.OnBattery], Text: event, Urgent: st.OnBattery})
			go a.checkAlerts()
		}
		if why != "" {
			u.set(func() { u.why = why })
			logf("UPS: shutting down: %s", why)
			a.notifier.event(Alert{Title: "NAS กำลังปิดตัวเอง", Text: why + " จึงปิดเครื่องให้เรียบร้อยก่อนไฟหมด", Urgent: true})
			sent := make(chan struct{})
			go func() { a.checkAlerts(); close(sent) }()
			select {
			case <-sent:
			case <-time.After(15 * time.Second): // เน็ตมักดับไปด้วย
			}
			if dev != nil {
				dev.close()
			}
			time.AfterFunc(3*time.Minute, func() { // ขั้นตอนปิดค้าง แบตไม่รอ
				syscall.Sync()
				syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
			})
			a.shutdown(syscall.LINUX_REBOOT_CMD_POWER_OFF)
			return
		}
	}
}

func (u *UPS) alerts() []Alert {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.name == "" || u.battery.IsZero() {
		return nil
	}
	return []Alert{{Key: "ups", Title: "ใช้แบตจาก UPS อยู่", Text: "ไฟดับ NAS จะปิดตัวเองก่อนแบตหมด", Urgent: true}}
}

func (u *UPS) status(c UPSConfig) map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	m := map[string]any{"name": u.name, "stop_percent": c.percent(), "stop_minutes": c.Minutes, "why": u.why, "can": hosted == nil}
	if u.name != "" {
		m["state"] = u.st
	}
	return m
}

func (a *App) upsRoutes(post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	post("ups", false, locked(func(q req) error {
		if q.Percent < 10 || q.Percent > 90 || q.Minutes < 0 || q.Minutes > 240 {
			return errors.New("ค่าที่ตั้งไม่ถูกต้อง")
		}
		return a.saveOnly(func(c *Config) error { c.UPS = UPSConfig{q.Percent, q.Minutes}; return nil })
	}))
}

// ---- USB ----

type usbDev struct {
	f     *os.File
	iface uint32
}

func usbCall(f *os.File, op uintptr, arg unsafe.Pointer) (int, error) {
	n, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), op, uintptr(arg))
	if e != 0 {
		return 0, e
	}
	return int(n), nil
}

const (
	usbControl = 0xC0185500
	usbBulk    = 0xC0185502
	usbClaim   = 0x8004550F
	usbIoctl   = 0xC0105512
	usbDetach  = 0x5516
)

func openUSB(bus, dev string, iface int) (*usbDev, error) {
	b, _ := strconv.Atoi(bus)
	d, _ := strconv.Atoi(dev)
	f, err := os.OpenFile(fmt.Sprintf("/dev/bus/usb/%03d/%03d", b, d), os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	u := &usbDev{f, uint32(iface)}
	detach := struct {
		iface, code int32
		data        uintptr
	}{int32(iface), usbDetach, 0}
	usbCall(f, usbIoctl, unsafe.Pointer(&detach)) // ไม่มีไดรเวอร์จับอยู่ก็ตอบว่าผิดพลาด
	if _, err := usbCall(f, usbClaim, unsafe.Pointer(&u.iface)); err != nil {
		f.Close()
		return nil, err
	}
	return u, nil
}

func (u *usbDev) close() { u.f.Close() }

func (u *usbDev) control(kind, request byte, value, index uint16, data []byte) (int, error) {
	c := struct {
		kind, request        byte
		value, index, length uint16
		timeout              uint32
		_                    uint32
		data                 unsafe.Pointer
	}{kind, request, value, index, uint16(len(data)), 2000, 0, unsafe.Pointer(&data[0])}
	n, err := usbCall(u.f, usbControl, unsafe.Pointer(&c))
	runtime.KeepAlive(data)
	return n, err
}

func (u *usbDev) readInterrupt(endpoint uint32, data []byte, wait time.Duration) (int, error) {
	c := struct {
		endpoint, length, timeout uint32
		_                         uint32
		data                      unsafe.Pointer
	}{endpoint, uint32(len(data)), uint32(wait / time.Millisecond), 0, unsafe.Pointer(&data[0])}
	n, err := usbCall(u.f, usbBulk, unsafe.Pointer(&c))
	runtime.KeepAlive(data)
	return n, err
}

func findUPS() (upsReader, string) {
	ifaces, _ := filepath.Glob(usbDevicesPath + "/*:*")
	for _, p := range ifaces {
		if sysStr(p, "bInterfaceClass") != "03" {
			continue
		}
		d := filepath.Join(usbDevicesPath, strings.SplitN(filepath.Base(p), ":", 2)[0])
		iface, err := strconv.ParseInt(sysStr(p, "bInterfaceNumber"), 16, 16)
		if err != nil {
			continue
		}
		id := sysStr(d, "idVendor") + ":" + sysStr(d, "idProduct")
		megatec := id == "0665:5161"
		raw, _ := os.ReadFile(filepath.Join(d, "descriptors"))
		size := hidReportSize(raw, int(iface))
		if !megatec && size == 0 {
			continue
		}
		u, err := openUSB(sysStr(d, "busnum"), sysStr(d, "devnum"), int(iface))
		if err != nil {
			continue
		}
		var r upsReader
		if megatec {
			r = &megatecUPS{usb: u}
		} else {
			desc := make([]byte, size)
			n, err := u.control(0x81, 6, 0x2200, uint16(iface), desc)
			if err != nil {
				u.close()
				continue
			}
			fields := parseHID(desc[:n])
			if !isUPS(fields) {
				u.close()
				continue
			}
			r = &hidUPS{usb: u, fields: fields}
		}
		if _, err := r.read(); err != nil {
			u.close()
			continue
		}
		name := strings.TrimSpace(strings.Join(strings.Fields(sysStr(d, "manufacturer")+" "+sysStr(d, "product")), " "))
		if name == "" || megatec {
			name = "UPS (" + id + ")"
		}
		return r, cutRunes(strings.ToValidUTF8(name, ""), 60)
	}
	return nil, ""
}

// hidReportSize หาขนาดของ report descriptor จาก descriptor ของทั้งอุปกรณ์
func hidReportSize(b []byte, iface int) int {
	at := -1
	for len(b) >= 2 && b[0] >= 2 && int(b[0]) <= len(b) {
		switch d := b[:b[0]]; {
		case d[1] == 4 && len(d) >= 9:
			at = int(d[2])
		case d[1] == 0x21 && len(d) >= 9 && at == iface && d[6] == 0x22:
			return int(binary.LittleEndian.Uint16(d[7:]))
		}
		b = b[b[0]:]
	}
	return 0
}

// ---- HID Power Device ----

const (
	hidUPSApp      = 0x840004
	hidShutdown    = 0x840069 // ShutdownImminent
	hidBelow       = 0x850042 // BelowRemainingCapacityLimit
	hidDischarging = 0x850045
	hidRemaining   = 0x850066
	hidFull        = 0x850067
	hidRuntime     = 0x850068
	hidAC          = 0x8500D0
)

type hidField struct {
	usage    uint32
	kind     byte // 1 = input, 3 = feature
	report   byte
	bit      int // นับจากหลังเลขรายงาน
	size     int
	signed   bool
	exponent int
	numbered bool // รายงานมีเลขนำหน้า
	length   int  // ความยาวทั้งรายงานเป็นไบต์
}

func parseHID(b []byte) []hidField {
	type globals struct {
		page, size, count uint32
		min               int32
		exp               int
		report            byte
	}
	type slot struct{ kind, report byte }
	var g globals
	var stack []globals
	var usages []uint32
	var lo uint32
	bits := map[slot]int{}
	var out []hidField
	numbered := false
	for len(b) > 0 {
		h := b[0]
		n := int(h & 3)
		if n == 3 {
			n = 4
		}
		if h == 0xfe || len(b) < 1+n { // ไม่มีใครใช้รายการแบบยาว
			break
		}
		var v uint32
		for i := range n {
			v |= uint32(b[1+i]) << (8 * i)
		}
		sv := int32(v)
		if n == 1 {
			sv = int32(int8(v))
		} else if n == 2 {
			sv = int32(int16(v))
		}
		b = b[1+n:]
		full := func(u uint32) uint32 {
			if n < 4 {
				return g.page<<16 | u
			}
			return u
		}
		switch h &^ 3 {
		case 0x04:
			g.page = v
		case 0x14:
			g.min = sv
		case 0x54:
			if g.exp = int(v & 15); g.exp > 7 {
				g.exp -= 16
			}
		case 0x74:
			g.size = v
		case 0x84:
			g.report, numbered = byte(v), true
		case 0x94:
			g.count = v
		case 0xa4:
			if len(stack) < 16 {
				stack = append(stack, g)
			}
		case 0xb4:
			if len(stack) > 0 {
				g, stack = stack[len(stack)-1], stack[:len(stack)-1]
			}
		case 0x08:
			usages = append(usages, full(v))
		case 0x18:
			lo = full(v)
		case 0x28:
			for u := lo; u <= full(v) && len(usages) < 256; u++ {
				usages = append(usages, u)
			}
		case 0xa0:
			if len(usages) > 0 {
				out = append(out, hidField{usage: usages[0]})
			}
			usages = nil
		case 0xc0:
			usages = nil
		case 0x80, 0x90, 0xb0:
			kind := map[byte]byte{0x80: 1, 0x90: 2, 0xb0: 3}[h&^3]
			if g.size > 64 || g.count > 512 {
				return nil
			}
			s := slot{kind, g.report}
			for i := range int(g.count) {
				if v&1 == 0 && len(usages) > 0 && kind != 2 { // บิต 0 = ช่องเติม
					out = append(out, hidField{usage: usages[min(i, len(usages)-1)], kind: kind, report: g.report, bit: bits[s], size: int(g.size), signed: g.min < 0, exponent: g.exp})
				}
				bits[s] += int(g.size)
			}
			usages = nil
		}
	}
	for i := range out {
		if f := &out[i]; f.kind > 0 {
			f.numbered, f.length = numbered, (bits[slot{f.kind, f.report}]+7)/8
			if numbered {
				f.length++
			}
		}
	}
	return out
}

func isUPS(fields []hidField) bool {
	app, power := false, false
	for _, f := range fields {
		app = app || f.usage == hidUPSApp
		power = power || f.kind > 0 && (f.usage == hidAC || f.usage == hidDischarging)
	}
	return app && power
}

func (f hidField) value(report []byte) (int64, bool) {
	if f.numbered {
		if len(report) < 1 || report[0] != f.report {
			return 0, false
		}
		report = report[1:]
	}
	if f.size == 0 || f.size > 32 || f.bit+f.size > len(report)*8 {
		return 0, false
	}
	var v int64
	for i := range f.size {
		at := f.bit + i
		v |= int64(report[at/8]>>(at%8)&1) << i
	}
	if f.signed && v>>(f.size-1) == 1 {
		v -= 1 << f.size
	}
	return v, true
}

type hidUPS struct {
	usb    *usbDev
	fields []hidField
}

func (h *hidUPS) close() { h.usb.close() }

func (h *hidUPS) read() (upsState, error) {
	return readHID(h.fields, func(kind, report byte, b []byte) (int, error) {
		return h.usb.control(0xa1, 1, uint16(kind)<<8|uint16(report), uint16(h.usb.iface), b)
	})
}

// readHID ค่าหนึ่งอาจอยู่ในหลายรายงาน ใช้อันแรกที่อ่านได้ โดยเอา feature ก่อน
func readHID(fields []hidField, get func(kind, report byte, b []byte) (int, error)) (upsState, error) {
	type key struct{ kind, report byte }
	cache := map[key][]byte{}
	find := func(usage uint32) (int64, hidField, bool) {
		for _, kind := range []byte{3, 1} {
			for _, f := range fields {
				if f.usage != usage || f.kind != kind || f.length > 512 {
					continue
				}
				k := key{kind, f.report}
				b, ok := cache[k]
				if !ok {
					b = make([]byte, f.length)
					n, err := get(kind, f.report, b)
					if err != nil {
						n = 0
					}
					b = b[:n]
					cache[k] = b
				}
				if v, ok := f.value(b); ok {
					return v, f, true
				}
			}
		}
		return 0, hidField{}, false
	}
	s := upsState{Percent: -1, Runtime: -1}
	ac, _, okAC := find(hidAC)
	dis, _, okDis := find(hidDischarging)
	switch {
	case okAC:
		s.OnBattery = ac == 0
	case okDis:
		s.OnBattery = dis != 0
	default:
		return s, errors.New("UPS ไม่ตอบ")
	}
	below, _, _ := find(hidBelow)
	imminent, _, _ := find(hidShutdown)
	s.Low = below != 0 || imminent != 0
	if v, _, ok := find(hidRemaining); ok && v >= 0 {
		if v > 100 { // เป็นความจุ ไม่ใช่เปอร์เซ็นต์
			if full, _, ok := find(hidFull); ok && full >= v {
				v = v * 100 / full
			} else {
				v = -1
			}
		}
		s.Percent = int(v)
	}
	if v, f, ok := find(hidRuntime); ok && v > 0 && v < 1<<24 {
		s.Runtime = time.Duration(float64(v)*math.Pow10(f.exponent)) * time.Second
	}
	return s, nil
}

// ---- Megatec Q1 ----

type megatecUPS struct {
	usb *usbDev
}

func (m *megatecUPS) close() { m.usb.close() }

func (m *megatecUPS) read() (upsState, error) {
	b := make([]byte, 8)
	for range 32 { // ของค้างจากคำสั่งก่อน
		if n, err := m.usb.readInterrupt(0x81, b, 20*time.Millisecond); err != nil || n == 0 {
			break
		}
	}
	cmd := []byte("Q1\r\x00\x00\x00\x00\x00")
	if _, err := m.usb.control(0x21, 9, 0x200, uint16(m.usb.iface), cmd); err != nil {
		return upsState{}, err
	}
	var line []byte
	for len(line) < 256 {
		n, err := m.usb.readInterrupt(0x81, b, time.Second)
		if err != nil {
			return upsState{}, err
		}
		if line = append(line, b[:n]...); strings.ContainsRune(string(line), '\r') {
			break
		}
	}
	return parseQ1(string(line))
}

// parseQ1: (226.0 195.0 226.0 014 49.0 27.5 30.0 00001000 ช่องสุดท้ายคือสถานะ บิตแรก = ไฟดับ บิตที่สอง = แบตใกล้หมด
func parseQ1(s string) (upsState, error) {
	s, _, _ = strings.Cut(s, "\r")
	i := strings.LastIndexByte(s, '(')
	f := strings.Fields(strings.ReplaceAll(s[i+1:], "\x00", ""))
	if i < 0 || len(f) != 8 || len(f[7]) != 8 || strings.Trim(f[7], "01") != "" {
		return upsState{}, errors.New("UPS ตอบกลับไม่ถูกแบบ")
	}
	return upsState{OnBattery: f[7][0] == '1', Low: f[7][0] == '1' && f[7][1] == '1', Percent: -1, Runtime: -1}, nil
}
