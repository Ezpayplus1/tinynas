package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Updates and going back from the web page on an existing Linux. The steps are the same as on USB (update.go), only the place differs
//
//	/opt/tinynas/a, b      the two slots
//	/opt/tinynas/app       link to the slot in use
//	/opt/tinynas/guard.sh  does the job of GRUB, see build/linux/guard.sh

const (
	hostApp    = "/opt/tinynas"
	hostUnit   = "/etc/systemd/system/tinynas.service"
	hostUdev   = "/etc/udev/rules.d/61-tinynas.rules"
	trialFile  = "trial"
	tryingFile = "trying"
	signedMark = "signed"
	hostTrial  = 5 * time.Minute
	runName    = "tinynas-linux" // name in the installer and in info.json
	runMax     = 512 << 20       // after unpacking
)

// slotRoot is where the two slots are
func slotRoot() string {
	if hosted != nil {
		return hostRoot + hostApp
	}
	return bootDir
}

// arm makes the next start try this slot. An empty slot = confirm the one in use
func (u *Updater) arm(trial string) error {
	if hosted == nil {
		return setEnv(bootDir, u.slot, trial)
	}
	dir := slotRoot()
	for _, n := range []string{trialFile, tryingFile} {
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if trial != "" {
		p := filepath.Join(dir, trialFile)
		if err := writeSync(p+".new", []byte(trial+"\n")); err != nil {
			return err
		}
		if err := os.Rename(p+".new", p); err != nil {
			return err
		}
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// hostSlot runs in the launcher: the running slot, and whether it is on trial
func hostSlot(app string) (slot string, trying bool) {
	if filepath.Dir(app) != hostApp {
		return "", false
	}
	if slot = filepath.Base(app); slot != "a" && slot != "b" {
		return "", false
	}
	_, err := os.Stat(filepath.Join(hostApp, tryingFile))
	return slot, err == nil
}

// syncUnit runs in the launcher: once a new version has confirmed itself, the system files must match it. Used from the next start on.
// Don't touch them during a trial, because the old version must still be able to come back
func syncUnit(app string) {
	changed := false
	for src, dst := range map[string]string{"guard.sh": hostApp + "/guard.sh", "tinynas.service": hostUnit, "61-tinynas.rules": hostUdev} {
		b, err := os.ReadFile(filepath.Join(app, src))
		if err != nil {
			continue
		}
		if old, _ := os.ReadFile(dst); bytes.Equal(b, old) {
			continue
		}
		if err := errors.Join(writeSync(dst+".new", b), os.Chmod(dst+".new", 0644), os.Rename(dst+".new", dst)); err != nil {
			logf("%s: %v", dst, err)
			continue
		}
		changed = true
	}
	if changed {
		exec.Command("systemctl", "daemon-reload").Run()
		exec.Command("udevadm", "control", "--reload").Run()
	}
}

var (
	runHeadRe = regexp.MustCompile(`(?m)^# ` + runName + ` amd64 (\S+) ([0-9a-f]{64})$`)
	runSigRe  = regexp.MustCompile(`(?m)^# tinynas-sig ([0-9A-Za-z+/=]{88})$`)
	runNameRe = regexp.MustCompile(`^[0-9A-Za-z._\[-]+(/[0-9A-Za-z._\[-]+)*$`)
	errRun    = errors.New("The installer file is damaged or incomplete. Download it again and retry")
)

// readRunHeader reads the script part of the installer and returns the version and the hash of the rest
func readRunHeader(r *bufio.Reader) (version, sum, sig string, err error) {
	notRun := errors.New("This is not a TinyNAS installer for Linux (it should be named tinynas-...-linux.run)")
	var head []byte
	for {
		l, err := r.ReadSlice('\n')
		if err != nil || len(head) > 64<<10 {
			return "", "", "", notRun
		}
		if string(l) == "__PAYLOAD__\n" {
			break
		}
		head = append(head, l...)
	}
	m := runHeadRe.FindSubmatch(head)
	switch {
	case m == nil && bytes.Contains(head, []byte("TinyNAS")):
		return "", "", "", errors.New("Versions before 0.11.0 can't be installed from the web page. To use this one, run the file on the machine itself")
	case m == nil:
		return "", "", "", notRun
	case !versionRe.Match(m[1]):
		return "", "", "", errRun
	}
	if s := runSigRe.FindSubmatch(head); s != nil {
		sig = string(s[1])
	}
	return string(m[1]), string(m[2]), sig, nil
}

// unpackRun unpacks the program into dir. It doesn't run the file's script, and only accepts files and links that stay in the folder
func unpackRun(r io.Reader, dir string) (SlotInfo, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	version, want, sig, err := readRunHeader(br)
	if err != nil {
		return SlotInfo{}, err
	}
	signed, err := checkSig(runSignedText(version, want), sig)
	if err != nil {
		return SlotInfo{}, err
	}
	sum := sha256.New()
	body := io.TeeReader(br, sum)
	z, err := gzip.NewReader(body)
	if err != nil {
		return SlotInfo{}, errRun
	}
	var total int64
	t := tar.NewReader(z)
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return SlotInfo{}, errRun
		}
		name := path.Clean(h.Name)
		p := filepath.Join(dir, name)
		if total += h.Size; total > runMax || name != "." && !runNameRe.MatchString(name) || !filepath.IsLocal(name) {
			return SlotInfo{}, errRun
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0755); err != nil {
				return SlotInfo{}, friendly(err)
			}
			err = os.Chmod(p, 0755)
		case tar.TypeSymlink:
			if strings.Contains(h.Linkname, "/") || h.Linkname == ".." {
				return SlotInfo{}, errRun
			}
			err = os.Symlink(h.Linkname, p)
		case tar.TypeReg:
			err = writeStream(p, t, os.FileMode(h.Mode)&0755|0600)
		default:
			return SlotInfo{}, errRun
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, gzip.ErrChecksum) {
			return SlotInfo{}, errRun
		} else if err != nil {
			return SlotInfo{}, friendly(err)
		}
	}
	io.Copy(io.Discard, z)
	if _, err := io.Copy(io.Discard, body); err != nil || hex.EncodeToString(sum.Sum(nil)) != want {
		return SlotInfo{}, errRun
	}
	s, err := verifyHostSlot(dir)
	if err == nil && s.Version != version {
		err = errRun
	}
	os.Remove(filepath.Join(dir, signedMark))
	if err == nil && signed {
		err = writeSync(filepath.Join(dir, signedMark), []byte(sig))
	}
	return s, err
}

