package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

// จุดกู้คืนคือ snapshot อ่านอย่างเดียวของพูลทั้งก้อน อยู่นอกทุกแชร์ จึงมองไม่เห็นและลบไม่ได้ผ่าน SMB
const (
	snapDir    = dataDir + "/.snapshots"
	snapLayout = "20060102T150405Z"
	keepHourly = 24
	keepDaily  = 30
	keepRecent = 24 // จุดล่าสุดที่เก็บเสมอ ไม่ว่าจะสร้างถี่แค่ไหน
	keepAlways = 3  // จุดล่าสุดที่ไม่ลบแม้พื้นที่ใกล้เต็ม
	browseMax  = 2000
)

type Snapshots struct {
	mu      sync.Mutex // สร้าง/ลบทีละอย่าง
	lastGen string     // รุ่นของข้อมูลหลังสร้างจุดล่าสุด ใช้ข้ามเมื่อไม่มีอะไรเปลี่ยน
	stMu    sync.Mutex
	st      RestoreStatus
	cancel  chan struct{}
	wg      sync.WaitGroup
}

type RestoreStatus struct {
	Running bool   `json:"running"`
	Files   int    `json:"files"`
	Result  string `json:"result,omitempty"`
	Error   string `json:"error,omitempty"`
}

func listSnapshots() (out []time.Time) {
	ents, _ := os.ReadDir(snapDir)
	for _, e := range ents {
		if t, err := time.Parse(snapLayout, e.Name()); err == nil {
			out = append(out, t)
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int { return b.Compare(a) }) // ใหม่สุดก่อน
	return
}

// expired เลือกจุดที่ลบได้ โดยนับจุด ไม่เทียบกับเวลาปัจจุบัน
// นาฬิกาที่เพี้ยนไปหลายปีจึงไม่ทำให้จุดกู้คืนหายหมด   snaps ต้องเรียงใหม่สุดก่อน
func expired(snaps []time.Time) (out []time.Time) {
	hours, days := map[string]bool{}, map[string]bool{}
	for i, t := range snaps {
		h, d := t.Format("2006010215"), t.Format("20060102")
		keep := i < keepRecent
		if hours[h] || len(hours) < keepHourly {
			hours[h] = true
			// เก็บจุดแรกของชั่วโมง: จุดที่กดสร้างรัว ๆ ทีหลังต้องไม่เบียดจุดก่อนเกิดเรื่อง
			if i == len(snaps)-1 || snaps[i+1].Format("2006010215") != h {
				keep = true
			}
		}
		if !days[d] && len(days) < keepDaily {
			days[d], keep = true, true
		}
		if !keep {
			out = append(out, t)
		}
	}
	return
}

var genRe = regexp.MustCompile(`(?m)^\s*Generation:\s+(\d+)`)

func poolGeneration() string {
	syscall.Sync()
	out, err := output(30*time.Second, "/bin/btrfs", "subvolume", "show", dataDir)
	m := genRe.FindStringSubmatch(out)
	if err != nil || m == nil {
		return ""
	}
	gen := m[1]
	for _, n := range nestedIn(dataDir) { // การเขียนใน subvolume ไม่ขยับรุ่นของตัวแม่
		out, _ := output(30*time.Second, "/bin/btrfs", "subvolume", "show", dataDir+"/"+n)
		if m := genRe.FindStringSubmatch(out); m != nil {
			gen += " " + n + ":" + m[1]
		}
	}
	return gen
}

// create สร้างจุดกู้คืน force=false จะข้ามเมื่อไม่มีอะไรเปลี่ยนตั้งแต่จุดก่อน
func (s *Snapshots) create(now time.Time, force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Year() < 2026 {
		return errors.New("นาฬิกาของเครื่องยังไม่ตรง")
	}
	if g := poolGeneration(); !force && g != "" && g == s.lastGen {
		return nil
	}
	if err := os.MkdirAll(snapDir, 0700); err != nil {
		return err
	}
	if err := takeSnapshot(snapDir + "/" + now.UTC().Format(snapLayout)); err != nil {
		return err
	}
	s.lastGen = poolGeneration()
	for _, t := range expired(listSnapshots()) {
		if err := deleteSnapshot(t); err != nil {
			return err
		}
	}
	return nil
}

func btrfsSnapshot(args ...string) error {
	return run(2*time.Minute, "/bin/btrfs", append([]string{"subvolume", "snapshot"}, args...)...)
}

// takeSnapshot: snapshot ของ Btrfs ไม่รวม subvolume ข้างใน แชร์ที่จำกัดพื้นที่จึงถ่ายแยกแล้ววางซ้อนในที่เดิม
func takeSnapshot(to string) error {
	nested := nestedIn(dataDir)
	if len(nested) == 0 {
		return btrfsSnapshot("-r", dataDir, to)
	}
	tmp := snapDir + "/.new"
	if err := dropSnapshot(tmp); err != nil {
		return err
	}
	if err := btrfsSnapshot(dataDir, tmp); err != nil {
		return err
	}
	for _, n := range nested {
		if err := os.Remove(tmp + "/" + n); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := btrfsSnapshot("-r", dataDir+"/"+n, tmp+"/"+n); err != nil {
			return err
		}
	}
	if err := run(time.Minute, "/bin/btrfs", "property", "set", tmp, "ro", "true"); err != nil {
		return err
	}
	return os.Rename(tmp, to)
}

func dropSnapshot(p string) error {
	if nested := nestedIn(p); len(nested) > 0 {
		if err := run(time.Minute, "/bin/btrfs", "property", "set", "-f", p, "ro", "false"); err != nil {
			return err
		}
		for _, n := range nested {
			if err := delSubvol(p + "/" + n); err != nil {
				return err
			}
		}
	}
	return delSubvol(p)
}

func deleteSnapshot(t time.Time) error { return dropSnapshot(snapDir + "/" + t.Format(snapLayout)) }

func (s *Snapshots) remove(id string) error {
	if s.status().Running {
		return errors.New("กำลังกู้คืนอยู่ รอให้เสร็จก่อน")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range listSnapshots() {
		if id == "all" || t.Format(snapLayout) == id {
			if err := deleteSnapshot(t); err != nil {
				return err
			}
			if id != "all" {
				return nil
			}
		}
	}
	if id != "all" {
		return errors.New("ไม่พบจุดกู้คืนนี้")
	}
	return nil
}

func lowSpace(p PoolStatus) bool { return p.Total > 0 && p.Free*10 < p.Total }

// reclaim ลบจุดเก่าสุดหนึ่งจุดเมื่อพื้นที่ใกล้เต็ม แล้วรอให้พื้นที่คืนจริงก่อนตัดสินใจรอบต่อไป
func (s *Snapshots) reclaim(p PoolStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	snaps := listSnapshots()
	if !lowSpace(p) || len(snaps) <= keepAlways {
		return nil
	}
	if err := deleteSnapshot(snaps[len(snaps)-1]); err != nil {
		return err
	}
	return run(10*time.Minute, "/bin/btrfs", "subvolume", "sync", dataDir)
}

// ---- เปิดดูและกู้คืน ----

type SnapEntry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	State string `json:"state"` // same, changed, deleted
}

// cleanRel รับเฉพาะเส้นทางสัมพัทธ์ปกติ "" คือทั้งแชร์
func cleanRel(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if !filepath.IsLocal(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return "", errors.New("เส้นทางไม่ถูกต้อง")
	}
	return p, nil
}

// openSnapShare เปิดโฟลเดอร์แชร์ในจุดกู้คืน os.Root กันการหลุดออกนอกโฟลเดอร์แม้ผ่าน symlink
func openSnapShare(id, share string) (*os.Root, error) {
	if _, err := time.Parse(snapLayout, id); err != nil {
		return nil, errors.New("ไม่พบจุดกู้คืนนี้")
	}
	if err := checkShareName(share); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(snapDir + "/" + id + "/" + share)
	if err != nil {
		return nil, errors.New("แชร์นี้ยังไม่มีในจุดกู้คืนที่เลือก")
	}
	return r, nil
}

func browse(snap, live *os.Root, rel string) (out []SnapEntry, more bool, err error) {
	d, err := snap.Open(rel)
	if err != nil {
		return nil, false, errors.New("ไม่พบโฟลเดอร์นี้")
	}
	defer d.Close()
	ents, err := d.ReadDir(browseMax + 1)
	if err != nil && err != io.EOF {
		return nil, false, err
	}
	if more = len(ents) > browseMax; more {
		ents = ents[:browseMax]
	}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || !(fi.IsDir() || fi.Mode().IsRegular()) {
			continue
		}
		x := SnapEntry{Name: e.Name(), Dir: fi.IsDir(), Size: fi.Size(), MTime: fi.ModTime().Unix(), State: "deleted"}
		if live != nil {
			if now, err := live.Lstat(path.Join(rel, e.Name())); err == nil {
				x.State = "same"
				if now.IsDir() != fi.IsDir() || !fi.IsDir() && (now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime())) {
					x.State = "changed"
				}
			}
		}
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b SnapEntry) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, more, nil
}

