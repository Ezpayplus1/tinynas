package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ---- ดิสก์ที่ Linux ในเครื่องใช้อยู่ ----

type mountLine struct{ dev, root, point, opts, fs, source string }

func parseMounts(info string) (out []mountLine) {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, l := range strings.Split(info, "\n") {
		a, b, ok := strings.Cut(l, " - ")
		x, y := strings.Fields(a), strings.Fields(b)
		if ok && len(x) >= 6 && len(y) >= 2 {
			out = append(out, mountLine{x[2], unescape.Replace(x[3]), unescape.Replace(x[4]), x[5], y[0], unescape.Replace(y[1])})
		}
	}
	return
}

func hostMounts() []mountLine {
	b, _ := os.ReadFile(hostProc + "/1/mountinfo")
	return parseMounts(string(b))
}

// diskOf คืนชื่อดิสก์ทั้งลูกของพาร์ทิชันหรือดิสก์
func diskOf(name string) string {
	p, err := filepath.EvalSymlinks("/sys/class/block/" + name)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(p + "/partition"); err == nil {
		p = filepath.Dir(p)
	}
	return filepath.Base(p)
}

// hostUses คืน ดิสก์ -> สิ่งที่เครื่องใช้ดิสก์นั้นทำ ดิสก์ในนี้ห้ามฟอร์แมตและไม่มีให้เลือก
func hostUses(poolUUID string) map[string][]string {
	uses := map[string][]string{}
	add := func(dev, why string) {
		if d := diskOf(dev); d != "" && !slices.Contains(uses[d], why) {
			uses[d] = append(uses[d], why)
		}
	}
	for _, m := range hostMounts() {
		if m.point == hostPool {
			continue
		}
		if !strings.HasPrefix(m.dev, "0:") {
			if p, err := os.Readlink("/sys/dev/block/" + m.dev); err == nil {
				add(filepath.Base(p), m.point)
			}
		} else if strings.HasPrefix(m.source, "/dev/") { // Btrfs ใช้เลขอุปกรณ์สมมุติ
			if p, err := filepath.EvalSymlinks(m.source); err == nil {
				add(filepath.Base(p), m.point)
			}
		}
	}
	for _, l := range strings.Split(sysStr("/proc/swaps"), "\n") {
		if f := strings.Fields(l); len(f) > 0 && strings.HasPrefix(f[0], "/dev/") {
			if p, err := filepath.EvalSymlinks(f[0]); err == nil {
				add(filepath.Base(p), "swap")
			}
		}
	}
	for _, g := range []string{"/sys/block/*/holders/*", "/sys/block/*/*/holders/*"} { // LVM, RAID, ดิสก์เข้ารหัส
		held, _ := filepath.Glob(g)
		for _, p := range held {
			by := filepath.Base(p)
			if n := sysStr("/sys/class/block", by, "dm/name"); n != "" {
				by = n
			}
			add(filepath.Base(filepath.Dir(filepath.Dir(p))), by)
		}
	}
	parts, _ := filepath.Glob("/sys/fs/btrfs/*/devices/*") // Btrfs หลายลูก: จุดเปิดบอกชื่อแค่ลูกเดียว
	for _, p := range parts {
		if fs := filepath.Base(filepath.Dir(filepath.Dir(p))); fs != poolUUID {
			add(filepath.Base(p), "Btrfs")
		}
	}
	return uses
}

// idle ยืนยันกับเคอร์เนลเป็นครั้งสุดท้ายก่อนล้างดิสก์ จับกรณีที่รายการข้างบนไม่รู้จัก เช่น ZFS
func idle(name string) error {
	f, err := os.OpenFile("/dev/"+name, os.O_RDONLY|unix.O_EXCL, 0)
	if errors.Is(err, syscall.EBUSY) {
		return fmt.Errorf("ดิสก์ %s มีโปรแกรมอื่นในเครื่องใช้อยู่", name)
	} else if err != nil {
		return err
	}
	return f.Close()
}

