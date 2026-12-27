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

// อัปเดตและย้อนรุ่นจากหน้าเว็บบน Linux ที่มีอยู่แล้ว ใช้ขั้นตอนเดียวกับแบบ USB (update.go) ต่างกันแค่ที่เก็บ
//
//	/opt/tinynas/a, b      สองช่อง
//	/opt/tinynas/app       ลิงก์ไปช่องที่ใช้อยู่
//	/opt/tinynas/guard.sh  ทำหน้าที่แทน GRUB ดู build/linux/guard.sh

const (
	hostApp    = "/opt/tinynas"
	hostUnit   = "/etc/systemd/system/tinynas.service"
	hostUdev   = "/etc/udev/rules.d/61-tinynas.rules"
	trialFile  = "trial"
	tryingFile = "trying"
	signedMark = "signed"
	hostTrial  = 5 * time.Minute
	runName    = "tinynas-linux" // ชื่อในไฟล์ติดตั้งและใน info.json
	runMax     = 512 << 20       // หลังแตกไฟล์
)

// slotRoot คือที่เก็บสองช่อง
func slotRoot() string {
	if hosted != nil {
		return hostRoot + hostApp
	}
	return bootDir
}

// arm สั่งให้ลองช่องนี้ในการเริ่มครั้งหน้า ช่องว่าง = ยืนยันช่องที่ใช้อยู่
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

// hostSlot อยู่ในตัวเปิด: ช่องที่รันอยู่ และกำลังทดลองหรือไม่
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

// syncUnit อยู่ในตัวเปิด: หลังรุ่นใหม่ยืนยันตัวเองแล้ว ไฟล์ของระบบต้องตรงกับรุ่นที่ใช้ มีผลในการเริ่มครั้งถัดไป
// ระหว่างทดลองห้ามแตะ เพราะรุ่นเดิมยังต้องกลับมาได้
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
	errRun    = errors.New("ไฟล์ติดตั้งเสียหรือมาไม่ครบ โหลดใหม่แล้วลองอีกครั้ง")
)

// readRunHeader อ่านส่วนสคริปต์ของไฟล์ติดตั้ง คืนรุ่นและแฮชของส่วนที่เหลือ
func readRunHeader(r *bufio.Reader) (version, sum, sig string, err error) {
	notRun := errors.New("ไม่ใช่ไฟล์ติดตั้งของ TinyNAS บน Linux (ต้องเป็นไฟล์ tinynas-...-linux.run)")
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
		return "", "", "", errors.New("รุ่นก่อน 0.11.0 อัปเดตจากหน้าเว็บไม่ได้ ถ้าต้องการรุ่นนี้ให้รันไฟล์ในเครื่องนั้นเอง")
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

// unpackRun แตกโปรแกรมลง dir ไม่รันสคริปต์ในไฟล์ และรับเฉพาะไฟล์กับลิงก์ที่อยู่ในโฟลเดอร์เดียวกัน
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
		return s, errors.New("ไฟล์ของรุ่นนี้ไม่ครบ")
	} else if err != nil {
		return s, err
	}
	for _, n := range []string{"bin/nasd", "guard.sh"} {
		if fi, err := os.Lstat(filepath.Join(dir, n)); err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			return s, errors.New("ไฟล์ของรุ่นนี้ไม่ครบ")
		}
	}
	return s, nil
}

// receiveRun วางรุ่นใหม่ในช่องที่ไม่ได้ใช้ แตกและตรวจให้ครบก่อนจึงแทนของเดิมในช่องนั้น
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
	if d, err := os.Open(tmp); err == nil { // ข้อมูลต้องลงดิสก์ก่อนชื่อ
		unix.Syncfs(int(d.Fd()))
		d.Close()
	}
	if err := errors.Join(a.updater.arm(""), os.RemoveAll(dst), os.Rename(tmp, dst), syncDir(root)); err != nil {
		return "", err
	}
	a.updater.setNotice("")
	return s.Version, nil
}

// hostUpdatable: สลับรุ่นเองได้เฉพาะเมื่อติดตั้งแบบสองช่อง และเจ้าของเครื่องไม่ได้ปิดไว้
func hostUpdatable() bool { return hosted != nil && hosted.Slot != "" && hosted.WebUpdate }