var labelRe = regexp.MustCompile(`^[0-9][0-9 .-]{0,19}$`)

// restoreName ตั้งชื่อสำเนา โดยไม่ให้ยาวเกิน 255 ไบต์และไม่ตัดกลางตัวอักษร
func restoreName(name, label string, dir bool, n int) string {
	ext := ""
	if !dir {
		if ext = path.Ext(name); len(ext) > 16 || ext == name {
			ext = ""
		}
	}
	suffix := " (กู้คืน " + label + ")"
	if n > 0 {
		suffix = " (กู้คืน " + label + " #" + strconv.Itoa(n+1) + ")"
	}
	base := strings.TrimSuffix(name, ext)
	for len(base)+len(suffix)+len(ext) > 255 {
		_, w := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-w]
	}
	return base + suffix + ext
}

// restoreTarget เลือกปลายทางที่ยังไม่มีของอยู่ จึงไม่มีทางเขียนทับ
func restoreTarget(live *os.Root, share, rel, label string, dir bool) (string, error) {
	if rel != "." {
		if _, err := live.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
			return rel, nil // ถูกลบไปแล้ว: คืนที่เดิม
		}
	}
	parent, name := path.Dir(rel), path.Base(rel)
	if rel == "." {
		parent, name = ".", share
	}
	for n := range 100 {
		t := path.Join(parent, restoreName(name, label, dir, n))
		if _, err := live.Lstat(t); errors.Is(err, fs.ErrNotExist) {
			return t, nil
		}
	}
	return "", errors.New("มีสำเนาที่กู้คืนไว้มากเกินไป")
}