// ---- พูลในไฟล์ สำหรับเครื่องที่ไม่มีดิสก์ว่างทั้งลูก ----

// hostPlace คือที่ว่างในเครื่องที่วางไฟล์พูลได้
type hostPlace struct {
	Path string `json:"path"`
	Max  uint64 `json:"max"` // GB
}

const (
	poolFile = "pool.img"
	noCOW    = 0x00800000 // FS_NOCOW_FL
)

// keepFree คือที่ว่างที่ต้องเหลือให้เครื่องเอง
func keepFree(total uint64) uint64 { return max(5e9, total/20) }

func hostPlaces() []hostPlace {
	out, seen := []hostPlace{}, map[string]bool{}
	ms := hostMounts()
	home := "/"
	for _, m := range ms {
		if (hostConfig == m.point || strings.HasPrefix(hostConfig, strings.TrimSuffix(m.point, "/")+"/")) && len(m.point) > len(home) {
			home = m.point
		}
	}
	slices.SortStableFunc(ms, func(a, b mountLine) int { return len(a.point) - len(b.point) })
	for _, m := range ms {
		if !slices.Contains([]string{"ext4", "xfs", "btrfs"}, m.fs) || !slices.Contains(strings.Split(m.opts, ","), "rw") || seen[m.dev] ||
			slices.ContainsFunc([]string{hostPool, "/boot", "/snap", "/media", "/run", "/var/lib/docker"}, func(p string) bool { return m.point == p || strings.HasPrefix(m.point, p+"/") }) {
			continue
		}
		seen[m.dev] = true
		var s syscall.Statfs_t
		if syscall.Statfs(hostRoot+m.point, &s) != nil {
			continue
		}
		avail, keep := s.Bavail*uint64(s.Bsize), keepFree(s.Blocks*uint64(s.Bsize))
		if avail < keep+1e9 {
			continue
		}
		dir := filepath.Join(m.point, "tinynas")
		if m.point == home {
			dir = hostConfig
		}
		out = append(out, hostPlace{filepath.Join(dir, poolFile), (avail - keep) / 1e9})
	}
	return out
}

// useFile สร้างหรือขยายพูลในไฟล์ จองเนื้อที่จริงทันที เพื่อไม่ให้ NAS เจอดิสก์เต็มกลางทางเพราะเครื่องใช้ไปก่อน
func (a *App) useFile(path string, gb uint64) error {
	c, size := a.config(), int64(gb)*1e9/4096*4096
	_, state, up := a.pool.get()
	if up && (c.File == "" || state != "ok") {
		return errors.New("มีพูลใช้งานอยู่แล้ว")
	}
	places := hostPlaces()
	if up {
		return a.growFile(c.File, size, places)
	}
	i := slices.IndexFunc(places, func(p hostPlace) bool { return p.Path == path })
	if i < 0 {
		return errors.New("เลือกที่วางไฟล์")
	}
	if gb < 1 || gb > places[i].Max {
		return fmt.Errorf("เลือกขนาดได้ตั้งแต่ 1 ถึง %d GB", places[i].Max)
	}
	full := hostRoot + path
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("มีไฟล์ %s อยู่แล้ว ถ้าไม่ใช้แล้วให้ลบก่อน", path)
	} else if err != nil {
		return err
	}
	undo := func(err error) error { os.Remove(full); return err }
	if flags, e := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS); e == nil { // บน Btrfs ซ้อนกัน ไม่ต้องทำสำเนาทุกครั้งที่เขียน
		unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, flags|noCOW)
	}
	err = errors.Join(syscall.Fallocate(int(f.Fd()), 0, 0, size), f.Sync(), f.Close())
	if err != nil {
		return undo(fmt.Errorf("จองพื้นที่ไม่ได้: %w", friendly(err)))
	}
	dev, err := a.pool.attach(path)
	if err != nil {
		return undo(err)
	}
	uuid, err := format([]string{dev}, "")
	if err != nil {
		a.pool.detach()
		return undo(err)
	}
	if err := a.pool.open(uuid, 5*time.Second); err != nil {
		a.pool.detach()
		return undo(err)
	}
	return a.update(true, func(c *Config) error { c.Pool, c.File = uuid, path; return nil })
}

