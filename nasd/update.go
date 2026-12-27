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

// USB มีสองช่อง a/b รุ่นใหม่ลงช่องที่ไม่ได้ใช้ แล้วให้ GRUB ลองบูตหนึ่งครั้ง
// ไม่มีการยืนยันจาก nasd ภายในเวลา = รีบูต และ GRUB กลับไปช่องเดิมเอง
// บน Linux ที่มีอยู่แล้วใช้ขั้นตอนเดียวกัน ส่วนที่ต่างอยู่ใน hostupdate.go

const (
	updateMax    = 64 << 20
	pendingName  = "update.json"
	envName      = "grub/grubenv"
	envHeader    = "# GRUB Environment Block\n"
	trialSteady  = 10 * time.Second // ต้องปกติต่อเนื่องเท่านี้จึงยืนยัน
	spoolReserve = 24 << 20
)

var slotFiles = []string{"kernel", "tailscaled.gz"}

type SlotInfo struct {
	Name    string            `json:"name"`
	Arch    string            `json:"arch"`
	Version string            `json:"version"`
	Files   map[string]string `json:"files"` // ชื่อ → SHA-256
	Sig     string            `json:"sig,omitempty"`
}

// pendingUpdate จดสิ่งที่ทำงานอยู่ก่อนเปลี่ยนรุ่น เพื่อให้รุ่นใหม่พิสูจน์ว่ายังทำได้ครบ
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
	trial  time.Duration // มากกว่าศูนย์ = กำลังทดลองช่องนี้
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

// grubEnv สร้างไฟล์ 1024 ไบต์ตามรูปแบบของ GRUB ค่าทั้งหมดอยู่ในเซกเตอร์แรก การเขียนทับจึงไม่ค้างครึ่งทาง
func grubEnv(slot, trial string) []byte {
	s := envHeader + "slot=" + slot + "\n"
	if trial != "" {
		s += "trial=" + trial + "\n"
	}
	return []byte(s + strings.Repeat("#", 1024-len(s)))
}

// setEnv เขียนทับที่เดิมโดยไม่ย่อไฟล์ เพราะ GRUB เขียนกลับลงตำแหน่งเดิมของไฟล์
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
		return s, errors.New("ไม่ใช่ไฟล์อัปเดตของ TinyNAS")
	}
	if s.Arch != "amd64" {
		return s, errors.New("ไฟล์นี้เป็นของเครื่องคนละแบบ")
	}
	if !versionRe.MatchString(s.Version) || hosted == nil && len(s.Files) != len(slotFiles) {
		return s, errors.New("ไฟล์อัปเดตไม่สมบูรณ์")
	}
	if hosted != nil {
		return s, nil
	}
	for _, n := range slotFiles {
		if h, err := hex.DecodeString(s.Files[n]); err != nil || len(h) != 32 {
			return s, errors.New("ไฟล์อัปเดตไม่สมบูรณ์")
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

// verifySlot อ่านไฟล์จากสื่อจริง ไม่ใช่จากแคชที่เพิ่งเขียน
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
			return s, fmt.Errorf("%s บน USB เสีย", n)
		}
	}
	return s, nil
}

// spool แตกไฟล์อัปเดตลง dir ซึ่งอยู่ในแรม และตรวจครบทุกไฟล์ก่อนคืนค่า
func spool(r io.Reader, dir string) (SlotInfo, error) {
	bad := errors.New("ไฟล์อัปเดตเสียหรือไม่ครบ ดาวน์โหลดใหม่แล้วลองอีกครั้ง")
	t := tar.NewReader(io.LimitReader(r, updateMax))
	h, err := t.Next()
	if err != nil || h.Name != "info.json" || h.Size > 4096 {
		return SlotInfo{}, errors.New("ไม่ใช่ไฟล์อัปเดตของ TinyNAS (ต้องเป็นไฟล์ .update)")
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
			return s, errors.New("แรมไม่พอรับไฟล์อัปเดต ปิด VPN หรือรีบูตแล้วลองใหม่")
		}
		if err != nil || hex.EncodeToString(sum.Sum(nil)) != s.Files[n] {
			return s, bad
		}
	}
	return s, writeSync(filepath.Join(dir, "info.json"), b)
}

