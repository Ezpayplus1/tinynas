package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// ของเสริมที่เครื่องส่วนใหญ่ไม่ได้ใช้: โมดูลเคอร์เนล เฟิร์มแวร์ Wi-Fi และ wpa_supplicant
//
// ทั้งหมดเป็น tar.xz ก้อนเดียวบน USB ไม่อยู่ในแรม แตกเฉพาะไฟล์ที่ต้องใช้ตอนที่ต้องใช้ จึงไม่มีผลกับเครื่องที่ไม่มี Wi-Fi
// ก้อนนี้ต่อท้าย tailscaled.gz เพราะรุ่นก่อน 0.11 รับไฟล์อัปเดตที่มีแค่สองไฟล์ และตรวจ sha256 ของทั้งไฟล์ให้อยู่แล้ว
//
//	gzip(tailscaled) | tar.xz | ตำแหน่งที่ tar.xz เริ่ม (8 ไบต์) | extrasMagic

const extrasMagic = "TNASXTR1"

var extrasSHA string // ของ tar.xz ใส่ตอนบิลด์

type extraModule struct {
	Deps  []string `json:"deps,omitempty"`  // ทุกตัวที่ต้องโหลดก่อน เรียงแล้ว
	Alias []string `json:"alias,omitempty"` // อุปกรณ์ที่รองรับ
	After []string `json:"after,omitempty"` // ตัวช่วยที่โมดูลเรียกหาเองทีหลัง
}

type Extras struct {
	mu      sync.Mutex
	loading sync.Mutex
	archive string
	ready   bool
	checked bool
	modules map[string]extraModule
	fw      map[string]string // ชื่อที่ไดรเวอร์ขอ -> ไฟล์
}

// openExtras คืนส่วน tar.xz ในไฟล์
func openExtras(archive string) (*os.File, *io.SectionReader, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, nil, err
	}
	bad := func() (*os.File, *io.SectionReader, error) {
		f.Close()
		return nil, nil, errors.New("ไฟล์ใน USB ไม่มีของเสริม")
	}
	st, err := f.Stat()
	var end [16]byte
	if err != nil || st.Size() < 16 {
		return bad()
	}
	if _, err := f.ReadAt(end[:], st.Size()-16); err != nil || string(end[8:]) != extrasMagic {
		return bad()
	}
	at := int64(binary.LittleEndian.Uint64(end[:8]))
	if at <= 0 || at > st.Size()-16 {
		return bad()
	}
	return f, io.NewSectionReader(f, at, st.Size()-16-at), nil
}

// extract ส่งไฟล์ที่ต้องการให้ got ทีละไฟล์ หยุดเมื่อครบ คืนชื่อที่ไม่พบ
func (x *Extras) extract(want []string, got func(name string, r io.Reader) error) ([]string, error) {
	f, sec, err := openExtras(x.archive)
	if err != nil {
		return want, err
	}
	defer f.Close()
	if !x.checked {
		h := sha256.New()
		if _, err := io.Copy(h, sec); err != nil {
			return want, err
		}
		if hex.EncodeToString(h.Sum(nil)) != extrasSHA {
			return want, errors.New("ไฟล์ Wi-Fi บน USB เสียหรือไม่ตรงรุ่น เขียน USB ใหม่")
		}
		x.checked = true
	}
	sec.Seek(0, io.SeekStart)
	cmd := exec.Command("/bin/busybox", "xzcat")
	cmd.Stdin = sec
	out, err := cmd.StdoutPipe()
	if err != nil {
		return want, err
	}
	if err := cmd.Start(); err != nil {
		return want, err
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	left := slices.Clone(want)
	for t := tar.NewReader(out); len(left) > 0; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return left, err
		}
		i := slices.Index(left, h.Name)
		if i < 0 {
			continue
		}
		if err := got(h.Name, t); err != nil {
			return left, err
		}
		left = slices.Delete(left, i, i+1)
	}
	return left, nil
}

func (x *Extras) read(name string) ([]byte, error) {
	var b []byte
	left, err := x.extract([]string{name}, func(_ string, r io.Reader) (err error) { b, err = io.ReadAll(r); return })
	if err == nil && len(left) > 0 {
		err = fs.ErrNotExist
	}
	return b, err
}

func (x *Extras) open() error {
	if x.ready {
		return nil
	}
	b, err := x.read("index.json")
	if err != nil {
		return err
	}
	var i struct {
		Modules  map[string]extraModule `json:"modules"`
		Firmware map[string]string      `json:"firmware"`
	}
	if err := json.Unmarshal(b, &i); err != nil {
		return err
	}
	x.modules, x.fw, x.ready = i.Modules, i.Firmware, true
	return nil
}

func moduleLoaded(name string) bool {
	_, err := os.Stat("/sys/module/" + name)
	return err == nil
}

// order เรียงโมดูลที่ต้องโหลดจริงพร้อมตัวที่ต้องมาก่อน
func (x *Extras) order(names []string, loaded func(string) bool) (out []string) {
	var later []string
	var add func(string)
	add = func(n string) {
		if slices.Contains(out, n) || loaded(n) {
			return
		}
		for _, d := range x.modules[n].Deps {
			add(d)
		}
		out = append(out, n)
		later = append(later, x.modules[n].After...)
	}
	for _, n := range names {
		add(n)
	}
	for len(later) > 0 { // ตัวช่วยพึ่งตัวหลักอีกที จึงต่อท้ายหลังตัวหลักเข้าไปแล้ว
		n := later[0]
		later = later[1:]
		add(n)
	}
	return
}

