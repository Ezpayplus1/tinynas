package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// แบบ RAID ที่เลือกได้ ใช้ของ Btrfs เอง เรียงจากเสี่ยงไปปลอดภัย
// ข้อมูลของระบบไฟล์ (metadata) มีอย่างน้อยสองสำเนาเสมอ ดิสก์หายหนึ่งลูกจึงยังเปิดอ่านไฟล์ที่เหลือได้แม้เป็นแบบไม่มีสำเนา
// ไม่มี RAID 5/6: ของ Btrfs ยังทำข้อมูลเสียได้ถ้าไฟดับระหว่างเขียน ผู้พัฒนาเองไม่แนะนำให้ใช้เก็บข้อมูลจริง

type raidLevel struct {
	Name   string
	Meta   string
	Copies int
	Min    int // จำนวนดิสก์ขั้นต่ำ
}

var raidLevels = []raidLevel{
	{"single", "raid1", 1, 1},
	{"raid0", "raid1", 1, 2},
	{"raid1", "raid1", 2, 2},
	{"raid10", "raid1", 2, 4},
	{"raid1c3", "raid1c3", 3, 3},
}

func findLevel(name string) int {
	return slices.IndexFunc(raidLevels, func(l raidLevel) bool { return l.Name == name })
}

// pickLevel ตรวจแบบที่ขอกับจำนวนดิสก์ ไม่ระบุ = ลูกเดียวไม่มีสำเนา สองลูกขึ้นไปเก็บสองสำเนา
func pickLevel(name string, disks int) (raidLevel, error) {
	if name == "" {
		if name = "raid1"; disks == 1 {
			name = "single"
		}
	}
	i := findLevel(name)
	if i < 0 {
		return raidLevel{}, errors.New("ไม่รู้จัก RAID แบบนี้")
	}
	if l := raidLevels[i]; disks < l.Min {
		return l, fmt.Errorf("RAID แบบนี้ต้องใช้ดิสก์อย่างน้อย %d ลูก", l.Min)
	}
	return raidLevels[i], nil
}

func (l raidLevel) meta(disks int) string {
	if disks == 1 {
		return "dup"
	}
	return l.Meta
}

// capacity คือพื้นที่เก็บไฟล์โดยประมาณ แต่ละสำเนาต้องอยู่คนละลูก ดิสก์ที่ใหญ่กว่าเพื่อนจึงอาจใช้ได้ไม่เต็ม
func (l raidLevel) capacity(sizes []uint64) uint64 {
	s := slices.Clone(sizes)
	slices.Sort(s)
	var sum uint64
	for _, n := range s {
		sum += n
	}
	best := sum / uint64(l.Copies)
	for k := 1; k < l.Copies && k <= len(s); k++ { // k ลูกใหญ่สุดรับได้ลูกละหนึ่งสำเนา ที่เหลือต้องรับสำเนาอื่นไหว
		sum -= s[len(s)-k]
		best = min(best, sum/uint64(l.Copies-k))
	}
	return best
}

// profiles คือแบบที่ข้อมูลชนิดนี้ (data, metadata, system) ใช้อยู่จริง มีมากกว่าหนึ่งเมื่อแปลงยังไม่เสร็จ
func profiles(fsid, kind string) (out []string) {
	base := filepath.Join(sysBtrfs, fsid, "allocation", kind)
	ents, _ := os.ReadDir(base)
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(base, e.Name(), "total_bytes")); e.IsDir() && err == nil {
			out = append(out, e.Name())
		}
	}
	return
}

var sysBtrfs = "/sys/fs/btrfs"

// survives คือจำนวนดิสก์ที่หายได้โดยข้อมูลยังครบ
func survives(profile string) int {
	switch profile {
	case "raid1", "raid10", "raid5":
		return 1
	case "raid1c3", "raid6":
		return 2
	case "raid1c4":
		return 3
	}
	return 0
}

// raidOf คืนแบบที่พูลใช้ (เอาแบบที่ปลอดภัยที่สุดเมื่อมีหลายแบบปนกัน) และจำนวนดิสก์ที่หายได้โดยนับจากส่วนที่อ่อนที่สุด
func raidOf(fsid string) (name string, mixed bool, spare int) {
	data := profiles(fsid, "data")
	slices.SortFunc(data, func(a, b string) int { return findLevel(b) - findLevel(a) })
	spare = 9
	for _, k := range []string{"data", "metadata", "system"} {
		for _, p := range profiles(fsid, k) {
			spare = min(spare, survives(p))
		}
	}
	if len(data) == 0 {
		return "", false, 0
	}
	return data[0], len(data) > 1, spare
}