// slotSigned: รุ่นในช่องนี้มาจากผู้ออกรุ่นจริงไหม บน Linux ลายเซ็นคลุมทั้งไฟล์ติดตั้ง จึงจดผลไว้ตอนแตกไฟล์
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

// installSlot ลบ info.json ก่อนและเขียนกลับเป็นไฟล์สุดท้าย ช่องที่เขียนไม่จบจึงไม่มีวันถูกบูต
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

// copySlot จองที่ทั้งไฟล์ก่อนแล้วจึงเขียน USB บูตเปิดแบบ sync ถ้าปล่อยให้ไฟล์ยาวขึ้นเอง FAT จะเขียนตารางลงสื่อทุก 2 KB
// อัปเดตหนึ่งครั้งจึงกลายเป็นการเขียนหลายหมื่นครั้ง ช้าเป็นนาทีและ USB สึกเปล่า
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

// reserve จองที่ให้ไฟล์ว่างที่เพิ่งสร้าง ตาราง FAT ต้องลงสื่อครบก่อนชื่อไฟล์ชี้มา ไม่อย่างนั้นถ้าไฟดับตรงกลางไฟล์จะชี้ไปที่ว่าง
// แล้วเคอร์เนลเปลี่ยน USB เป็นอ่านอย่างเดียวตอนลบไฟล์นั้น fsync ของไฟล์เขียนกลับลำดับกัน จึง fsync โฟลเดอร์ก่อน
// ซึ่งบน FAT เขียนตารางของทั้งพาร์ทิชัน (test/fatcut.py ตรวจทุกจังหวะที่ไฟดับได้)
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

// bootBulk ปิดโหมด sync ของ USB บูตระหว่างจองที่ เรียกภายใน withBootWritable เท่านั้น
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
		return "", errors.New("กำลังทดลองรุ่นปัจจุบันอยู่ รอให้ยืนยันก่อน")
	case u.busy:
		u.mu.Unlock()
		return "", errors.New("กำลังรับไฟล์อัปเดตอยู่แล้ว")
	}
	u.busy = true
	u.mu.Unlock()
	defer func() { u.mu.Lock(); u.busy = false; u.mu.Unlock() }()

	if size <= 0 || size > updateMax {
		return "", errors.New("ขนาดไฟล์อัปเดตไม่ถูกต้อง")
	}
	if hosted != nil {
		return a.receiveRun(r)
	}
	if used, total := memory(); total-used < uint64(size)+spoolReserve {
		return "", errors.New("แรมไม่พอรับไฟล์อัปเดต ปิด VPN หรือรีบูตแล้วลองใหม่")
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
		return "", fmt.Errorf("เขียนแล้วอ่านกลับไม่ตรง USB อาจเสื่อม รุ่นปัจจุบันยังใช้ได้: %w", err)
	}
	u.setNotice("")
	return s.Version, nil
}

// switchSlot สั่งให้ทดลองบูตอีกช่อง ใช้ทั้งอัปเดตและย้อนรุ่น ผู้เรียกต้องถือ a.op
func (a *App) switchSlot() error {
	u := &a.updater
	if u.testing() {
		return errors.New("กำลังทดลองรุ่นปัจจุบันอยู่ รอให้ยืนยันก่อน")
	}
	_, state, mounted := a.pool.get()
	if state == "rebuilding" {
		return errors.New("กำลังคัดลอกข้อมูลลงดิสก์ใหม่ รอให้เสร็จก่อน")
	}
	s, err := verifySlot(filepath.Join(slotRoot(), u.other()))
	if err != nil {
		return fmt.Errorf("ช่องสำรองใช้ไม่ได้: %w", err)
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

// checkRollback ทำงานตอนบูตปกติ: ยังมีบันทึกค้าง แปลว่ารุ่นที่ลองไม่เคยยืนยันตัวเอง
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
			p.Reason = "เครื่องหยุดหรือรีบูตก่อนยืนยันว่าใช้งานได้"
		}
		msg := fmt.Sprintf("รุ่น %s ใช้งานไม่ได้ จึงกลับมาใช้รุ่น %s (%s)", p.To, version, p.Reason)
		logf("version %s failed its trial, back on %s", p.To, version)
		u.setNotice(msg)
		a.notifier.event(Alert{Title: "เปลี่ยนรุ่นไม่สำเร็จ", Text: msg})
	}
	if err := withBootWritable(func() error { return os.Remove(filepath.Join(bootDir, pendingName)) }); err != nil {
		logf("%v", err)
	}
}

