package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const dataDir = "/data"

// Pool คือที่เก็บข้อมูล Btrfs หนึ่งชุด
type Pool struct {
	mu       sync.Mutex
	uuid     string
	mounted  bool
	state    string // none, opening, ok, degraded, rebuilding, missing, error
	detail   string
	progress string
	event    func(Alert) // แจ้งเหตุการณ์ครั้งเดียว
}

type PoolStatus struct {
	State    string `json:"state"`
	Detail   string `json:"detail,omitempty"`
	Progress string `json:"progress,omitempty"`
	Mirror   bool   `json:"mirror"`
	Errors   uint64 `json:"errors"`
	Total    uint64 `json:"total"`
	Free     uint64 `json:"free"`
}

func (p *Pool) set(state, detail string) {
	p.mu.Lock()
	p.state, p.detail, p.progress = state, detail, ""
	p.mu.Unlock()
}

func (p *Pool) get() (uuid, state string, mounted bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.uuid, p.state, p.mounted
}

func (p *Pool) status() PoolStatus {
	p.mu.Lock()
	s := PoolStatus{State: p.state, Detail: p.detail, Progress: p.progress}
	uuid, mounted := p.uuid, p.mounted
	p.mu.Unlock()
	if !mounted {
		return s
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(dataDir, &fs) == nil {
		s.Total, s.Free = fs.Blocks*uint64(fs.Bsize), fs.Bavail*uint64(fs.Bsize)
	}
	devs, _ := filepath.Glob("/sys/fs/btrfs/" + uuid + "/devinfo/*")
	s.Mirror = len(devs) > 1
	for _, d := range devs {
		s.Errors += sumErrors(sysStr(d, "error_stats"))
		if sysStr(d, "missing") == "1" && s.State == "ok" {
			s.State, s.Detail = "degraded", "ดิสก์หายไปหนึ่งลูกระหว่างใช้งาน"
		}
	}
	return s
}

func sumErrors(s string) (n uint64) {
	for _, line := range strings.Split(s, "\n") {
		var k string
		var v uint64
		fmt.Sscan(line, &k, &v)
		n += v
	}
	return
}

// members เลือกดิสก์ของพูล ถ้ามีลูกเก่าที่เคยถูกแทนไปแล้วกลับมา จะใช้ลูกที่ข้อมูลใหม่กว่า
func members(disks []Disk, uuid string) (m map[uint64]Disk, want int) {
	m = map[uint64]Disk{}
	var newest uint64
	for _, d := range disks {
		if d.super == nil || d.super.FSID != uuid {
			continue
		}
		if old, ok := m[d.super.DevID]; !ok || old.super.Generation < d.super.Generation {
			m[d.super.DevID] = d
		}
		if d.super.Generation >= newest {
			newest, want = d.super.Generation, int(d.super.NumDevices)
		}
	}
	return
}

func btrfsScan(dev string) error {
	f, err := os.OpenFile("/dev/btrfs-control", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var args [4096]byte
	copy(args[8:4095], dev)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x50009404, uintptr(unsafe.Pointer(&args))); e != 0 {
		return e
	}
	return nil
}

// open เปิดพูลเดิม รอดิสก์ที่หมุนช้าได้ถึง wait ถ้าดิสก์คู่ขาดไปหนึ่งลูกจะเปิดแบบอ่านอย่างเดียว
func (p *Pool) open(uuid string, wait time.Duration) error {
	p.mu.Lock()
	p.uuid = uuid
	p.mu.Unlock()
	p.set("opening", "")
	var m map[uint64]Disk
	var want int
	for end := time.Now().Add(wait); ; time.Sleep(time.Second) {
		m, want = members(listDisks("", ""), uuid)
		_, resuming := m[0]
		if real := len(m); real > 0 && (real >= want || resuming && real >= want-1) || time.Now().After(end) {
			break
		}
	}
	target, resuming := m[0] // devid 0 คือลูกใหม่ที่กำลังคัดลอกค้างอยู่ตอนไฟดับ
	delete(m, 0)
	if len(m) == 0 {
		p.set("missing", "ไม่พบดิสก์ของพูล ตรวจสายแล้วรีบูต")
		return errors.New("ไม่พบดิสก์ของพูล")
	}
	var dev string
	for _, d := range m {
		dev = "/dev/" + d.Name
		if err := btrfsScan(dev); err != nil {
			logf("scan %s: %v", dev, err)
		}
	}
	if resuming {
		btrfsScan("/dev/" + target.Name)
	}
	flags, opts, state, detail := uintptr(syscall.MS_NOATIME|syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC), "", "ok", ""
	if resuming {
		opts, state = "degraded", "rebuilding"
	} else if len(m) < want {
		flags |= syscall.MS_RDONLY
		opts, state = "degraded", "degraded"
		detail = "ดิสก์หายไปหนึ่งลูก เปิดแบบอ่านอย่างเดียวเพื่อกันข้อมูลเสียหาย"
	}
	if err := syscall.Mount(dev, dataDir, "btrfs", flags, opts); err != nil {
		p.set("error", "เปิดพูลไม่ได้: "+err.Error())
		return err
	}
	p.mu.Lock()
	p.mounted = true
	p.mu.Unlock()
	p.set(state, detail)
	if resuming {
		go p.rebuild("", "")
	}
	return nil
}

func mkfsArgs(names []string) ([]string, error) {
	a := []string{"-q", "-f", "-L", poolLabel}
	switch len(names) {
	case 1:
		a = append(a, "-d", "single", "-m", "dup")
	case 2:
		a = append(a, "-d", "raid1", "-m", "raid1")
	default:
		return nil, errors.New("เลือกได้ 1 ลูก หรือ 2 ลูกแบบสำเนาคู่")
	}
	for _, n := range names {
		a = append(a, "/dev/"+n)
	}
	return a, nil
}

// format ล้างดิสก์แล้วคืน UUID ของพูลใหม่
func format(names []string) (string, error) {
	args, err := mkfsArgs(names)
	if err != nil {
		return "", err
	}
	if err := run(5*time.Minute, "/bin/mkfs.btrfs", args...); err != nil {
		return "", err
	}
	s := parseSuper(readAt("/dev/"+names[0], superOffset, superSize))
	if s == nil {
		return "", errors.New("ฟอร์แมตแล้วแต่อ่าน superblock ไม่ได้")
	}
	return s.FSID, nil
}

func (p *Pool) remountRW() error {
	return syscall.Mount("", dataDir, "", syscall.MS_REMOUNT|syscall.MS_NOATIME|syscall.MS_NODEV|syscall.MS_NOSUID|syscall.MS_NOEXEC, "degraded")
}

// replace คัดลอกข้อมูลจากลูกที่เหลือไปยังดิสก์ใหม่ ทำงานเบื้องหลัง
func (p *Pool) replace(name string) error {
	uuid, state, _ := p.get()
	if state != "degraded" {
		return errors.New("พูลไม่ได้อยู่ในสถานะที่ต้องเปลี่ยนดิสก์")
	}
	missing := ""
	devs, _ := filepath.Glob("/sys/fs/btrfs/" + uuid + "/devinfo/*")
	for _, d := range devs {
		if sysStr(d, "missing") == "1" {
			missing = filepath.Base(d)
		}
	}
	if missing == "" {
		return errors.New("หาลูกที่หายไปไม่พบ")
	}
	if err := p.remountRW(); err != nil {
		return fmt.Errorf("เปิดเขียนพูลไม่ได้: %w", err)
	}
	p.set("rebuilding", "")
	go p.rebuild(missing, "/dev/"+name)
	return nil
}

var pctRe = regexp.MustCompile(`[0-9.]+%`)

func (p *Pool) rebuild(missing, dev string) {
	fail := func(err error) {
		logf("disk replacement: %v", err)
		p.set("degraded", "เปลี่ยนดิสก์ไม่สำเร็จ: "+err.Error())
		p.event(Alert{Title: "เปลี่ยนดิสก์ไม่สำเร็จ", Text: err.Error(), Urgent: true})
	}
	if dev != "" { // ไม่ใส่ -B: เคอร์เนลทำงานเอง เราเฝ้าดูความคืบหน้า
		if err := run(time.Minute, "/bin/btrfs", "replace", "start", "-f", missing, dev, dataDir); err != nil {
			fail(err)
			return
		}
	}
	for {
		out, err := exec.Command("/bin/btrfs", "replace", "status", "-1", dataDir).CombinedOutput()
		s := string(out)
		if err != nil {
			fail(errors.New(strings.TrimSpace(s)))
			return
		}
		if strings.Contains(s, "finished on") {
			break
		}
		if !strings.Contains(s, "% done") {
			fail(errors.New(strings.TrimSpace(s)))
			return
		}
		p.mu.Lock()
		p.progress = pctRe.FindString(s)
		p.mu.Unlock()
		time.Sleep(2 * time.Second)
	}
	// ข้อมูลที่เขียนระหว่างขาดดิสก์อาจมีสำเนาเดียว แปลงกลับให้ครบคู่
	if err := run(72*time.Hour, "/bin/btrfs", "balance", "start", "-dconvert=raid1,soft", "-mconvert=raid1,soft", dataDir); err != nil {
		fail(err)
		return
	}
	p.set("ok", "")
	p.event(Alert{Title: "เปลี่ยนดิสก์เสร็จแล้ว", Text: "ข้อมูลกลับมามีสองสำเนา"})
}

func (p *Pool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.mounted {
		return
	}
	syscall.Sync()
	for range 20 {
		if syscall.Unmount(dataDir, 0) == nil {
			p.mounted = false
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	logf("cannot unmount pool, remounting read-only")
	syscall.Mount("", dataDir, "", syscall.MS_REMOUNT|syscall.MS_RDONLY, "")
	syscall.Sync()
}
