package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Limits the space of a share with Btrfs qgroups. The kernel enforces it, so it covers every way to write: SMB, the web page and plugins.
// A qgroup counts a subvolume, so a share with a limit must be one. Other shares stay normal folders.
// If no share has a limit, qgroups are off for the whole pool and nobody pays for their slowness

const (
	shareNew     = dataDir + "/.share-new"
	shareOldPre  = ".share-old-"
	shareTrash   = ".tinynas-old-"
	minLimit     = 64 << 20
	subvolRootID = 256 // inode number of the root of every subvolume
)

type Quota struct {
	mu     sync.Mutex
	sweep  bool
	cancel chan struct{}
	wg     sync.WaitGroup
}

func isSubvol(p string) bool {
	var st, up unix.Stat_t
	return unix.Lstat(p, &st) == nil && unix.Lstat(filepath.Dir(p), &up) == nil &&
		st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Ino == subvolRootID && st.Dev != up.Dev
}

// nestedIn returns the subvolumes in this folder that are shares. The system's own start with a dot
func nestedIn(dir string) (out []string) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() && e.Name()[0] != '.' && isSubvol(filepath.Join(dir, e.Name())) {
			out = append(out, e.Name())
		}
	}
	return
}

func subvolID(p string) (uint64, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var args [4096]byte // struct btrfs_ioctl_ino_lookup_args
	binary.LittleEndian.PutUint64(args[8:], subvolRootID)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0xD0009412, uintptr(unsafe.Pointer(&args))); e != 0 {
		return 0, e
	}
	return binary.LittleEndian.Uint64(args[:]), nil
}

func qgroupDir(uuid string) string { return filepath.Join(sysBtrfs, uuid, "qgroups") }

func qgroupsOn(uuid string) bool { return sysStr(qgroupDir(uuid), "enabled") == "1" }

type shareSpace struct {
	Used, Limit uint64
}

// space returns the space a share uses and the limit really in force. ok=false is a share without a limit
func (p *Pool) space(share string) (s shareSpace, ok bool) {
	uuid, _, mounted := p.get()
	if !mounted || !qgroupsOn(uuid) || !isSubvol(filepath.Join(dataDir, share)) {
		return s, false
	}
	id, err := subvolID(filepath.Join(dataDir, share))
	if err != nil {
		return s, false
	}
	d := filepath.Join(qgroupDir(uuid), "0_"+strconv.FormatUint(id, 10))
	s.Used, _ = strconv.ParseUint(sysStr(d, "referenced"), 10, 64)
	s.Limit, _ = strconv.ParseUint(sysStr(d, "max_referenced"), 10, 64)
	return s, s.Limit > 0
}

// room is the free space for a share, from both the pool and the limit
func (p *Pool) room(share string) uint64 {
	free := p.status().Free
	if s, ok := p.space(share); ok {
		free = min(free, s.Limit-min(s.Used, s.Limit))
	}
	return free
}

// freshRoom lets Btrfs count what was just deleted. The numbers can be half a minute late, so use it when deciding whether to accept a file
func (p *Pool) freshRoom(share string) uint64 {
	if _, ok := p.space(share); ok {
		if f, err := os.Open(dataDir); err == nil {
			unix.Syncfs(int(f.Fd()))
			f.Close()
		}
	}
	return p.room(share)
}

// ---- turning a share into a subvolume ----

func delSubvol(p string) error {
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return run(2*time.Minute, "/bin/btrfs", "subvolume", "delete", p)
}

