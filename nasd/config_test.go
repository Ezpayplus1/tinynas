package main

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestConfigSurvivesTornWrite(t *testing.T) {
	d := t.TempDir()
	a := Config{Pool: "a", Users: []User{}, Shares: []Share{}}
	b := Config{Pool: "b", Users: []User{}, Shares: []Share{}}
	for _, c := range []Config{a, b} {
		if err := saveConfig(d, c); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := loadConfig(d); err != nil || !reflect.DeepEqual(got, b) {
		t.Fatal(got, err)
	}
	p := filepath.Join(d, configName)
	os.WriteFile(p, []byte(`{"pool":`), 0600)
	if got, err := loadConfig(d); err != nil || got.Pool != "a" {
		t.Fatal("ต้องกลับไปใช้ไฟล์สำรอง", got, err)
	}
	// ไฟล์หลักเสีย ต้องไม่ทับไฟล์สำรองที่ยังดี
	os.WriteFile(p+".new", []byte("x"), 0600)
	if got, _ := loadConfig(d); got.Pool != "a" {
		t.Fatal(got)
	}
	os.WriteFile(p+".bak", nil, 0600)
	if _, err := loadConfig(d); err == nil {
		t.Fatal("ไฟล์เสียทั้งหมดต้องเป็น error ไม่ใช่เริ่มตั้งค่าใหม่")
	}
}

func TestConfigEmptyIsFirstRun(t *testing.T) {
	if c, err := loadConfig(t.TempDir()); err != nil || c.AdminHash != nil {
		t.Fatal(c, err)
	}
}

func TestAdminPassword(t *testing.T) {
	var c Config
	if c.adminOK("") || c.setAdmin("short") == nil {
		t.Fatal("ต้องปฏิเสธ")
	}
	if err := c.setAdmin("correct horse"); err != nil || !c.adminOK("correct horse") || c.adminOK("wrong horse!") {
		t.Fatal(err)
	}
}

func TestNames(t *testing.T) {
	for _, s := range []string{"photos", "รูปครอบครัว", "My Docs", "a_b-1"} {
		if err := checkShareName(s); err != nil {
			t.Error(s, err)
		}
	}
	for _, s := range []string{"", "..", "../etc", "a/b", "a\nb", "x]", "[x", "global", "IPC$", " a", "a.", "-x", "a%u", strings.Repeat("ก", 21)} {
		if checkShareName(s) == nil {
			t.Errorf("ต้องปฏิเสธแชร์ %q", s)
		}
	}
	for _, s := range []string{"", "Root", "root", "a:b", "a b", "a,b", "a\n", "@x", "nas"} {
		if checkUserName(s) == nil {
			t.Errorf("ต้องปฏิเสธผู้ใช้ %q", s)
		}
	}
}

func TestMD4(t *testing.T) {
	for in, want := range map[string]string{
		"":               "31d6cfe0d16ae931b73c59d7e0c089c0",
		"message digest": "d9130a8164549fe818874806e1c7014b",
		"12345678901234567890123456789012345678901234567890123456789012345678901234567890": "e33b4ddc9c38f2199c3e7b164fcc0536",
	} {
		h := md4([]byte(in))
		if hex.EncodeToString(h[:]) != want {
			t.Errorf("md4(%q)=%x", in, h)
		}
	}
	if ntHash("password") != "iEb36u6PsRetBr3YMLdYbA==" { // 8846f7eaee8fb117ad06bdd830b7586c
		t.Error(ntHash("password"))
	}
}

func TestSmbConf(t *testing.T) {
	got := smbConf(Config{Shares: []Share{{Name: "all"}, {Name: "mine", Users: []string{"ann", "bob"}}}})
	all, mine, _ := strings.Cut(got, "[mine]")
	if strings.Contains(all, "valid users") || !strings.Contains(mine, "valid users = ann, bob\n") ||
		!strings.Contains(all, "path = /data/all\n") || strings.Contains(got, "guest ok = yes") {
		t.Error(got)
	}
}