// load โหลดโมดูลพร้อมทุกตัวที่ต้องมาก่อน ตัวที่โหลดแล้วถูกข้าม
func (x *Extras) load(names ...string) error {
	x.loading.Lock()
	defer x.loading.Unlock()
	order, files, err := x.files(names)
	if err != nil {
		return err
	}
	var errs error
	for _, n := range order { // ไม่ถือ x.mu: ไดรเวอร์บางตัวขอเฟิร์มแวร์ก่อนที่ InitModule จะคืน
		if err := unix.InitModule(files[n], ""); err != nil && !errors.Is(err, unix.EEXIST) {
			errs = errors.Join(errs, fmt.Errorf("โหลด %s: %w", n, err))
		}
		delete(files, n)
	}
	return errs
}

func (x *Extras) files(names []string) (order []string, files map[string][]byte, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if err := x.open(); err != nil {
		return nil, nil, err
	}
	if order = x.order(names, moduleLoaded); len(order) == 0 {
		return nil, nil, nil
	}
	want := make([]string, len(order))
	for i, n := range order {
		want[i] = "mod/" + n + ".ko"
	}
	files = map[string][]byte{}
	left, err := x.extract(want, func(n string, r io.Reader) (err error) {
		files[strings.TrimSuffix(path.Base(n), ".ko")], err = io.ReadAll(r)
		return
	})
	if err == nil && len(left) > 0 {
		err = fmt.Errorf("ไม่มีโมดูล %s", strings.Join(left, " "))
	}
	return order, files, err
}

// matching หาโมดูลที่รองรับอุปกรณ์ alias ของโมดูลเป็นรูปแบบเดียวกับ shell
func (x *Extras) matching(alias string) (out []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.open() != nil {
		return nil
	}
	for n, m := range x.modules {
		if slices.ContainsFunc(m.Alias, func(p string) bool { ok, _ := path.Match(p, alias); return ok }) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return
}

// ---- อุปกรณ์และเฟิร์มแวร์ ----

func parseUevent(b []byte) map[string]string {
	m := map[string]string{}
	for _, f := range bytes.Split(b, []byte{0}) {
		if k, v, ok := strings.Cut(string(f), "="); ok {
			m[k] = v
		}
	}
	return m
}

// firmware ส่งไฟล์ที่ไดรเวอร์ขอให้เคอร์เนล ถ้าไม่มีต้องบอกทันที ไม่เช่นนั้นไดรเวอร์จะรอหนึ่งนาที
func (x *Extras) firmware(dir, name string) {
	set := func(v string) error { return os.WriteFile(dir+"/loading", []byte(v), 0) }
	x.mu.Lock()
	err := x.open()
	if err == nil && x.fw[name] == "" {
		err = fs.ErrNotExist
	}
	var b []byte
	if err == nil {
		b, err = x.read("fw/" + x.fw[name])
	}
	x.mu.Unlock()
	if err == nil {
		if err = set("1"); err == nil {
			if err = os.WriteFile(dir+"/data", b, 0); err == nil {
				err = set("0")
			}
		}
	}
	if err != nil {
		set("-1")
		if !errors.Is(err, fs.ErrNotExist) {
			logf("firmware %s: %v", name, err)
		}
	}
}

// watchDevices โหลดไดรเวอร์ Wi-Fi ของอุปกรณ์ที่มีอยู่และที่เสียบเข้ามาทีหลัง และส่งเฟิร์มแวร์ตามที่ไดรเวอร์ขอ
func (x *Extras) watchDevices() {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.NETLINK_KOBJECT_UEVENT)
	if err == nil {
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, 1<<20)
		err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1})
	}
	if err != nil {
		logf("devices: %v", err)
		return
	}
	tried := map[string]bool{}
	found := make(chan string, 256)
	go func() { // แยกจากตัวอ่าน เพราะโหลดไดรเวอร์แล้วไดรเวอร์จะขอเฟิร์มแวร์กลับมาทันที
		for alias := range found {
			for _, m := range x.matching(alias) {
				if tried[m] {
					continue
				}
				tried[m] = true
				logf("loading driver %s", m)
				if err := x.load(m); err != nil {
					logf("driver %s: %v", m, err)
				}
			}
		}
	}()
	go func() {
		for _, pat := range []string{"/sys/bus/pci/devices/*/modalias", "/sys/bus/usb/devices/*/modalias"} {
			files, _ := filepath.Glob(pat)
			for _, f := range files {
				if _, err := os.Stat(filepath.Dir(f) + "/driver"); err != nil { // ที่มีแล้วใช้ไดรเวอร์ในเคอร์เนล
					found <- sysStr(f)
				}
			}
		}
	}()
	waiting, _ := filepath.Glob("/sys/class/firmware/*/loading")
	for _, f := range waiting {
		go x.firmware(filepath.Dir(f), strings.ReplaceAll(filepath.Base(filepath.Dir(f)), "!", "/"))
	}
	buf := make([]byte, 16<<10)
	for {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if errors.Is(err, unix.ENOBUFS) || errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			logf("devices: %v", err)
			return
		}
		if a, ok := from.(*unix.SockaddrNetlink); !ok || a.Pid != 0 { // ข้อความจากเคอร์เนลเท่านั้น
			continue
		}
		ev := parseUevent(buf[:n])
		switch {
		case ev["ACTION"] != "add":
		case ev["FIRMWARE"] != "":
			go x.firmware("/sys"+ev["DEVPATH"], ev["FIRMWARE"])
		case ev["MODALIAS"] != "" && (ev["SUBSYSTEM"] == "usb" || ev["SUBSYSTEM"] == "pci"):
			select {
			case found <- ev["MODALIAS"]:
			default:
			}
		}
	}
}