// missingDevs คือเลขประจำดิสก์ในพูลที่หายไป
func missingDevs(fsid string) (ids []string, total int) {
	devs, _ := filepath.Glob(filepath.Join(sysBtrfs, fsid, "devinfo", "*"))
	for _, d := range devs {
		if sysStr(d, "missing") == "1" {
			ids = append(ids, filepath.Base(d))
		}
	}
	return ids, len(devs)
}

// deviceUsage คือการใช้พื้นที่ของดิสก์แต่ละลูกในพูล
func deviceUsage() string {
	s, _ := output(time.Minute, "/bin/btrfs", "device", "usage", "-b", dataDir)
	return s
}

var chunkRe = regexp.MustCompile(`(?m)^\s+(?:Data|Metadata|System)[^,\n]*,([A-Za-z0-9]+)(?:/\d+)?:`)

// lostSpare คือจำนวนดิสก์ที่หายได้ของข้อมูลที่เคยอยู่ในลูกที่หายไป ดูทั้งพูลไม่ได้
// เพราะของที่เขียนระหว่างดิสก์ขาดอาจมีสำเนาเดียวชั่วคราว แต่อยู่ในลูกที่ยังอยู่
func lostSpare(usage string) int {
	spare := 9
	for _, dev := range strings.Split(usage, "\n\n") {
		if !strings.HasPrefix(strings.TrimSpace(dev), "missing") {
			continue
		}
		for _, m := range chunkRe.FindAllStringSubmatch(dev, -1) {
			spare = min(spare, survives(strings.ToLower(m[1])))
		}
	}
	return spare
}

// missingText อธิบายว่าดิสก์ที่หายไปกระทบอะไร และกู้ด้วยการใส่ดิสก์ใหม่ได้หรือไม่
func missingText(missing, spare int) (text string, fixable bool) {
	switch {
	case missing > spare:
		return fmt.Sprintf("ดิสก์หายไป %d ลูก และไม่มีสำเนาของข้อมูลในลูกนั้น อ่านได้เฉพาะไฟล์ที่อยู่ในดิสก์ที่เหลือ ลองเสียบดิสก์เดิมกลับแล้วรีบูตก่อน ถ้าไม่ได้ให้คัดลอกไฟล์ที่ยังอ่านได้ออกมา", missing), false
	case missing == spare:
		return fmt.Sprintf("ดิสก์หายไป %d ลูก ข้อมูลยังครบแต่ไม่มีสำเนาเหลือแล้ว เปิดแบบอ่านอย่างเดียวจนกว่าจะเปลี่ยนดิสก์", missing), true
	}
	return fmt.Sprintf("ดิสก์หายไป %d ลูก ข้อมูลยังครบ เปิดแบบอ่านอย่างเดียวจนกว่าจะเปลี่ยนดิสก์", missing), true
}

func balanceArgs(l raidLevel, disks int, soft bool) []string {
	tail := ""
	if soft { // ข้ามส่วนที่เป็นแบบนี้อยู่แล้ว
		tail = ",soft"
	}
	return []string{"balance", "start", "-dconvert=" + l.Name + tail, "-mconvert=" + l.meta(disks) + tail, dataDir}
}

// reshape เพิ่มดิสก์และเปลี่ยนแบบ RAID ระหว่างที่ยังใช้งานอยู่ ส่วนแปลงข้อมูลทำเบื้องหลัง
func (p *Pool) reshape(level string, names []string, disks []Disk) error {
	fsid, state, _ := p.get()
	p.mu.Lock()
	busy, file := p.busy, p.loop != nil
	p.mu.Unlock()
	missing, have := missingDevs(fsid)
	switch {
	case state != "ok" || len(missing) > 0:
		return errors.New("ที่เก็บข้อมูลต้องอยู่ในสถานะปกติก่อน")
	case file:
		return errors.New("พูลที่อยู่ในไฟล์เปลี่ยนเป็น RAID ไม่ได้ ต้องสร้างจากดิสก์ทั้งลูก")
	case busy:
		return errors.New("กำลังจัดข้อมูลอยู่ รอให้เสร็จก่อน")
	}
	total := have + len(names)
	l, err := pickLevel(level, total)
	if err != nil {
		return err
	}
	now, mixed, _ := raidOf(fsid)
	if undone, _ := raidTarget(); len(names) == 0 && now == l.Name && !mixed && undone == "" {
		return errors.New("ใช้ RAID แบบนี้อยู่แล้ว")
	}
	var sizes []uint64
	for _, d := range disks {
		if d.super != nil && d.super.FSID == fsid || slices.Contains(names, d.Name) {
			sizes = append(sizes, d.Size)
		}
	}
	var fs syscall.Statfs_t
	syncPool() // ไฟล์ที่ยังอยู่ในแรมไม่ถูกนับ
	if err := syscall.Statfs(dataDir, &fs); err != nil {
		return err
	}
	// เผื่อที่ให้การย้ายทีละก้อนและ metadata ไม่เช่นนั้น Btrfs จะตันกลางทาง
	if used, room := (fs.Blocks-fs.Bfree)*uint64(fs.Bsize), l.capacity(sizes); used+used/10+min(room/10, 10<<30) > room {
		return fmt.Errorf("พื้นที่ไม่พอ มีข้อมูลอยู่ %.1f GB แต่แบบนี้เก็บได้ประมาณ %.1f GB", float64(used)/1e9, float64(room)/1e9)
	}
	for _, n := range names {
		if err := wipe("/dev/" + n); err != nil {
			return err
		}
	}
	if len(names) > 0 {
		args := []string{"device", "add", "-f"}
		for _, n := range names {
			args = append(args, "/dev/"+n)
		}
		if err := run(5*time.Minute, "/bin/btrfs", append(args, dataDir)...); err != nil {
			return err
		}
	}
	// เพิ่มดิสก์แล้วต้องกระจายข้อมูลใหม่ทั้งหมด ไม่เช่นนั้นลูกเดิมที่เต็มอยู่จะไม่มีที่ให้สำเนาคู่กับลูกใหม่
	// แบบรวมพื้นที่ไม่ต้องกระจาย ไฟล์ใหม่ไปลงลูกที่ว่างเอง
	undone, spread := raidTarget()
	spread = l.Name != "single" && (len(names) > 0 || spread && undone == l.Name)
	if err := setRaidTarget(l.Name, spread); err != nil {
		return err
	}
	p.startBalance(l.Name, spread)
	return nil
}

