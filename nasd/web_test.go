package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testApp() *App {
	a := newApp()
	a.fatal = ""
	a.save = func(Config) error { return nil }
	a.app.save = nil
	return a
}

func call(a *App, method, path, body, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "192.168.1.5"
	r.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	return w
}

func TestEveryPostNeedsLogin(t *testing.T) {
	a := testApp()
	for _, p := range []string{"logout", "admin", "pool", "pool/import", "pool/replace", "pool/raid", "pool/forget", "share", "share/delete", "user", "user/delete", "user/vpn", "vpn", "vpn/logout", "power",
		"snapshot/create", "snapshot/delete", "snapshot/restore", "scrub", "pool/clearerrors", "health", "notify", "notify/test", "net", "update/switch"} {
		if w := call(a, "POST", "/api/"+p, "{}", ""); w.Code != http.StatusUnauthorized {
			t.Error(p, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/api/update", strings.NewReader("x"))
	r.Host = "192.168.1.5"
	r.Header.Set("Content-Type", "application/octet-stream")
	w := httptest.NewRecorder()
	if a.handler().ServeHTTP(w, r); w.Code != http.StatusUnauthorized {
		t.Error("update", w.Code)
	}
	for _, p := range []string{"status", "snapshots", "snapshots/browse?snap=x&share=y"} {
		if w := call(a, "GET", "/api/"+p, "", ""); w.Code != http.StatusUnauthorized {
			t.Error(p, w.Code)
		}
	}
}

func TestSetupOnlyOnceAndLogin(t *testing.T) {
	a := testApp()
	a.fatal = "isn't ready yet"
	if call(a, "POST", "/api/setup", `{"password":"longenough"}`, "").Code == 200 {
		t.Fatal("no setup while the system isn't ready")
	}
	a.fatal = ""
	w := call(a, "POST", "/api/setup", `{"password":"longenough"}`, "")
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	c := strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	if call(a, "POST", "/api/setup", `{"password":"attacker1"}`, "").Code == 200 {
		t.Fatal("setup worked twice")
	}
	if call(a, "POST", "/api/login", `{"password":"nope nope"}`, "").Code == 200 {
		t.Fatal("signed in with a wrong password")
	}
	if w := call(a, "POST", "/api/user", `{"name":"ann","password":"password1"}`, c); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := call(a, "GET", "/api/status", "", c); w.Code != 200 || strings.Contains(w.Body.String(), "nt_hash") || strings.Contains(w.Body.String(), a.cfg.Users[0].NTHash) {
		t.Fatal("the status must not contain hashes", w.Body)
	}
}

func TestSaveFailureChangesNothing(t *testing.T) {
	a := testApp()
	a.save = func(Config) error { return http.ErrAbortHandler }
	if a.update(false, func(c *Config) error { return c.putUser("ann", "password1") }) == nil || len(a.cfg.Users) != 0 {
		t.Fatal("could not save but the value changed")
	}
}

func TestLastUserOfShare(t *testing.T) {
	var c Config
	c.putUser("ann", "password1")
	c.putUser("bob", "password1")
	c.putShare(Share{Name: "mine", Users: []string{"ann"}})
	c.putShare(Share{Name: "both", Users: []string{"ann", "bob"}})
	d := c.clone()
	if d.deleteUser("ann") == nil {
		t.Fatal("the share would become open to everyone")
	}
	d = c.clone()
	if err := d.deleteUser("bob"); err != nil || len(d.Shares[1].Users) != 1 || len(c.Shares[1].Users) != 2 {
		t.Fatal(err, d, c)
	}
	if _, err := c.putShare(Share{Name: "MINE"}); err == nil {
		t.Fatal("same name in other letter case")
	}
	if _, err := c.putShare(Share{Name: "x", Users: []string{"ghost"}}); err == nil {
		t.Fatal("no such user")
	}
	if _, err := c.putShare(Share{Name: "x", Readers: []string{"ghost"}}); err == nil {
		t.Fatal("no such user")
	}
	if _, err := c.putShare(Share{Name: "x", Users: []string{"ann"}, Readers: []string{"ann"}}); err == nil {
		t.Fatal("one person with two kinds of access")
	}
	c.putShare(Share{Name: "mine", Readers: []string{"ann"}})
	c.putShare(Share{Name: "both", Users: []string{"ann"}, Readers: []string{"bob"}})
	d = c.clone()
	if d.deleteUser("ann") == nil {
		t.Fatal("the only viewer of a share: deleting them would open it to everyone")
	}
	d = c.clone()
	if err := d.deleteUser("bob"); err != nil || len(d.Shares[1].Readers) != 0 || len(c.Shares[1].Readers) != 1 || !d.Shares[1].canWrite("ann") {
		t.Fatal(err, d, c)
	}
}

func TestUserVPNDefaultsOffAndSurvivesPasswordChange(t *testing.T) {
	var c Config
	c.putUser("ann", "password1")
	c.putUser("bob", "password1")
	if smbVPNUsers(c) != "" {
		t.Fatal("by default VPN sign-in must not work")
	}
	c.setUserVPN("ann", true)
	c.putUser("ann", "password2")
	if smbVPNUsers(c) != "ann\n" || c.setUserVPN("ghost", true) == nil {
		t.Fatal(smbVPNUsers(c))
	}
}

func TestHost(t *testing.T) {
	for h, want := range map[string]bool{"192.168.1.5": true, "192.168.1.5:80": true, "tinynas": true, "TinyNAS.local": true, "evil.com": false, "tinynas.evil.com": false, "": false,
		"tinynas-1.tail1234.ts.net": true, "tinynas-1": true, "other.tail1234.ts.net": false} {
		if hostOK(h, "tinynas-1.tail1234.ts.net") != want {
			t.Error(h)
		}
	}
}
