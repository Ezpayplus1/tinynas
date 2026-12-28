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

// A restore point is a read-only snapshot of the whole pool, outside every share, so it can't be seen or deleted over SMB
const (
	snapDir    = dataDir + "/.snapshots"
	snapLayout = "20060102T150405Z"
	keepHourly = 24
	keepDaily  = 30
	keepRecent = 24 // the latest ones are always kept, however often they are made
	keepAlways = 3  // the latest ones are not deleted even when space runs low
	browseMax  = 2000
)

type Snapshots struct {
	mu      sync.Mutex // one create or delete at a time
	lastGen string     // the data's generation after the last restore point, used to skip when nothing changed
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
	slices.SortFunc(out, func(a, b time.Time) int { return b.Compare(a) }) // newest first
	return
}

// expired picks restore points to delete. It counts points and doesn't compare with the current time,
// so a clock that is years off doesn't wipe them all. snaps must be sorted newest first
func expired(snaps []time.Time) (out []time.Time) {
	hours, days := map[string]bool{}, map[string]bool{}
	for i, t := range snaps {
		h, d := t.Format("2006010215"), t.Format("20060102")
		keep := i < keepRecent
		if hours[h] || len(hours) < keepHourly {
			hours[h] = true
			// keep the first of each hour: many made by hand later must not push out the one from before the accident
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
	for _, n := range nestedIn(dataDir) { // writing in a subvolume doesn't move the generation of its parent
		out, _ := output(30*time.Second, "/bin/btrfs", "subvolume", "show", dataDir+"/"+n)
		if m := genRe.FindStringSubmatch(out); m != nil {
			gen += " " + n + ":" + m[1]
		}
	}
	return gen
}

// create makes a restore point. force=false skips it when nothing changed since the last
func (s *Snapshots) create(now time.Time, force bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Year() < 2026 {
		return errors.New("The machine's clock is not set yet")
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

// takeSnapshot: a Btrfs snapshot doesn't include subvolumes inside, so shares with a limit are taken separately and put back in place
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
		return errors.New("A restore is running. Wait for it to finish first")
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
		return errors.New("This restore point can't be found")
	}
	return nil
}

func lowSpace(p PoolStatus) bool { return p.Total > 0 && p.Free*10 < p.Total }

// reclaim deletes the oldest restore point when space runs low, then waits for the space to really come back before deciding again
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

// ---- browsing and restoring ----

type SnapEntry struct {
	Name  string `json:"name"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
	State string `json:"state"` // same, changed, deleted
}

// cleanRel only accepts normal relative paths. "" is the whole share
func cleanRel(p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	if !filepath.IsLocal(p) || path.Clean(p) != p || strings.ContainsRune(p, 0) {
		return "", errors.New("Invalid path")
	}
	return p, nil
}

// openSnapShare opens a share's folder in a restore point. os.Root keeps it inside the folder even through symlinks
func openSnapShare(id, share string) (*os.Root, error) {
	if _, err := time.Parse(snapLayout, id); err != nil {
		return nil, errors.New("This restore point can't be found")
	}
	if err := checkShareName(share); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(snapDir + "/" + id + "/" + share)
	if err != nil {
		return nil, errors.New("This share didn't exist yet at the chosen restore point")
	}
	return r, nil
}

func browse(snap, live *os.Root, rel string) (out []SnapEntry, more bool, err error) {
	d, err := snap.Open(rel)
	if err != nil {
		return nil, false, errors.New("This folder can't be found")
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

// restoreName names a copy, within 255 bytes and without cutting a character in half
func restoreName(name, label string, dir bool, n int) string {
	ext := ""
	if !dir {
		if ext = path.Ext(name); len(ext) > 16 || ext == name {
			ext = ""
		}
	}
	suffix := " (restored " + label + ")"
	if n > 0 {
		suffix = " (restored " + label + " #" + strconv.Itoa(n+1) + ")"
	}
	base := strings.TrimSuffix(name, ext)
	for len(base)+len(suffix)+len(ext) > 255 {
		_, w := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-w]
	}
	return base + suffix + ext
}

// restoreTarget picks a destination where nothing exists, so nothing can be overwritten
func restoreTarget(live *os.Root, share, rel, label string, dir bool) (string, error) {
	if rel != "." {
		if _, err := live.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
			return rel, nil // it was deleted: put it back in place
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
	return "", errors.New("There are too many restored copies")
}

func (s *Snapshots) status() RestoreStatus {
	s.stMu.Lock()
	defer s.stMu.Unlock()
	return s.st
}

func (s *Snapshots) restore(id, share, rel, label string) error {
	if !labelRe.MatchString(label) {
		return errors.New("Invalid time label")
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
		return errors.New("This share's folder can't be found")
	}
	fi, err := snap.Lstat(rel)
	var target string
	if err == nil {
		target, err = restoreTarget(live, share, rel, label, fi.IsDir())
	}
	s.stMu.Lock()
	defer s.stMu.Unlock()
	if err == nil && s.st.Running {
		err = errors.New("Another item is being restored")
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

// stop cancels a restore before shutdown. Files already copied stay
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
			return errors.New("The original folder has been replaced by a file")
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
		return errors.New("Canceled")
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
			dst.Remove(to) // leave no half-written file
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
	// FICLONE: shares data blocks with the restore point, so it is instant and takes no extra space
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, out.Fd(), 0x40049409, in.Fd()); e != 0 {
		if _, err := io.Copy(out, in); err != nil {
			return err
		}
	}
	return copyMeta(in, out, fi)
}

// copyMeta copies the owner, times and xattrs (ksmbd keeps Windows file attributes in xattrs)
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