func (s *Snapshots) status() RestoreStatus {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	return s.st
}

func (s *Snapshots) restore(id, share, rel, label string) error {
	if !labelRe.MatchString(label) {
		return errors.New("ป้ายเวลาไม่ถูกต้อง")
	}
	rel, err := cleanRel(rel)
	if err != nil {
		return err
	}
	snap, err := openSnapShare(id, share)
	if err != nil {
		return err
	}
	live, err := openLive(share)
	if err != nil {
		snap.Close()
		return errors.New("ไม่พบโฟลเดอร์ของแชร์นี้")
	}
	fi, err := snap.Lstat(rel)
	var target string
	if err == nil {
		target, err = restoreTarget(live, share, rel, label, fi.IsDir())
	}
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if err == nil && s.st.Running {
		err = errors.New("กำลังกู้คืนรายการอื่นอยู่")
	}
	if err != nil {
		snap.Close()
		live.Close()
		return err
	}
	s.st = RestoreStatus{Running: true}
	s.cancel = make(chan struct{})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer snap.Close()
		defer live.Close()
		err := mkParents(live, path.Dir(target))
		if err == nil {
			err = s.copyTree(snap, live, rel, target, s.cancel)
		}
		syscall.Sync()
		s.stMu.Lock()
		defer s.stMu.Unlock()
		s.st.Running = false
		s.st.Result = share + "/" + target
		if err != nil {
			s.st.Error = err.Error()
		}
	}()
	return nil
}

