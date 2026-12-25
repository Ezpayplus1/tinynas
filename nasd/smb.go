package main

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math/bits"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

const (
	smbConfPath = "/etc/ksmbd/ksmbd.conf"
	smbUserPath = "/etc/ksmbd/ksmbdpwd.db"
	smbVPNPath  = "/etc/ksmbd/vpn.users"    // อ่านโดยแพตช์ใน build/patches
	smbAnyPath  = "/etc/ksmbd/unknown.peer" // มีไฟล์นี้ = ยอมรับแม้เคอร์เนลไม่บอก IP เพราะไฟร์วอลล์กันแทนแล้ว
)

// smbRoot คือที่อยู่ของพูลที่ ksmbd ในเคอร์เนลมองเห็น
func smbRoot() string {
	if hosted != nil {
		return hostPool
	}
	return dataDir
}

func smbConf(c Config) string {
	var b strings.Builder
	b.WriteString(`[global]
	netbios name = TINYNAS
	server string = TinyNAS
	workgroup = WORKGROUP
	map to guest = never
	restrict anonymous = 2
	server min protocol = SMB2_10
`)
	for _, s := range c.Shares {
		readOnly := "no"
		if len(s.Readers) > 0 {
			readOnly = "yes" // แล้วเปิดเขียนให้ทีละคนด้วย write list
		}
		fmt.Fprintf(&b, `
[%s]
	path = %s/%s
	read only = %s
	guest ok = no
	force user = nas
	force group = nas
	create mask = 0660
	directory mask = 0770
	follow symlinks = no
	vfs objects = streams_xattr
`, s.Name, smbRoot(), s.Name, readOnly)
		if !s.open() {
			fmt.Fprintf(&b, "\tvalid users = %s\n", strings.Join(slices.Concat(s.Users, s.Readers), ", "))
		}
		if len(s.Readers) > 0 && len(s.Users) > 0 {
			fmt.Fprintf(&b, "\twrite list = %s\n", strings.Join(s.Users, ", "))
		}
	}
	return b.String()
}

func smbUsers(c Config) string {
	var b strings.Builder
	for _, u := range c.Users {
		fmt.Fprintf(&b, "%s:%s\n", u.Name, u.NTHash)
	}
	return b.String()
}

func smbVPNUsers(c Config) string {
	var b strings.Builder
	for _, u := range c.Users {
		if u.VPN {
			b.WriteString(u.Name + "\n")
		}
	}
	return b.String()
}

func ntHash(pw string) string {
	var raw []byte
	for _, u := range utf16.Encode([]rune(pw)) {
		raw = binary.LittleEndian.AppendUint16(raw, u)
	}
	h := md4(raw)
	return base64.StdEncoding.EncodeToString(h[:])
}

