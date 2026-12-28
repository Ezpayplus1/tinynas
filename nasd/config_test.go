package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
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
		t.Fatal("must fall back to the backup file", got, err)
	}
	// the main file is damaged, it must not replace a good spare file
	os.WriteFile(p+".new", []byte("x"), 0600)
	if got, _ := loadConfig(d); got.Pool != "a" {
		t.Fatal(got)
	}
	os.WriteFile(p+".bak", nil, 0600)
	if _, err := loadConfig(d); err == nil {
		t.Fatal("when every file is damaged it must be an error, not a first setup")
	}
}

func TestReplaceFileKeepsTheOldOneOnAFullDisk(t *testing.T) {
	p := filepath.Join(t.TempDir(), "links.json")
	if err := replaceFile(p, []byte("good")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/full", p+".new"); err != nil {
		t.Fatal(err)
	}
	err := replaceFile(p, []byte("new"))
	if fi, serr := os.Lstat(p); err == nil || serr != nil || !fi.Mode().IsRegular() || fi.Size() != 4 {
		t.Errorf("%v, the old file was replaced", err)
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
		t.Fatal("must be refused")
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
			t.Errorf("must refuse share %q", s)
		}
	}
	for _, s := range []string{"", "Root", "root", "a:b", "a b", "a,b", "a\n", "@x", "nas"} {
		if checkUserName(s) == nil {
			t.Errorf("must refuse user %q", s)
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
		!strings.Contains(all, "path = /data/all\n") || strings.Contains(got, "guest ok = yes") || strings.Contains(got, "read only = yes") {
		t.Error(got)
	}
	got = smbConf(Config{Shares: []Share{{Name: "mix", Users: []string{"ann"}, Readers: []string{"bob", "cat"}}, {Name: "look", Readers: []string{"bob"}}}})
	mix, look, _ := strings.Cut(got, "[look]")
	if !strings.Contains(mix, "read only = yes\n") || !strings.Contains(mix, "valid users = ann, bob, cat\n") || !strings.Contains(mix, "write list = ann\n") ||
		!strings.Contains(look, "read only = yes\n") || !strings.Contains(look, "valid users = bob\n") || strings.Contains(look, "write list") || strings.Contains(got, "read only = no") {
		t.Error(got)
	}
}

func TestShareAccess(t *testing.T) {
	all, mix := Share{}, Share{Users: []string{"ann"}, Readers: []string{"bob"}}
	look, shut := Share{Readers: []string{"bob"}}, Share{Users: []string{nobodyMark}}
	for _, c := range []struct {
		s    Share
		who  string
		r, w bool
	}{{all, "ann", true, true}, {mix, "ann", true, true}, {mix, "bob", true, false}, {mix, "cat", false, false},
		{look, "bob", true, false}, {look, "ann", false, false}, {shut, "ann", false, false}} {
		if c.s.canRead(c.who) != c.r || c.s.canWrite(c.who) != c.w {
			t.Errorf("%+v %s", c.s, c.who)
		}
	}
}

// version 0.9 and older don't know readers and take empty users as everyone can edit, so going back must not open a share further
func TestReadersSurviveOldVersions(t *testing.T) {
	type oldShare struct {
		Name  string   `json:"name"`
		Users []string `json:"users"`
	}
	b, err := json.Marshal(Config{Shares: []Share{{Name: "look", Readers: []string{"bob"}}, {Name: "mix", Users: []string{"ann"}, Readers: []string{"bob"}}, {Name: "all"}}})
	if err != nil {
		t.Fatal(err)
	}
	var old struct{ Shares []oldShare }
	var now Config
	if json.Unmarshal(b, &old) != nil || json.Unmarshal(b, &now) != nil {
		t.Fatal(string(b))
	}
	if len(old.Shares[0].Users) == 0 || checkUserName(old.Shares[0].Users[0]) == nil || len(old.Shares[1].Users) != 1 || len(old.Shares[2].Users) != 0 {
		t.Fatal("an old version opens more than what was set", string(b))
	}
	if s := now.Shares[0]; len(s.Users) != 0 || !s.canRead("bob") || s.canWrite("bob") || s.canRead("ann") {
		t.Fatal(string(b), now)
	}
	// an old version saved the file, then back to this one: readers is gone. The share must be closed, not open to everyone
	b, _ = json.Marshal(old)
	now = Config{}
	if err := json.Unmarshal(bytes.ReplaceAll(b, []byte(`"Shares"`), []byte(`"shares"`)), &now); err != nil || len(now.Shares) != 3 || now.Shares[0].canRead("bob") || now.Shares[0].canRead("ann") {
		t.Fatal(err, string(b), now)
	}
}