// convertShare turns a share's folder into a subvolume without copying data. Nobody may be using the share.
//
// It snapshots the whole pool, moves the share's contents up to the root, then swaps names with the old one. Every step is a rename,
// so it takes the same time no matter how many files there are. Owners, times, xattrs, links and old restore points all remain.
// What came along from other shares is in a folder only the system can open, and is deleted later in the background
func convertShare(name string) error {
	live := filepath.Join(dataDir, name)
	if err := delSubvol(shareNew); err != nil {
		return err
	}
	if err := run(2*time.Minute, "/bin/btrfs", "subvolume", "snapshot", dataDir, shareNew); err != nil {
		return err
	}
	trash := filepath.Join(shareNew, shareTrash+strings.ToLower(rand.Text()[:8]))
	if err := errors.Join(os.Mkdir(trash, 0700), os.Chmod(trash, 0700)); err != nil {
		return err
	}
	mine := filepath.Join(trash, "share")
	if err := os.Rename(filepath.Join(shareNew, name), mine); err != nil {
		return err
	}
	ents, err := os.ReadDir(shareNew)
	if err != nil {
		return err
	}
	for i, e := range ents {
		p := filepath.Join(shareNew, e.Name())
		if p == trash || os.Remove(p) == nil { // former subvolumes remain as empty folders that can't be renamed
			continue
		}
		if err := os.Rename(p, filepath.Join(trash, strconv.Itoa(i))); err != nil {
			return err
		}
	}
	d, err := os.Open(mine)
	if err != nil {
		return err
	}
	defer d.Close()
	fi, err := d.Stat()
	if err != nil {
		return err
	}
	for {
		names, _ := d.Readdirnames(1024)
		if len(names) == 0 {
			break
		}
		for _, n := range names {
			if err := os.Rename(filepath.Join(mine, n), filepath.Join(shareNew, n)); err != nil {
				return err
			}
		}
	}
	if left, err := os.ReadDir(mine); err != nil || len(left) > 0 {
		return fmt.Errorf("Not all files in the share could be moved (%v)", err)
	}
	root, err := os.Open(shareNew)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := errors.Join(root.Chmod(fi.Mode().Perm()), copyMeta(d, root, fi)); err != nil {
		return err
	}
	old := filepath.Join(dataDir, shareOldPre+name)
	if err := os.Rename(live, old); err != nil {
		return err
	}
	if err := os.Rename(shareNew, live); err != nil {
		return errors.Join(err, os.Rename(old, live))
	}
	unix.Syncfs(int(root.Fd()))
	return nil
}

// recoverShares: the power failed while swapping names
func recoverShares() {
	olds, _ := filepath.Glob(filepath.Join(dataDir, shareOldPre+"*"))
	for _, o := range olds {
		live := filepath.Join(dataDir, strings.TrimPrefix(filepath.Base(o), shareOldPre))
		if _, err := os.Lstat(live); errors.Is(err, fs.ErrNotExist) {
			if err := os.Rename(o, live); err != nil {
				logf("%v", err)
			}
		}
	}
}

// trashIn returns what must be deleted in this share. Others can make a folder with such a name, so check that root owns it
func trashIn(share string) (out []string) {
	l, _ := filepath.Glob(filepath.Join(dataDir, share, shareTrash+"*"))
	for _, p := range l {
		var st unix.Stat_t
		if unix.Lstat(p, &st) == nil && st.Uid == 0 && st.Mode&unix.S_IFMT == unix.S_IFDIR {
			out = append(out, p)
		}
	}
	return
}

// removeSlowly deletes a whole folder. It can stop halfway and doesn't follow symlinks
func removeSlowly(p string, cancel <-chan struct{}) error {
	select {
	case <-cancel:
		return errors.New("canceled")
	default:
	}
	err := os.Remove(p)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	fi, serr := os.Lstat(p)
	if serr != nil || !fi.IsDir() {
		return err
	}
	for {
		d, err := os.Open(p)
		if err != nil {
			return err
		}
		names, _ := d.Readdirnames(1024)
		d.Close()
		if len(names) == 0 {
			return os.Remove(p)
		}
		for _, n := range names {
			if err := removeSlowly(filepath.Join(p, n), cancel); err != nil {
				return err
			}
		}
	}
}

// ---- applying the settings ----

// freezeFiles stops everyone who uses files through the NAS for a moment, then calls f
func (a *App) freezeFiles(f func() error) error {
	if a.snaps.status().Running {
		return errors.New("Files are being restored. Wait for it to finish first")
	}
	a.smb.stop()
	a.plugins.pause()
	for end := time.Now().Add(20 * time.Second); !a.files.TryLock(); time.Sleep(100 * time.Millisecond) {
		if a.transfers.kick(); time.Now().After(end) {
			return errors.New("Someone is sending a file. Try again")
		}
	}
	defer a.files.Unlock()
	a.snaps.mu.Lock()
	defer a.snaps.mu.Unlock()
	return f()
}