func (a *App) growFile(path string, size int64, places []hostPlace) error {
	fi, err := os.Stat(hostRoot + path)
	if err != nil {
		return err
	}
	if size <= fi.Size() {
		return errors.New("ขนาดใหม่ต้องใหญ่กว่าเดิม ย่อขนาดไม่ได้")
	}
	var room uint64
	for _, p := range places {
		if p.Path == path {
			room = p.Max*1e9 + 4096 // ขนาดไฟล์ปัดลงเป็นเท่าของ 4096
		}
	}
	if uint64(size-fi.Size()) > room {
		return fmt.Errorf("ขยายได้ถึง %d GB", (uint64(fi.Size())+room)/1e9)
	}
	f, err := os.OpenFile(hostRoot+path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := errors.Join(syscall.Fallocate(int(f.Fd()), 0, 0, size), f.Sync()); err != nil {
		return fmt.Errorf("จองพื้นที่ไม่ได้: %w", friendly(err))
	}
	if err := unix.IoctlSetInt(int(a.pool.loop.Fd()), unix.LOOP_SET_CAPACITY, 0); err != nil {
		return err
	}
	return run(time.Minute, "/bin/btrfs", "filesystem", "resize", "max", dataDir)
}

// attach ทำให้ไฟล์กลายเป็นดิสก์ คืนชื่อ เช่น loop3 เคอร์เนลถอดให้เองเมื่อไม่มีใครใช้แล้ว
func (p *Pool) attach(path string) (string, error) {
	if p.loop != nil {
		return filepath.Base(p.loop.Name()), nil
	}
	f, err := os.OpenFile(hostRoot+path, os.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		return "", err
	}
	set := func(l *os.File) (string, error) {
		p.loop, p.file = l, path
		n := filepath.Base(l.Name())
		loopPool.Store(&n)
		return n, nil
	}
	// ยังค้างจากครั้งก่อน เช่นมีคนเปิดโฟลเดอร์ไว้ ใช้ตัวเดิม ห้ามต่อไฟล์เดียวกันสองครั้ง
	old, _ := filepath.Glob("/sys/block/loop*/loop")
	for _, d := range old {
		l, err := os.OpenFile("/dev/"+filepath.Base(filepath.Dir(d)), os.O_RDWR|unix.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		if i, err := unix.IoctlLoopGetStatus64(int(l.Fd())); err == nil && i.Device == st.Dev && i.Inode == st.Ino {
			return set(l)
		}
		l.Close()
	}
	ctl, err := os.OpenFile("/dev/loop-control", os.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	defer ctl.Close()
	for range 20 {
		n, err := unix.IoctlRetInt(int(ctl.Fd()), unix.LOOP_CTL_GET_FREE)
		if err != nil {
			return "", err
		}
		var l *os.File
		for range 20 { // รอ udev สร้างไฟล์อุปกรณ์
			if l, err = os.OpenFile(fmt.Sprintf("/dev/loop%d", n), os.O_RDWR|unix.O_CLOEXEC, 0); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			return "", err
		}
		c := unix.LoopConfig{Fd: uint32(f.Fd()), Size: 4096}
		c.Info.Flags = unix.LO_FLAGS_AUTOCLEAR | unix.LO_FLAGS_DIRECT_IO
		copy(c.Info.File_name[:63], path)
		if err = unix.IoctlLoopConfigure(int(l.Fd()), &c); err == nil {
			return set(l)
		}
		l.Close()
		if !errors.Is(err, syscall.EBUSY) { // EBUSY: โปรแกรมอื่นได้ตัวนี้ไปก่อน
			return "", err
		}
	}
	return "", errors.New("ไม่มี loop device ว่าง")
}

func (p *Pool) detach() {
	if p.loop != nil {
		loopPool.Store(nil)
		p.loop.Close()
		p.loop, p.file = nil, ""
	}
}