func writeStream(p string, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Chmod(mode), f.Close())
}

func verifyHostSlot(dir string) (SlotInfo, error) {
	s, err := readSlot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return s, errors.New("This version is missing files")
	} else if err != nil {
		return s, err
	}
	for _, n := range []string{"bin/nasd", "guard.sh"} {
		if fi, err := os.Lstat(filepath.Join(dir, n)); err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			return s, errors.New("This version is missing files")
		}
	}
	return s, nil
}

// receiveRun puts a new version in the unused slot. It is unpacked and checked completely before it replaces what is there
func (a *App) receiveRun(r io.Reader) (string, error) {
	root := slotRoot()
	tmp := filepath.Join(root, "new")
	if err := os.RemoveAll(tmp); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := errors.Join(os.Mkdir(tmp, 0755), os.Chmod(tmp, 0755)); err != nil {
		return "", friendly(err)
	}
	s, err := unpackRun(r, tmp)
	if err == nil {
		err = verifyBody(r)
	}
	if err != nil {
		return "", err
	}
	a.op.Lock()
	defer a.op.Unlock()
	dst := filepath.Join(root, a.updater.other())
	if d, err := os.Open(tmp); err == nil { // the data must be on the disk before the name
		unix.Syncfs(int(d.Fd()))
		d.Close()
	}
	if err := errors.Join(a.updater.arm(""), os.RemoveAll(dst), os.Rename(tmp, dst), syncDir(root)); err != nil {
		return "", err
	}
	a.updater.setNotice("")
	return s.Version, nil
}

// hostUpdatable: versions can only be switched when installed with two slots and not turned off by the machine's owner
func hostUpdatable() bool { return hosted != nil && hosted.Slot != "" && hosted.WebUpdate }
