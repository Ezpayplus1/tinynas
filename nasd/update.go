package main

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The USB drive has two slots, a and b. A new version goes into the unused one, then GRUB tries to boot it once.
// If nasd doesn't confirm in time the machine reboots, and GRUB goes back to the old slot by itself.
// An existing Linux uses the same steps. What differs is in hostupdate.go

const (
	updateMax    = 64 << 20
	pendingName  = "update.json"
	envName      = "grub/grubenv"
	envHeader    = "# GRUB Environment Block\n"
	trialSteady  = 10 * time.Second // must be fine for this long without a break before confirming
	spoolReserve = 24 << 20
)

var slotFiles = []string{"kernel", "tailscaled.gz"}

type SlotInfo struct {
	Name    string            `json:"name"`
	Arch    string            `json:"arch"`
	Version string            `json:"version"`
	Files   map[string]string `json:"files"` // name → SHA-256
	Sig     string            `json:"sig,omitempty"`
}

// pendingUpdate notes what worked before switching, so the new version can prove it still does
type pendingUpdate struct {
	Slot   string `json:"slot"`
	From   string `json:"from"`
	To     string `json:"to"`
	Pool   bool   `json:"pool"`
	SMB    bool   `json:"smb"`
	VPN    bool   `json:"vpn"`
	Reason string `json:"reason,omitempty"`
}

type Updater struct {
	mu     sync.Mutex
	slot   string
	trial  time.Duration // more than zero = this slot is on trial
	busy   bool
	notice string
}

func cmdlineValue(cmdline, key string) string {
	for _, f := range strings.Fields(cmdline) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return ""
}

func (u *Updater) init(cmdline string) {
	if hosted != nil {
		if u.slot = hosted.Slot; hosted.Trying {
			u.trial = hostTrial
		}
		return
	}
	u.slot = "a"
	if cmdlineValue(cmdline, "tinynas.slot") == "b" {
		u.slot = "b"
	}
	if n, err := strconv.Atoi(cmdlineValue(cmdline, "tinynas.trial")); err == nil && n > 0 {
		u.trial = time.Duration(n) * time.Second
	}
}

func (u *Updater) other() string {
	if u.slot == "b" {
		return "a"
	}
	return "b"
}

func (u *Updater) testing() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.trial > 0
}

func (u *Updater) setNotice(s string) {
	u.mu.Lock()
	u.notice = s
	u.mu.Unlock()
}

// grubEnv makes a 1024-byte file in GRUB's format. All values are in the first sector, so an overwrite never stops halfway
func grubEnv(slot, trial string) []byte {
	s := envHeader + "slot=" + slot + "\n"
	if trial != "" {
		s += "trial=" + trial + "\n"
	}
	return []byte(s + strings.Repeat("#", 1024-len(s)))
}