// md4 ตาม RFC 1320 มีไว้เพราะโปรโตคอล SMB (NTLM) บังคับเท่านั้น
func md4(msg []byte) (out [16]byte) {
	n := uint64(len(msg)) * 8
	msg = append(append([]byte{}, msg...), 0x80)
	for len(msg)%64 != 56 {
		msg = append(msg, 0)
	}
	msg = binary.LittleEndian.AppendUint64(msg, n)
	s := [4]uint32{0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476}
	shift := [3][4]int{{3, 7, 11, 19}, {3, 5, 9, 13}, {3, 9, 11, 15}}
	order := [3][16]int{
		{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
		{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15},
		{0, 8, 4, 12, 2, 10, 6, 14, 1, 9, 5, 13, 3, 11, 7, 15},
	}
	add := [3]uint32{0, 0x5a827999, 0x6ed9eba1}
	for ; len(msg) > 0; msg = msg[64:] {
		a, b, c, d := s[0], s[1], s[2], s[3]
		for r := range 3 {
			for i := range 16 {
				var f uint32
				switch r {
				case 0:
					f = b&c | ^b&d
				case 1:
					f = b&c | b&d | c&d
				case 2:
					f = b ^ c ^ d
				}
				x := binary.LittleEndian.Uint32(msg[4*order[r][i]:])
				a, b, c, d = d, bits.RotateLeft32(a+f+x+add[r], shift[r][i%4]), b, c
			}
		}
		s[0], s[1], s[2], s[3] = s[0]+a, s[1]+b, s[2]+c, s[3]+d
	}
	for i, v := range s {
		binary.LittleEndian.PutUint32(out[4*i:], v)
	}
	return
}

// smbServer คุมโปรเซส ksmbd.mountd ซึ่งตอบคำถามเรื่องผู้ใช้และแชร์ให้ ksmbd ในเคอร์เนล
type smbServer struct {
	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
	want bool
	busy string // เหตุที่เปิด SMB บนเครื่องนี้ไม่ได้
}

func (s *smbServer) blockedBy() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

// check ใช้บน Linux ที่มีอยู่แล้ว: เครื่องอาจไม่มี ksmbd หรือมี Samba อยู่ก่อน ส่วนอื่นของ NAS ต้องใช้ต่อได้
func (s *smbServer) check() string {
	hostModule("ksmbd")
	if _, err := os.Stat("/sys/class/ksmbd-control"); err != nil {
		return "Linux เครื่องนี้ไม่มีโมดูล ksmbd จึงเปิดแชร์แบบ SMB ไม่ได้ ยังใช้หน้าเว็บไฟล์ได้"
	}
	if !hostModule("nls_utf8") { // ถ้าไม่มี ksmbd จะอ่านชื่อไฟล์เป็น Latin-1 โดยไม่บอก ชื่อภาษาไทยบนดิสก์จะเพี้ยนหมด
		return "Linux เครื่องนี้ขาดโมดูล nls_utf8 ชื่อไฟล์ภาษาไทยจะเพี้ยน จึงยังไม่เปิดแชร์แบบ SMB บน Ubuntu ให้สั่ง sudo apt install linux-modules-extra-" + unameRelease() + " แล้วรอครึ่งนาที"
	}
	if portTaken(6, 445) {
		return "พอร์ต 445 มีโปรแกรมอื่นในเครื่องใช้อยู่ เช่น Samba จึงเปิดแชร์แบบ SMB ไม่ได้ ยังใช้หน้าเว็บไฟล์ได้"
	}
	return ""
}

func (s *smbServer) writeFiles(c Config) error {
	if err := os.WriteFile(smbConfPath, []byte(smbConf(c)), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(smbVPNPath+".new", []byte(smbVPNUsers(c)), 0600); err != nil {
		return err
	}
	if err := os.Rename(smbVPNPath+".new", smbVPNPath); err != nil {
		return err
	}
	if hosted != nil && !hosted.peers {
		if err := os.WriteFile(smbAnyPath, nil, 0600); err != nil {
			return err
		}
	}
	return os.WriteFile(smbUserPath, []byte(smbUsers(c)), 0600)
}

// apply ใช้ค่าใหม่ drop=true จะตัดการเชื่อมต่อเดิมด้วย (ลบสิทธิ์หรือเปลี่ยนรหัส)
func (s *smbServer) apply(c Config, drop bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writeFiles(c); err != nil {
		return err
	}
	if s.running() && !drop {
		if err := run(10*time.Second, "/bin/ksmbd.control", "--reload"); err != nil {
			return err
		}
	} else {
		s.stopLocked()
		if hosted != nil {
			if s.busy = s.check(); s.busy != "" {
				return nil
			}
			saveBootFile(smbMarker, nil)
		}
		if err := s.startLocked(); err != nil {
			return err
		}
		for range 50 { // รอให้พอร์ต SMB เปิด
			if c, err := net.DialTimeout("tcp", "127.0.0.1:445", time.Second); err == nil {
				c.Close()
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// mountd อ่านค่าใหม่เบื้องหลังโดยไม่มีสัญญาณบอกว่าเสร็จ (วัดได้ราว 0.1 วินาที)
	time.Sleep(500 * time.Millisecond)
	return nil
}

func (s *smbServer) running() bool {
	if s.cmd == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func (s *smbServer) startLocked() error {
	cmd := exec.Command("/bin/ksmbd.mountd", "--nodetach", "-C", smbConfPath, "-P", smbUserPath)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	s.cmd, s.done, s.want = cmd, done, true
	go func() {
		cmd.Wait()
		close(done)
		time.Sleep(3 * time.Second)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.want && s.cmd == cmd { // ตายเอง ไม่ได้ถูกสั่งหยุด
			logf("ksmbd.mountd died, restarting")
			s.startLocked()
		}
	}()
	return nil
}

func (s *smbServer) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *smbServer) stopLocked() {
	s.want = false
	if s.cmd == nil {
		return
	}
	if err := run(15*time.Second, "/bin/ksmbd.control", "--shutdown"); err != nil {
		logf("stopping ksmbd: %v", err)
	}
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		s.cmd.Process.Kill()
		<-s.done
	}
	s.cmd = nil
	if hosted != nil {
		os.Remove(bootDir + "/" + smbMarker)
	}
}
