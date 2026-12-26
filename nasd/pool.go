package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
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
	busy     bool   // กำลังแปลง RAID หรือกระจายข้อมูล พูลยังใช้งานได้ตามปกติ
	note     string // ผลของงานนั้นถ้าไม่สำเร็จ
	closing  bool
	event    func(Alert) // แจ้งเหตุการณ์ครั้งเดียว

	hold *os.File // บน Linux ที่มีอยู่แล้ว: เปิดค้างไว้ คนในเครื่องจะได้ umount พูลใต้เราไม่ได้
	loop *os.File // พูลในไฟล์
	file string
}

type PoolStatus struct {
	State    string `json:"state"`
	Detail   string `json:"detail,omitempty"`
	Progress string `json:"progress,omitempty"`
	Raid     string `json:"raid"`    // แบบของข้อมูล เช่น raid1
	Spare    int    `json:"spare"`   // ดิสก์หายเพิ่มได้อีกกี่ลูกโดยข้อมูลยังครบ
	Fixable  bool   `json:"fixable"` // ดิสก์ขาดอยู่ แต่ใส่ลูกใหม่แล้วข้อมูลกลับมาครบ
	Busy     bool   `json:"busy"`
	Note     string `json:"note,omitempty"`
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
	s := PoolStatus{State: p.state, Detail: p.detail, Progress: p.progress, Busy: p.busy, Note: p.note}
	uuid, mounted := p.uuid, p.mounted
	p.mu.Unlock()
	if !mounted {
		return s
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(dataDir, &fs) == nil {
		s.Total, s.Free = fs.Blocks*uint64(fs.Bsize), fs.Bavail*uint64(fs.Bsize)
		if s.State == "ok" && fs.Flags&unix.ST_RDONLY != 0 {
			s.State, s.Detail = "readonly", "ระบบไฟล์พบปัญหาและหยุดเขียนเองเพื่อกันข้อมูลเสียหาย ไฟล์ยังอ่านได้ ลองรีบูต ถ้าเกิดซ้ำให้คัดลอกข้อมูลสำคัญออกแล้วตรวจดิสก์"
		}
	}
	devs, _ := filepath.Glob(filepath.Join(sysBtrfs, uuid, "devinfo", "*"))
	for _, d := range devs {
		s.Errors += sumErrors(sysStr(d, "error_stats"))
	}
	missing, _ := missingDevs(uuid)
	s.Raid, _, s.Spare = raidOf(uuid)
	if len(missing) > 0 {
		var text string
		spare := lostSpare(deviceUsage())
		s.Spare = max(0, spare-len(missing))
		if text, s.Fixable = missingText(len(missing), spare); s.State == "ok" || s.State == "readonly" {
			s.State, s.Detail = "degraded", text+" (หายระหว่างใช้งาน ให้รีบูตก่อนเปลี่ยนดิสก์)"
			s.Fixable = false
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

// open เปิดพูลเดิม รอดิสก์ที่หมุนช้าได้ถึง wait ถ้าดิสก์ขาดจะเปิดแบบอ่านอย่างเดียว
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
	flags, opts, state, detail := uintptr(poolFlags), "", "ok", ""
	if resuming {
		opts, state = "degraded", "rebuilding"
	} else if len(m) < want {
		flags |= syscall.MS_RDONLY
		opts, state = "degraded", "degraded"
	}
	mount := syscall.Mount
	if hosted != nil {
		mount = func(dev, _, _ string, flags uintptr, opts string) error { return hosted.mountPool(dev, flags, opts) }
	}
	if p.loop != nil {
		opts = strings.TrimPrefix(opts+",nodiscard", ",") // discard จะคืนเนื้อที่ที่จองไว้ให้เครื่อง
	}
	if err := mount(dev, dataDir, "btrfs", flags, opts); err != nil {
		p.set("error", "เปิดพูลไม่ได้: "+err.Error())
		return err
	}
	p.mu.Lock()
	p.mounted = true
	if hosted != nil {
		p.hold, _ = os.Open(dataDir)
	}
	p.mu.Unlock()
	if state == "degraded" {
		detail, _ = missingText(max(1, want-len(m)), lostSpare(deviceUsage()))
	}
	p.set(state, detail)
	if resuming {
		go p.rebuild("", "")
	} else if t, spread := raidTarget(); state == "ok" && (t != "" || strings.Contains(balanceStatus(), "Balance on")) {
		p.startBalance(t, spread)
	}
	return nil
}

func mkfsArgs(names []string, level string) ([]string, error) {
	l, err := pickLevel(level, len(names))
	if err != nil {
		return nil, err
	}
	a := []string{"-q", "-f", "-L", poolLabel, "-d", l.Name, "-m", l.meta(len(names))}
	if strings.HasPrefix(names[0], "loop") {
		a = append(a, "-K")
	}
	for _, n := range names {
		a = append(a, "/dev/"+n)
	}
	return a, nil
}

// wipe ล้างตารางพาร์ทิชันเดิมที่หัวและท้ายดิสก์ แล้วให้เคอร์เนลลืมพาร์ทิชันเก่า
// ถ้าเหลือไว้ Linux และ Windows จะยังเห็นพาร์ทิชันเก่าทับอยู่บนพูล และมีคนเผลอเปิดเขียนได้
// mkfs.btrfs ล้างให้เหมือนกัน แต่สั่ง TRIM ต่อทันที ศูนย์ที่ยังไม่ลงดิสก์จึงหายไป เหลือของเดิมในไดรฟ์ที่ไม่คืนศูนย์หลัง TRIM
func wipe(dev string) error {
	f, err := os.OpenFile(dev, os.O_RDWR|unix.O_EXCL, 0)
	if err != nil {
		return err
	}
	zero := make([]byte, 2<<20)
	end, err := f.Seek(0, io.SeekEnd)
	if err == nil {
		_, err = f.WriteAt(zero, 0)
	}
	if err == nil {
		_, err = f.WriteAt(zero, max(0, end-int64(len(zero))))
	}
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	for range 20 { // udev ของเครื่องอาจกำลังอ่านพาร์ทิชันเก่าอยู่
		if f, err = os.Open(dev); err != nil {
			return err
		}
		err = unix.IoctlSetInt(int(f.Fd()), unix.BLKRRPART, 0)
		f.Close()
		if err != syscall.EBUSY {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil { // ตารางบนดิสก์ถูกล้างแล้ว พาร์ทิชันเก่าจะหายไปเองเมื่อรีบูต
		logf("%s: rescan partitions: %v", dev, err)
	}
	return nil
}

// format ล้างดิสก์แล้วคืน UUID ของพูลใหม่
func format(names []string, level string) (string, error) {
	args, err := mkfsArgs(names, level)
	if err != nil {
		return "", err
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "loop") {
			if err := wipe("/dev/" + n); err != nil {
				return "", err
			}
		}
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

const poolFlags = syscall.MS_NOATIME | syscall.MS_NODEV | syscall.MS_NOSUID | syscall.MS_NOEXEC

// remount สลับพูลที่ดิสก์ขาดระหว่างอ่านอย่างเดียวกับเขียนได้ skip_balance: งานแปลงที่ค้างอยู่จะแย่งสิทธิ์กับการเปลี่ยนดิสก์
func (p *Pool) remount(extra uintptr) error {
	return syscall.Mount("", dataDir, "", syscall.MS_REMOUNT|poolFlags|extra, "degraded,skip_balance")
}

// replace คัดลอกข้อมูลจากลูกที่เหลือไปยังดิสก์ใหม่ ทำงานเบื้องหลัง
func (p *Pool) replace(name string) error {
	uuid, state, _ := p.get()
	if state != "degraded" {
		return errors.New("พูลไม่ได้อยู่ในสถานะที่ต้องเปลี่ยนดิสก์")
	}
	missing, _ := missingDevs(uuid)
	if len(missing) == 0 {
		return errors.New("หาลูกที่หายไปไม่พบ")
	}
	if _, ok := missingText(len(missing), lostSpare(deviceUsage())); !ok {
		return errors.New("ไม่มีสำเนาให้คัดลอกลงดิสก์ใหม่")
	}
	if err := p.remount(0); err != nil {
		return fmt.Errorf("เปิดเขียนพูลไม่ได้: %w", err)
	}
	if strings.Contains(balanceStatus(), "Balance on") { // แปลงต่อให้ครบหลังได้ดิสก์ใหม่
		if err := run(10*time.Minute, "/bin/btrfs", "balance", "cancel", dataDir); err != nil {
			return err
		}
	}
	if err := wipe("/dev/" + name); err != nil {
		return err
	}
	p.set("rebuilding", "")
	go p.rebuild(missing[0], "/dev/"+name)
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
	uuid, _, _ := p.get()
	if dev != "" { // ลูกใหม่อาจใหญ่กว่าลูกเดิม
		if err := run(time.Minute, "/bin/btrfs", "filesystem", "resize", missing+":max", dataDir); err != nil {
			logf("%v", err)
		}
	}
	left, total := missingDevs(uuid)
	if len(left) > 0 { // แบบสามสำเนาที่หายสองลูก: กลับไปอ่านอย่างเดียวจนกว่าจะครบ
		if err := p.remount(syscall.MS_RDONLY); err != nil {
			logf("%v", err)
		}
		text, _ := missingText(len(left), lostSpare(deviceUsage()))
		p.set("degraded", text)
		p.event(Alert{Title: "เปลี่ยนดิสก์แล้วหนึ่งลูก", Text: text, Urgent: true})
		return
	}
	// ข้อมูลที่เขียนระหว่างขาดดิสก์อาจมีสำเนาไม่ครบ แปลงกลับให้เหมือนส่วนที่เหลือ
	name, _, _ := raidOf(uuid)
	if t, _ := raidTarget(); t != "" { // ดิสก์พังระหว่างแปลง
		name = t
	}
	if i := findLevel(name); i >= 0 {
		err := run(72*time.Hour, "/bin/btrfs", balanceArgs(raidLevels[i], total, true)...)
		if p.isClosing() {
			return
		}
		if err != nil {
			fail(err)
			return
		}
	}
	unix.Removexattr(dataDir, targetAttr)
	p.set("ok", "")
	p.event(Alert{Title: "เปลี่ยนดิสก์เสร็จแล้ว", Text: "ข้อมูลกลับมามีสำเนาครบ (" + raidTitle(name) + ")"})
}

func (p *Pool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.mounted {
		return
	}
	p.closing = true
	if (p.busy || p.state == "rebuilding") && strings.Contains(balanceStatus(), "Balance on") { // พักงานแปลงไว้ คำสั่งที่รออยู่จะจบ พูลจึงถอดได้ เปิดครั้งหน้าเคอร์เนลทำต่อเอง
		if err := run(5*time.Minute, "/bin/btrfs", "balance", "pause", dataDir); err != nil {
			logf("%v", err)
		}
	}
	if hosted != nil {
		p.closeHosted()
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

// closeHosted: คนในเครื่องอาจเปิดไฟล์ค้างไว้ บริการต้องหยุดได้อยู่ดี พูลจะปิดจริงเมื่อเขาปิดไฟล์
func (p *Pool) closeHosted() {
	if p.hold != nil {
		unix.Syncfs(int(p.hold.Fd()))
		p.hold.Close()
		p.hold = nil
	}
	err := syscall.Unmount(dataDir, 0)
	for n := 0; err != nil && n < 20; n++ {
		time.Sleep(250 * time.Millisecond)
		err = syscall.Unmount(dataDir, 0)
	}
	if err != nil {
		logf("someone on this computer still uses %s, it will close when they are done", hostPool)
		syscall.Unmount(dataDir, unix.MNT_DETACH)
	}
	p.mounted = false
	p.detach()
}