// setEnv overwrites in place without shrinking the file, because GRUB writes back to the file's old position
func setEnv(dir, slot, trial string) error {
	f, err := os.OpenFile(filepath.Join(dir, envName), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteAt(grubEnv(slot, trial), 0); err != nil {
		return err
	}
	return f.Sync()
}

var versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,31}$`)

func parseSlotInfo(b []byte) (s SlotInfo, err error) {
	name := "tinynas"
	if hosted != nil {
		name = runName
	}
	if json.Unmarshal(b, &s) != nil || s.Name != name {
		return s, errors.New("This is not a TinyNAS update file")
	}
	if s.Arch != "amd64" {
		return s, errors.New("This file is for a different kind of machine")
	}
	if !versionRe.MatchString(s.Version) || hosted == nil && len(s.Files) != len(slotFiles) {
		return s, errors.New("The update file is incomplete")
	}
	if hosted != nil {
		return s, nil
	}
	for _, n := range slotFiles {
		if h, err := hex.DecodeString(s.Files[n]); err != nil || len(h) != 32 {
			return s, errors.New("The update file is incomplete")
		}
	}
	return s, nil
}

func readSlot(dir string) (SlotInfo, error) {
	b, err := os.ReadFile(filepath.Join(dir, "info.json"))
	if err != nil {
		return SlotInfo{}, err
	}
	return parseSlotInfo(b)
}

// verifySlot reads the files from the drive itself, not from the cache just written
func verifySlot(dir string) (SlotInfo, error) {
	if hosted != nil {
		return verifyHostSlot(dir)
	}
	s, err := readSlot(dir)
	if err != nil {
		return s, err
	}
	for _, n := range slotFiles {
		f, err := os.Open(filepath.Join(dir, n))
		if err != nil {
			return s, err
		}
		syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, 4, 0, 0) // POSIX_FADV_DONTNEED
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return s, err
		}
		if hex.EncodeToString(h.Sum(nil)) != s.Files[n] {
			return s, fmt.Errorf("%s on the system drive is damaged", n)
		}
	}
	return s, nil
}

// spool unpacks an update into dir, which is in memory, and checks every file before returning
func spool(r io.Reader, dir string) (SlotInfo, error) {
	bad := errors.New("The update file is damaged or incomplete. Download it again and retry")
	t := tar.NewReader(io.LimitReader(r, updateMax))
	h, err := t.Next()
	if err != nil || h.Name != "info.json" || h.Size > 4096 {
		return SlotInfo{}, errors.New("This is not a TinyNAS update file (it should end in .update)")
	}
	b, err := io.ReadAll(t)
	if err != nil {
		return SlotInfo{}, bad
	}
	s, err := parseSlotInfo(b)
	if err != nil {
		return s, err
	}
	if _, err := checkSig(s.signedText(), s.Sig); err != nil {
		return s, err
	}
	for _, n := range slotFiles {
		h, err := t.Next()
		if err != nil || h.Name != n || h.Typeflag != tar.TypeReg {
			return s, bad
		}
		f, err := os.OpenFile(filepath.Join(dir, n), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return s, err
		}
		sum := sha256.New()
		_, err = io.Copy(io.MultiWriter(f, sum), t)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if errors.Is(err, syscall.ENOSPC) {
			return s, errors.New("Not enough memory to receive the update. Turn off VPN or reboot, then try again")
		}
		if err != nil || hex.EncodeToString(sum.Sum(nil)) != s.Files[n] {
			return s, bad
		}
	}
	return s, writeSync(filepath.Join(dir, "info.json"), b)
}

// slotSigned: does the version in this slot really come from the publisher. On Linux the signature covers the whole installer, so the result is noted when unpacking
func slotSigned(dir string) bool {
	if hosted != nil {
		b, err := os.ReadFile(filepath.Join(dir, signedMark))
		return err == nil && len(b) > 0
	}
	s, err := readSlot(dir)
	if err != nil {
		return false
	}
	ok, _ := checkSig(s.signedText(), s.Sig)
	return ok
}

// installSlot deletes info.json first and writes it back last, so a slot that wasn't finished is never booted
func installSlot(src, dst string, bulk func(func() error) error) error {
	if err := os.MkdirAll(dst, 0700); err != nil {
		return err
	}
	for _, n := range append([]string{"info.json"}, slotFiles...) {
		if err := os.Remove(filepath.Join(dst, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, n := range append(slotFiles[:len(slotFiles):len(slotFiles)], "info.json") {
		if err := copySlot(filepath.Join(src, n), filepath.Join(dst, n), bulk); err != nil {
			return err
		}
	}
	return nil
}

// copySlot reserves space for the whole file, then writes. The boot USB drive is mounted with sync, and if the file grew by itself FAT would write its table to the drive every 2 KB,
// turning one update into tens of thousands of writes, which takes minutes and wears out the drive for nothing
func copySlot(src, dst string, bulk func(func() error) error) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = bulk(func() error { return reserve(out, st.Size()) }); err == nil {
		_, err = io.CopyBuffer(struct{ io.Writer }{out}, struct{ io.Reader }{in}, make([]byte, 1<<20))
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// reserve takes space for a new empty file. The FAT table must be on the drive before the file name points at it, or a power cut in between makes the file point at free space
// and the kernel turns the drive read-only when that file is deleted. fsync on the file writes in the opposite order, so fsync the folder first,
// which on FAT writes the table of the whole partition (test/fatcut.py checks every moment the power can fail)
func reserve(f *os.File, size int64) error {
	const keepSize = 1 // FALLOC_FL_KEEP_SIZE
	if err := syscall.Fallocate(int(f.Fd()), keepSize, 0, size); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(f.Name()))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return err
	}
	return f.Sync()
}

// bootBulk turns off the boot drive's sync mode while reserving. Only call it inside withBootWritable
func bootBulk(f func() error) error {
	if err := syscall.Mount("", bootDir, "", syscall.MS_REMOUNT|bootFlags&^syscall.MS_SYNCHRONOUS, ""); err != nil {
		return err
	}
	err := f()
	if e := syscall.Mount("", bootDir, "", syscall.MS_REMOUNT|bootFlags, ""); err == nil {
		err = e
	}
	return err
}

func (a *App) receiveUpdate(r io.Reader, size int64) (string, error) {
	u := &a.updater
	u.mu.Lock()
	switch {
	case u.trial > 0:
		u.mu.Unlock()
		return "", errors.New("The current version is still on trial. Wait for it to be confirmed first")
	case u.busy:
		u.mu.Unlock()
		return "", errors.New("An update file is already being received")
	}
	u.busy = true
	u.mu.Unlock()
	defer func() { u.mu.Lock(); u.busy = false; u.mu.Unlock() }()

	if size <= 0 || size > updateMax {
		return "", errors.New("Wrong update file size")
	}
	if hosted != nil {
		return a.receiveRun(r)
	}
	if used, total := memory(); total-used < uint64(size)+spoolReserve {
		return "", errors.New("Not enough memory to receive the update. Turn off VPN or reboot, then try again")
	}
	tmp, err := os.MkdirTemp("/tmp", "update")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	s, err := spool(r, tmp)
	if err == nil {
		err = verifyBody(r)
	}
	if err != nil {
		return "", err
	}
	a.op.Lock()
	defer a.op.Unlock()
	dst := filepath.Join(slotRoot(), u.other())
	err = withBootWritable(func() error {
		if err := u.arm(""); err != nil {
			return err
		}
		return installSlot(tmp, dst, bootBulk)
	})
	if err != nil {
		return "", err
	}
	if _, err := verifySlot(dst); err != nil {
		return "", fmt.Errorf("What was read back doesn't match what was written. The system drive may be wearing out. The current version still works: %w", err)
	}
	u.setNotice("")
	return s.Version, nil
}

// switchSlot makes the next boot try the other slot, for updates and for going back. The caller must hold a.op
func (a *App) switchSlot() error {
	u := &a.updater
	if u.testing() {
		return errors.New("The current version is still on trial. Wait for it to be confirmed first")
	}
	_, state, mounted := a.pool.get()
	if state == "rebuilding" {
		return errors.New("Data is being copied to a new disk. Wait for it to finish first")
	}
	s, err := verifySlot(filepath.Join(slotRoot(), u.other()))
	if err != nil {
		return fmt.Errorf("The backup slot can't be used: %w", err)
	}
	p := pendingUpdate{Slot: u.other(), From: version, To: s.Version, Pool: mounted, SMB: a.smb.running(), VPN: a.vpn.status().State == "on"}
	b, _ := json.Marshal(p)
	return withBootWritable(func() error {
		pend := filepath.Join(bootDir, pendingName)
		if err := writeSync(pend, b); err != nil {
			return err
		}
		if err := u.arm(u.other()); err != nil {
			os.Remove(pend)
			return err
		}
		return nil
	})
}

func readPending() (p pendingUpdate, err error) {
	b, err := os.ReadFile(filepath.Join(bootDir, pendingName))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

// checkRollback runs on a normal boot: if the note is still there, the version that was tried never confirmed itself
func (a *App) checkRollback() {
	u := &a.updater
	if u.testing() {
		return
	}
	p, err := readPending()
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil && p.Slot != u.slot {
		if p.Reason == "" {
			p.Reason = "The machine stopped or rebooted before the version was confirmed"
		}
		msg := fmt.Sprintf("Version %s didn't work, so version %s is back (%s)", p.To, version, p.Reason)
		logf("version %s failed its trial, back on %s", p.To, version)
		u.setNotice(msg)
		a.notifier.event(Alert{Title: "Couldn't change version", Text: msg})
	}
	if err := withBootWritable(func() error { return os.Remove(filepath.Join(bootDir, pendingName)) }); err != nil {
		logf("%v", err)
	}
}

// trialProblem returns an empty text when everything that worked before works again
func (a *App) trialProblem() string {
	a.mu.RLock()
	fatal := a.fatal
	a.mu.RUnlock()
	if fatal != "" {
		return fatal
	}
	p, err := readPending()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "Can't read the update record"
	}
	if len(myIPs()) == 0 {
		return "No IP address from the network"
	}
	c := http.Client{Timeout: 5 * time.Second}
	r, err := c.Get("http://127.0.0.1" + webPort(httpPort(), 80) + "/api/state")
	if err != nil {
		return "The web page doesn't answer"
	}
	r.Body.Close()
	if _, _, mounted := a.pool.get(); p.Pool && !mounted {
		return "Can't open the storage"
	}
	if p.SMB {
		c, err := net.DialTimeout("tcp", "127.0.0.1:445", 2*time.Second)
		if err != nil {
			return "SMB didn't start"
		}
		c.Close()
	}
	if p.VPN && a.vpn.status().State != "on" {
		return "VPN didn't reconnect"
	}
	return ""
}

// watchTrial only runs on a trial boot and starts before everything else, so it can go back even if the rest hangs
func (a *App) watchTrial() {
	u := &a.updater
	limit := time.Now().Add(u.trial)
	var good time.Time
	problem := ""
	for ; time.Now().Before(limit); time.Sleep(2 * time.Second) {
		if p := a.trialProblem(); p != "" {
			problem, good = p, time.Time{}
			continue
		}
		if good.IsZero() {
			good = time.Now()
		}
		if time.Since(good) < trialSteady {
			continue
		}
		err := withBootWritable(func() error {
			if err := u.arm(""); err != nil {
				return err
			}
			os.Remove(filepath.Join(bootDir, pendingName))
			return nil
		})
		if err != nil {
			problem = err.Error()
			continue
		}
		u.mu.Lock()
		u.trial, u.notice = 0, "Now on version "+version+""
		u.mu.Unlock()
		logf("version %s confirmed", version)
		a.notifier.event(Alert{Title: "Version changed", Text: "TinyNAS is on version " + version + " and working normally"})
		return
	}
	logf("version %s did not become healthy, going back", version)
	if p, err := readPending(); err == nil {
		p.Reason = problem
		b, _ := json.Marshal(p)
		if err := saveBootFile(pendingName, b); err != nil {
			logf("%v", err)
		}
	}
	a.forceRestart()
}

// forceRestart waits at most a minute for a normal shutdown. A broken version may hang while shutting down
func (a *App) forceRestart() {
	time.AfterFunc(time.Minute, func() {
		if hosted != nil {
			os.Exit(exitAgain)
		}
		syscall.Sync()
		syscall.Reboot(syscall.LINUX_REBOOT_CMD_RESTART)
	})
	a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART)
}

func (u *Updater) status() map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	m := map[string]any{"trial": u.trial > 0, "busy": u.busy, "notice": u.notice, "ok": hosted == nil || hostUpdatable()}
	if s, err := readSlot(filepath.Join(slotRoot(), u.other())); err == nil && !u.busy {
		m["other"], m["signed"] = s.Version, slotSigned(filepath.Join(slotRoot(), u.other()))
	}
	return m
}

func (a *App) updateRoutes(m *http.ServeMux, post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	m.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		// this type makes browsers refuse to send it across websites, like the JSON of other commands
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			fail(w, "Wrong content type", http.StatusUnsupportedMediaType)
			return
		}
		if !a.authed(r) {
			deny(w)
			return
		}
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Minute)) // sending over VPN may be slow
		v, err := a.receiveUpdate(r.Body, r.ContentLength)
		if err != nil {
			drain(w, r)
		}
		reply(w, map[string]string{"version": v}, err)
	})
	post("update/switch", false, locked(func(q req) error {
		// on an existing Linux this program is root on the whole machine. Someone who only finds an open page must not be able to replace it
		// unsigned versions too, because nobody knows who made them
		if (hosted != nil || !slotSigned(filepath.Join(slotRoot(), a.updater.other()))) && !a.checkAdmin(q.Password) {
			return errors.New("Wrong password")
		}
		if err := a.switchSlot(); err != nil {
			return err
		}
		time.AfterFunc(500*time.Millisecond, func() { a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART) })
		return nil
	}))
}