// targetAttr จำแบบที่ผู้ใช้เลือกไว้ในตัวพูลจนกว่าจะแปลงเสร็จ ไฟดับหรือโปรแกรมหยุดตอนไหนก็ทำต่อได้
// ต่อท้ายด้วย spreadMark ถ้ายังไม่ได้เริ่มกระจายข้อมูลไปดิสก์ใหม่ เริ่มแล้วเคอร์เนลจำส่วนที่เหลือเอง
const targetAttr, spreadMark = "trusted.tinynas.raid", "+spread"

func raidTarget() (level string, spread bool) {
	b := make([]byte, 32)
	n, err := unix.Getxattr(dataDir, targetAttr, b)
	if err != nil {
		return "", false
	}
	return parseTarget(string(b[:n]))
}

func parseTarget(s string) (level string, spread bool) {
	level, spread = strings.CutSuffix(s, spreadMark)
	if findLevel(level) < 0 {
		return "", false
	}
	return
}

func setRaidTarget(level string, spread bool) error {
	if spread {
		level += spreadMark
	}
	return unix.Setxattr(dataDir, targetAttr, []byte(level), 0)
}

func syncPool() {
	if d, err := os.Open(dataDir); err == nil {
		unix.Syncfs(int(d.Fd()))
		d.Close()
	}
}

var usageRe = regexp.MustCompile(`(?m)^\s+(Device size|Unallocated):\s+(\d+)`)

// roomToMove: Btrfs จองดิสก์เป็นก้อน การแปลงต้องมีที่ที่ยังไม่ถูกจองในดิสก์มากพอสำหรับทุกสำเนา
// ถ้าไม่มี ระบบไฟล์จะหยุดเขียนกลางทาง (usage คือผลของ btrfs device usage -b)
func roomToMove(usage string, copies int) bool {
	ok, size := 0, uint64(0)
	for _, m := range usageRe.FindAllStringSubmatch(usage, -1) {
		n, _ := strconv.ParseUint(m[2], 10, 64)
		if m[1] == "Device size" {
			size = n
		} else if n >= min(size/10, 3<<30) {
			ok++
		}
	}
	return ok >= copies
}

// startBalance แปลงหรือกระจายข้อมูลเบื้องหลัง ถ้ามีงานที่เคอร์เนลทำต่อเองหลังเปิดเครื่อง จะรอให้จบก่อน
func (p *Pool) startBalance(level string, spread bool) {
	p.mu.Lock()
	p.busy, p.progress, p.note = true, "", ""
	p.mu.Unlock()
	go func() {
		err := p.convert(level, spread)
		if p.isClosing() { // หยุดพักไว้ตอนปิดเครื่อง เคอร์เนลทำต่อเองเมื่อเปิดครั้งหน้า
			return
		}
		fsid, _, _ := p.get()
		name, mixed, _ := raidOf(fsid)
		if err == nil && mixed {
			err = errors.New("ข้อมูลบางส่วนยังไม่ได้แปลง")
		}
		note, ev := "", Alert{Title: "จัดข้อมูลเสร็จแล้ว", Text: "ที่เก็บข้อมูลใช้ " + raidTitle(name)}
		if err != nil {
			logf("balance: %v", err)
			note = "จัดข้อมูลไม่เสร็จ: " + balanceError(err) + " ไฟล์ทั้งหมดยังใช้งานได้ เลือก RAID แล้วสั่งใหม่เพื่อทำต่อ"
			ev = Alert{Title: "เปลี่ยน RAID ไม่สำเร็จ", Text: note, Urgent: true}
			if level != "" { // จำไว้ให้สั่งใหม่หรือเปิดเครื่องครั้งหน้าแล้วทำต่อ
				setRaidTarget(level, spread)
			}
		} else {
			unix.Removexattr(dataDir, targetAttr)
		}
		p.mu.Lock()
		p.busy, p.progress, p.note = false, "", note
		p.mu.Unlock()
		p.event(ev)
	}()
}