// stop ยกเลิกการกู้คืนก่อนปิดเครื่อง ไฟล์ที่คัดลอกเสร็จแล้วยังอยู่
func (s *Snapshots) stop() {
	s.stMu.Lock()
	if s.st.Running && s.cancel != nil {
		close(s.cancel)
		s.cancel = nil
	}
	s.stMu.Unlock()
	s.wg.Wait()
}

func openLive(share string) (*os.Root, error) {
	if err := checkShareName(share); err != nil {
		return nil, err
	}
	return os.OpenRoot(dataDir + "/" + share)
}

func mkParents(r *os.Root, dir string) error {
	if dir == "." {
		return nil
	}
	if fi, err := r.Lstat(dir); err == nil {
		if !fi.IsDir() {
			return errors.New("โฟลเดอร์เดิมกลายเป็นไฟล์ไปแล้ว")
		}
		return nil
	}
	if err := mkParents(r, path.Dir(dir)); err != nil {
		return err
	}
	if err := r.Mkdir(dir, 0770); err != nil {
		return err
	}
	return r.Lchown(dir, nasID, nasID)
}

func (s *Snapshots) copyTree(src, dst *os.Root, from, to string, cancel <-chan struct{}) error {
	select {
	case <-cancel:
		return errors.New("ถูกยกเลิก")
	default:
	}
	in, err := src.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		if !fi.Mode().IsRegular() {
			return nil
		}
		if err := copyFile(in, fi, dst, to); err != nil {
			dst.Remove(to) // ไม่เหลือไฟล์ครึ่ง ๆ กลาง ๆ
			return fmt.Errorf("%s: %w", to, err)
		}
		s.stMu.Lock()
		s.st.Files++
		s.stMu.Unlock()
		return nil
	}
	if err := dst.Mkdir(to, 0770); err != nil {
		return err
	}
	for {
		ents, err := in.ReadDir(256)
		for _, e := range ents {
			if e.IsDir() || e.Type().IsRegular() {
				if err := s.copyTree(src, dst, path.Join(from, e.Name()), path.Join(to, e.Name()), cancel); err != nil {
					return err
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	out, err := dst.Open(to)
	if err != nil {
		return err
	}
	defer out.Close()
	return copyMeta(in, out, fi)
}

func copyFile(in *os.File, fi fs.FileInfo, dst *os.Root, to string) error {
	out, err := dst.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0660)
	if err != nil {
		return err
	}
	defer out.Close()
	// FICLONE: ใช้บล็อกข้อมูลร่วมกับจุดกู้คืน จึงเสร็จทันทีและไม่กินพื้นที่เพิ่ม
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), 0x40049409, in.Fd()); e != 0 {
		if _, err := io.Copy(out, in); err != nil {
			return err
		}
	}
	return copyMeta(in, out, fi)
}

// copyMeta คัดลอกเจ้าของ เวลา และ xattr (ksmbd เก็บคุณสมบัติไฟล์ของ Windows ไว้ใน xattr)
func copyMeta(in, out *os.File, fi fs.FileInfo) error {
	if err := out.Chown(nasID, nasID); err != nil {
		return err
	}
	ip, op := fmt.Sprintf("/proc/self/fd/%d", in.Fd()), fmt.Sprintf("/proc/self/fd/%d", out.Fd())
	names := make([]byte, 64<<10)
	if n, err := syscall.Listxattr(ip, names); err == nil {
		val := make([]byte, 64<<10)
		for _, x := range strings.Split(string(names[:n]), "\x00") {
			if !strings.HasPrefix(x, "user.") {
				continue
			}
			if m, err := syscall.Getxattr(ip, x, val); err == nil {
				if err := syscall.Setxattr(op, x, val[:m], 0); err != nil {
					return err
				}
			}
		}
	}
	ts := syscall.NsecToTimespec(fi.ModTime().UnixNano())
	tv := [2]syscall.Timespec{ts, ts}
	if _, _, e := syscall.Syscall6(syscall.SYS_UTIMENSAT, out.Fd(), 0, uintptr(unsafe.Pointer(&tv)), 0, 0, 0); e != 0 {
		return e
	}
	return nil
}
