package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const configName = "config.json"
const pbkdf2Iter = 600000

type User struct {
	Name   string `json:"name"`
	NTHash string `json:"nt_hash"` // base64 ของ MD4 ตามรูปแบบที่ SMB ต้องใช้
	VPN    bool   `json:"vpn"`     // เข้าไฟล์ผ่าน VPN ได้
}

// Share ถ้าไม่ระบุใครเลยทั้งสองรายชื่อ ผู้ใช้ทุกคนที่มีรหัสผ่านจะแก้ไขได้
type Share struct {
	Name    string   `json:"name"`
	Users   []string `json:"users"`             // แก้ไขได้
	Readers []string `json:"readers,omitempty"` // ดูได้อย่างเดียว
	Limit   uint64   `json:"limit,omitempty"`   // ไบต์ 0 = ไม่จำกัด ดู quota.go
}

func (s Share) open() bool { return len(s.Users)+len(s.Readers) == 0 }

func (s Share) canWrite(name string) bool { return s.open() || slices.Contains(s.Users, name) }

func (s Share) canRead(name string) bool { return s.canWrite(name) || slices.Contains(s.Readers, name) }

// nobodyMark ไม่มีทางเป็นชื่อผู้ใช้ รุ่น 0.9 และก่อนหน้าไม่รู้จัก readers และถือว่า users ว่างคือทุกคนแก้ไขได้
// จึงใส่ไว้แทนที่ว่างในไฟล์ เมื่อย้อนกลับไปรุ่นเก่าแชร์จะเข้าไม่ได้ แทนที่จะเปิดให้ทุกคน
const nobodyMark = "-"

func (s Share) MarshalJSON() ([]byte, error) {
	type plain Share
	if len(s.Users) == 0 && len(s.Readers) > 0 {
		s.Users = []string{nobodyMark}
	}
	return json.Marshal(plain(s))
}

func (s *Share) UnmarshalJSON(b []byte) error {
	type plain Share
	if err := json.Unmarshal(b, (*plain)(s)); err != nil {
		return err
	}
	if len(s.Readers) > 0 { // ถ้า readers หายไปเพราะรุ่นเก่าบันทึกทับ ต้องคงเครื่องหมายไว้ แชร์จึงยังปิดอยู่
		s.Users = slices.DeleteFunc(s.Users, func(u string) bool { return u == nobodyMark })
	}
	return nil
}

type VPNConfig struct {
	Enabled bool   `json:"enabled"`
	Server  string `json:"server,omitempty"` // ว่าง = Tailscale
	HTTPS   bool   `json:"https,omitempty"`  // ขอใบรับรองให้แอปบนมือถือ
}

type Config struct {
	AdminSalt []byte       `json:"admin_salt,omitempty"`
	AdminHash []byte       `json:"admin_hash,omitempty"`
	Pool      string       `json:"pool,omitempty"` // UUID ของ Btrfs
	File      string       `json:"file,omitempty"` // พูลอยู่ในไฟล์นี้ของ Linux เจ้าบ้าน
	Users     []User       `json:"users"`
	Shares    []Share      `json:"shares"`
	VPN       VPNConfig    `json:"vpn"`
	Notify    NotifyConfig `json:"notify"`
	Net       NetConfig    `json:"net"`
	Wifi      WifiConfig   `json:"wifi,omitzero"`
	Backup    BackupKey    `json:"backup,omitzero"`
	TOTP      TOTPConfig   `json:"totp,omitzero"`
	Watch     string       `json:"watch,omitempty"` // URL ของบริการที่เฝ้าดูว่า NAS ยังอยู่ ดู heartbeat.go
	UPS       UPSConfig    `json:"ups,omitzero"`
	Links     LinkConfig   `json:"links,omitzero"`
	NoCheck   bool         `json:"no_check,omitempty"` // ไม่ต้องดูว่ามีรุ่นใหม่
}

// clone คืนสำเนาที่แก้ได้โดยไม่กระทบของเดิม
func (c Config) clone() Config {
	c.Users = slices.Clone(c.Users)
	c.Shares = slices.Clone(c.Shares)
	return c
}

// loadConfig อ่านไฟล์หลัก ถ้าหายหรือเสีย (ไฟดับระหว่างเขียน) จะใช้ไฟล์สำรอง
// คืน error เมื่อมีไฟล์อยู่แต่อ่านไม่ได้เลย เพื่อไม่ให้ระบบเปิดโหมดตั้งค่าครั้งแรกเอง
func loadConfig(dir string) (Config, error) {
	var firstErr error
	for _, name := range []string{configName, configName + ".new", configName + ".bak"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var c Config
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err == nil {
			return c, nil
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", name, err)
		}
	}
	return Config{}, firstErr
}

// writeSync เขียนไฟล์แล้วรอจนลงดิสก์จริง
func writeSync(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// saveConfig เขียนไฟล์ใหม่ให้ลงดิสก์ก่อน แล้วจึงสลับชื่อ
func saveConfig(dir string, c Config) error {
	b, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return err
	}
	p := filepath.Join(dir, configName)
	if err := writeSync(p+".new", b); err != nil {
		return err
	}
	if _, err := loadOne(p); err == nil {
		if err := os.Rename(p, p+".bak"); err != nil {
			return err
		}
	}
	if err := os.Rename(p+".new", p); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func loadOne(p string) (c Config, err error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func hashAdmin(pw string, salt []byte) []byte {
	h, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		panic(err)
	}
	return h
}

func (c *Config) setAdmin(pw string) error {
	if err := checkPassword(pw); err != nil {
		return err
	}
	c.AdminSalt = make([]byte, 16)
	rand.Read(c.AdminSalt)
	c.AdminHash = hashAdmin(pw, c.AdminSalt)
	c.Backup = newBackupKey(pw)
	return nil
}

func (c Config) adminOK(pw string) bool {
	return len(c.AdminHash) == 32 && subtle.ConstantTimeCompare(hashAdmin(pw, c.AdminSalt), c.AdminHash) == 1
}

func checkPassword(pw string) error {
	if n := utf8.RuneCountInString(pw); !utf8.ValidString(pw) || n < 8 || n > 128 {
		return errors.New("รหัสผ่านต้องยาว 8-128 ตัวอักษร")
	}
	return nil
}

var userRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)

func checkUserName(s string) error {
	if !userRe.MatchString(s) {
		return errors.New("ชื่อผู้ใช้ใช้ได้เฉพาะ a-z 0-9 _ - ขึ้นต้นด้วยตัวอักษร ยาวไม่เกิน 31 ตัว")
	}
	if s == "root" || s == "nas" || s == "nobody" {
		return errors.New("ชื่อผู้ใช้นี้สงวนไว้")
	}
	return nil
}

// checkShareName รับภาษาไทยได้ แต่กันอักขระที่มีความหมายใน path และใน ksmbd.conf
func checkShareName(s string) error {
	bad := errors.New("ชื่อแชร์ใช้ได้เฉพาะตัวอักษร ตัวเลข เว้นวรรค _ - ยาวไม่เกิน 60 ไบต์ (ไทยประมาณ 20 ตัว)")
	if s == "" || len(s) > 60 || !utf8.ValidString(s) || s != strings.TrimSpace(s) || s[0] == '-' {
		return bad
	}
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != ' ' && r != '_' && r != '-' {
			return bad
		}
	}
	switch strings.ToLower(s) {
	case "global", "homes", "printers", "ipc":
		return errors.New("ชื่อแชร์นี้สงวนไว้")
	}
	return nil
}