// trialProblem คืนข้อความว่าง ถ้าทุกอย่างที่เคยทำงานกลับมาทำงานแล้ว
func (a *App) trialProblem() string {
	a.mu.RLock()
	fatal := a.fatal
	a.mu.RUnlock()
	if fatal != "" {
		return fatal
	}
	p, err := readPending()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "อ่านบันทึกการอัปเดตไม่ได้"
	}
	if len(myIPs()) == 0 {
		return "ไม่ได้ IP จากเครือข่าย"
	}
	c := http.Client{Timeout: 5 * time.Second}
	r, err := c.Get("http://127.0.0.1" + webPort(httpPort(), 80) + "/api/state")
	if err != nil {
		return "หน้าเว็บไม่ตอบ"
	}
	r.Body.Close()
	if _, _, mounted := a.pool.get(); p.Pool && !mounted {
		return "เปิดที่เก็บข้อมูลไม่ได้"
	}
	if p.SMB {
		c, err := net.DialTimeout("tcp", "127.0.0.1:445", 2*time.Second)
		if err != nil {
			return "SMB ไม่เปิด"
		}
		c.Close()
	}
	if p.VPN && a.vpn.status().State != "on" {
		return "VPN ไม่กลับมาเชื่อมต่อ"
	}
	return ""
}

// watchTrial ทำงานเฉพาะการบูตทดลอง และเริ่มก่อนทุกอย่าง เพื่อให้ย้อนได้แม้ระบบส่วนอื่นค้าง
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
		u.trial, u.notice = 0, "เปลี่ยนเป็นรุ่น "+version+" เรียบร้อย"
		u.mu.Unlock()
		logf("version %s confirmed", version)
		a.notifier.event(Alert{Title: "เปลี่ยนรุ่นแล้ว", Text: "TinyNAS ใช้รุ่น " + version + " และทำงานปกติ"})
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

// forceRestart รอปิดระบบตามปกติไม่เกินหนึ่งนาที รุ่นที่เสียอาจค้างอยู่ในขั้นตอนปิด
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
		// ชนิดนี้ทำให้เบราว์เซอร์ไม่ยอมส่งข้ามเว็บ เช่นเดียวกับ JSON ของคำสั่งอื่น
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			http.Error(w, "ชนิดข้อมูลไม่ถูกต้อง", http.StatusUnsupportedMediaType)
			return
		}
		if !a.authed(r) {
			http.Error(w, `{"error":"กรุณาเข้าสู่ระบบ"}`, http.StatusUnauthorized)
			return
		}
		http.NewResponseController(w).SetReadDeadline(time.Now().Add(30 * time.Minute)) // ส่งผ่าน VPN อาจช้า
		v, err := a.receiveUpdate(r.Body, r.ContentLength)
		if err != nil {
			drain(w, r)
		}
		reply(w, map[string]string{"version": v}, err)
	})
	post("update/switch", false, locked(func(q req) error {
		// บน Linux ที่มีอยู่แล้ว โปรแกรมนี้เป็น root ของทั้งเครื่อง คนที่แค่เจอหน้าที่เปิดค้างไว้ต้องเปลี่ยนมันไม่ได้
		// รุ่นที่ไม่มีลายเซ็นก็เช่นกัน เพราะไม่รู้ว่าใครทำ
		if (hosted != nil || !slotSigned(filepath.Join(slotRoot(), a.updater.other()))) && !a.checkAdmin(q.Password) {
			return errors.New("รหัสผ่านไม่ถูกต้อง")
		}
		if err := a.switchSlot(); err != nil {
			return err
		}
		time.AfterFunc(500*time.Millisecond, func() { a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART) })
		return nil
	}))
}