// isClosing รอจนถอดพูลเสร็จถ้ากำลังปิดอยู่ คำสั่ง btrfs ที่ถูกพักจบเหมือนทำสำเร็จ จึงต้องถามก่อนทำขั้นต่อไป
func (p *Pool) isClosing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closing
}

func (p *Pool) convert(level string, spread bool) error {
	if strings.Contains(balanceStatus(), "Balance on") {
		if err := p.runBalance(nil); err != nil {
			return err
		}
	}
	i := findLevel(level)
	if i < 0 {
		return nil
	}
	fsid, _, _ := p.get()
	l := raidLevels[i]
	copies := max(2, l.Copies)
	if l.Name == "raid10" {
		copies = l.Min
	}
	_, total := missingDevs(fsid)
	if total == 1 {
		copies = 1
	}
	// ดิสก์เดิมที่ถูกจองเต็มต้องคืนที่ก่อน: รวมก้อนที่ใช้ไม่เต็มเข้าด้วยกัน แล้วค่อยขยับก้อนที่เกือบเต็มไปลงที่ว่างของก้อนอื่นหรือดิสก์ใหม่
	for _, pick := range []string{"-dusage=70", "-dusage=99,limit=16"} {
		if roomToMove(deviceUsage(), copies) {
			break
		}
		if err := p.runBalance([]string{"balance", "start", pick, dataDir}); err != nil && !strings.Contains(err.Error(), "No space left") {
			return err
		}
		if p.isClosing() {
			return nil
		}
	}
	if !roomToMove(deviceUsage(), copies) {
		return errors.New("ดิสก์เดิมเต็มเกินกว่าจะขยับข้อมูล ลบไฟล์หรือจุดกู้คืนบางส่วนก่อน")
	}
	if err := setRaidTarget(l.Name, false); err != nil {
		return err
	}
	return p.runBalance(balanceArgs(l, total, !spread))
}

func raidTitle(name string) string {
	if t, ok := map[string]string{"single": "แบบรวมพื้นที่ ไม่มีสำเนา", "raid0": "RAID 0", "raid1": "RAID 1 สองสำเนา", "raid10": "RAID 10", "raid1c3": "RAID 1 สามสำเนา"}[name]; ok {
		return t
	}
	return strings.ToUpper(name)
}

func balanceError(err error) string {
	s := err.Error()
	if strings.Contains(s, "No space left") {
		return "พื้นที่ไม่พอ ลบไฟล์หรือจุดกู้คืนบางส่วนก่อน"
	}
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s) > 200 {
		s = s[i+2:]
	}
	return s
}

func (p *Pool) runBalance(args []string) error {
	done := make(chan error, 1)
	if args != nil {
		go func() { done <- run(90*24*time.Hour, "/bin/btrfs", args...) }()
	}
	for {
		select {
		case err := <-done:
			return err
		case <-time.After(2 * time.Second):
		}
		out := balanceStatus()
		p.mu.Lock()
		p.progress = balancePct(out)
		p.mu.Unlock()
		if args == nil && !strings.Contains(out, "Balance on") {
			return nil
		}
	}
}

// balanceStatus: คำสั่งนี้คืนรหัส 1 เมื่อมีงานอยู่ จึงดูจากข้อความ
func balanceStatus() string {
	out, _ := exec.Command("/bin/btrfs", "balance", "status", dataDir).CombinedOutput()
	return string(out)
}

// balancePct แปลง "97% left" เป็นส่วนที่เสร็จแล้ว
func balancePct(s string) string {
	var left int
	if i := strings.LastIndex(s, "% left"); i > 0 {
		j := strings.LastIndexAny(s[:i], " \n") + 1
		if _, err := fmt.Sscan(s[j:i], &left); err == nil && left >= 0 && left <= 100 {
			return fmt.Sprintf("%d%%", 100-left)
		}
	}
	return ""
}
