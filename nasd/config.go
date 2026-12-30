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
	NTHash string `json:"nt_hash"` // base64 of the MD4, as SMB needs it
	VPN    bool   `json:"vpn"`     // may open files over VPN
}

// Share: when both lists are empty, every user with a password can edit
type Share struct {
	Name    string   `json:"name"`
	Users   []string `json:"users"`             // can edit
	Readers []string `json:"readers,omitempty"` // can only view
	Limit   uint64   `json:"limit,omitempty"`   // bytes, 0 = no limit, see quota.go
}

func (s Share) open() bool { return len(s.Users)+len(s.Readers) == 0 }

func (s Share) canWrite(name string) bool { return s.open() || slices.Contains(s.Users, name) }

func (s Share) canRead(name string) bool { return s.canWrite(name) || slices.Contains(s.Readers, name) }

// nobodyMark can never be a user name. Version 0.9 and older don't know readers and take an empty users list as everyone can edit.
// It fills the empty list in the file, so after going back to an old version nobody can open the share, instead of everybody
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
	if len(s.Readers) > 0 { // if readers is gone because an old version saved the file, keep the mark so the share stays closed
		s.Users = slices.DeleteFunc(s.Users, func(u string) bool { return u == nobodyMark })
	}
	return nil
}

type VPNConfig struct {
	Enabled bool   `json:"enabled"`
	Server  string `json:"server,omitempty"` // empty = Tailscale
	HTTPS   bool   `json:"https,omitempty"`  // get a certificate for the phone app
}

type Config struct {
	AdminSalt []byte       `json:"admin_salt,omitempty"`
	AdminHash []byte       `json:"admin_hash,omitempty"`
	Pool      string       `json:"pool,omitempty"` // Btrfs UUID
	File      string       `json:"file,omitempty"` // the pool is in this file on the host Linux
	Users     []User       `json:"users"`
	Shares    []Share      `json:"shares"`
	VPN       VPNConfig    `json:"vpn"`
	Notify    NotifyConfig `json:"notify"`
	Net       NetConfig    `json:"net"`
	Wifi      WifiConfig   `json:"wifi,omitzero"`
	Backup    BackupKey    `json:"backup,omitzero"`
	TOTP      TOTPConfig   `json:"totp,omitzero"`
	Watch     string       `json:"watch,omitempty"` // URL of the service that watches whether the NAS is alive, see heartbeat.go
	UPS       UPSConfig    `json:"ups,omitzero"`
	Links     LinkConfig   `json:"links,omitzero"`
	Name      string       `json:"name,omitempty"`     // empty = TinyNAS
	Lang      string       `json:"lang,omitempty"`     // empty = English, see i18n.go
	NoCheck   bool         `json:"no_check,omitempty"` // don't look for new versions
}

// clone returns a copy that can be edited without touching the original
func (c Config) clone() Config {
	c.Users = slices.Clone(c.Users)
	c.Shares = slices.Clone(c.Shares)
	return c
}

// loadConfig reads the main file, or the spare one if it is missing or damaged (power cut while writing).
// It returns an error when files exist but none can be read, so the system doesn't start the first setup by itself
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

// writeSync writes a file and waits until it is really on the disk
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

// replaceFile gets the new file onto the disk first, then swaps the names
func replaceFile(p string, b []byte) error {
	if err := writeSync(p+".new", b); err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}

// saveConfig is like replaceFile but keeps the previous settings as .bak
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
		return errors.New("The password must be 8-128 characters long")
	}
	return nil
}

var userRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)

func checkUserName(s string) error {
	if !userRe.MatchString(s) {
		return errors.New("User names can only use a-z 0-9 _ -, must start with a letter, and can be up to 31 characters")
	}
	if s == "root" || s == "nas" || s == "nobody" {
		return errors.New("This user name is reserved")
	}
	return nil
}

// checkShareName accepts any script, such as Thai, but not characters with a meaning in paths or in ksmbd.conf
func checkShareName(s string) error {
	bad := errors.New("Share names can only use letters, numbers, spaces, _ and -, up to 60 bytes (about 20 Thai letters)")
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
		return errors.New("This share name is reserved")
	}
	return nil
}