// makeShares makes folders for new shares and converts shares that just got a limit. The caller must hold a.op
func (a *App) makeShares(c Config) error {
	recoverShares()
	_, state, _ := a.pool.get()
	var convert []string
	for _, s := range c.Shares {
		p := filepath.Join(dataDir, s.Name)
		_, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) && s.Limit > 0 {
			err = run(time.Minute, "/bin/btrfs", "subvolume", "create", p)
		} else if errors.Is(err, fs.ErrNotExist) {
			err = os.Mkdir(p, 0770)
		} else {
			if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
				logf("share %s is not a directory", s.Name)
			} else if s.Limit > 0 && state == "ok" && !isSubvol(p) {
				convert = append(convert, s.Name)
			}
			continue
		}
		if errors.Is(err, syscall.EROFS) {
			continue
		}
		if err := errors.Join(err, os.Chmod(p, 0770), os.Chown(p, nasID, nasID)); err != nil {
			return err
		}
	}
	if len(convert) == 0 {
		return nil
	}
	return a.freezeFiles(func() error {
		for _, n := range convert {
			if err := convertShare(n); err != nil {
				delSubvol(shareNew)
				return fmt.Errorf("Couldn't prepare the share “%s”. The old files are all still there: %w", n, err)
			}
			logf("share %s can now have a size limit", n)
		}
		return nil
	})
}

// applyLimits makes the kernel's limits match the settings. It can always be called again
func (a *App) applyLimits(c Config) error {
	uuid, state, _ := a.pool.get()
	if state != "ok" {
		return nil
	}
	want := false
	for _, s := range c.Shares {
		want = want || s.Limit > 0
	}
	if !want {
		if qgroupsOn(uuid) {
			return run(time.Minute, "/bin/btrfs", "quota", "disable", dataDir)
		}
		return nil
	}
	if !qgroupsOn(uuid) {
		if err := run(time.Minute, "/bin/btrfs", "quota", "enable", dataDir); err != nil {
			return err
		}
	}
	for _, s := range c.Shares {
		p := filepath.Join(dataDir, s.Name)
		if !isSubvol(p) {
			continue
		}
		limit := s.Limit
		if len(trashIn(s.Name)) > 0 { // what isn't deleted yet counts too
			limit = 0
		}
		id, err := subvolID(p)
		if err != nil {
			return err
		}
		cur, _ := strconv.ParseUint(sysStr(qgroupDir(uuid), "0_"+strconv.FormatUint(id, 10), "max_referenced"), 10, 64)
		if cur == limit {
			continue
		}
		v := "none"
		if limit > 0 {
			v = strconv.FormatUint(limit, 10)
		}
		if err := run(time.Minute, "/bin/btrfs", "qgroup", "limit", v, "0/"+strconv.FormatUint(id, 10), dataDir); err != nil {
			return err
		}
	}
	return nil
}

// tidyShares deletes what the conversion left, in the background, and then starts enforcing the limit
func (a *App) tidyShares() {
	q := &a.quota
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, state, _ := a.pool.get(); q.sweep || state != "ok" || a.closing.Load() {
		return
	}
	var junk []string
	for _, s := range nestedIn(dataDir) {
		junk = append(junk, trashIn(s)...)
	}
	olds, _ := filepath.Glob(filepath.Join(dataDir, shareOldPre+"*"))
	if junk = append(junk, olds...); len(junk) == 0 {
		return
	}
	q.sweep, q.cancel = true, make(chan struct{})
	cancel := q.cancel
	q.wg.Add(1)
	go func() {
		var err error
		for _, p := range junk {
			err = errors.Join(err, removeSlowly(p, cancel))
		}
		q.mu.Lock()
		q.sweep = false
		q.mu.Unlock()
		q.wg.Done() // before waiting for a.op, which never becomes free while shutting down
		if err != nil {
			logf("cleaning up after share conversion: %v", err)
			return
		}
		a.op.Lock()
		defer a.op.Unlock()
		if err := a.applyLimits(a.config()); err != nil {
			logf("share limits: %v", err)
		}
	}()
}

func (q *Quota) stop() {
	q.mu.Lock()
	if q.sweep && q.cancel != nil {
		close(q.cancel)
		q.cancel = nil
	}
	q.mu.Unlock()
	q.wg.Wait()
}

// careQuota counts again when the kernel says the numbers are no longer exact, which happens after deleting big restore points
func (a *App) careQuota() {
	uuid, _, _ := a.pool.get()
	if !qgroupsOn(uuid) {
		return
	}
	if sysStr(qgroupDir(uuid), "inconsistent") == "1" {
		run(time.Minute, "/bin/btrfs", "quota", "rescan", dataDir) // already counting also returns an error
	}
}

func (a *App) shareAlerts() (out []Alert) {
	for _, s := range a.config().Shares {
		if sp, ok := a.pool.space(s.Name); ok && sp.Used*20 >= sp.Limit*19 {
			out = append(out, Alert{Key: "share/" + s.Name, Title: "A share is almost full", Text: fmt.Sprintf("“%s” uses more than 95%% of its %.1f GB limit", s.Name, float64(sp.Limit)/1e9)})
		}
	}
	return
}
