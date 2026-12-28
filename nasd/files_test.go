package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func filesReq(a *App, method, path, body, typ, cookie, remote string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host, r.RemoteAddr = "192.168.1.5", remote+":999"
	r.Header.Set("Content-Type", typ)
	r.Header.Set("Cookie", cookie)
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	return w
}

func TestFilesAccess(t *testing.T) {
	const js, lan, vpn = "application/json", "192.168.1.9", "100.64.0.7"
	a := testApp()
	a.cfg.putUser("ann", "password1")
	a.cfg.putUser("bob", "password2")
	a.cfg.Shares = []Share{{Name: "docs"}, {Name: "bobs", Users: []string{"bob"}}}
	for _, p := range []string{"GET me", "GET list?share=docs", "GET get?share=docs&path=x", "POST mkdir", "POST rename", "POST delete"} {
		m, u, _ := strings.Cut(p, " ")
		if w := filesReq(a, m, "/api/files/"+u, "{}", js, "", lan); w.Code != 401 {
			t.Error(p, w.Code)
		}
	}
	if w := filesReq(a, "POST", "/api/files/put?share=docs&name=x", "x", "application/octet-stream", "", lan); w.Code != 401 {
		t.Error("put", w.Code)
	}
	if w := filesReq(a, "POST", "/api/files/put?share=docs&name=x", "x", "text/plain", "", lan); w.Code != 415 {
		t.Error("a form from another website must not pass", w.Code)
	}
	login := func(name, pw, from string) string {
		w := filesReq(a, "POST", "/api/files/login", `{"name":"`+name+`","password":"`+pw+`"}`, js, "", from)
		return strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	}
	if login("ann", "", lan) != "" || login("", "", lan) != "" || login("ghost", "", lan) != "" || login("ann", "password2", lan) != "" {
		t.Fatal("got in but should not")
	}
	if login("ann", "password1", vpn) != "" {
		t.Fatal("without VPN rights, no sign-in over VPN")
	}
	c := login(" Ann", "password1", lan)
	me := func(from string) int { return filesReq(a, "GET", "/api/files/me", "", "", c, from).Code }
	if c == "" || me(lan) != 200 || me(vpn) != 401 {
		t.Fatal("a session from home must not work over VPN without the right")
	}
	if a.cfg.setUserVPN("ann", true); me(vpn) != 200 {
		t.Fatal("must work after the right is given")
	}
	if w := filesReq(a, "GET", "/api/files/me", "", "", c, lan); strings.Contains(w.Body.String(), "bobs") {
		t.Fatal(w.Body)
	}
	if w := filesReq(a, "GET", "/api/status", "", "", strings.Replace(c, "u=", "s=", 1), lan); w.Code != 401 {
		t.Fatal("a user token must not work as admin")
	}
	if w := filesReq(a, "GET", "/api/files/list?share=docs", "", "", c, lan); w.Code != 400 || !strings.Contains(w.Body.String(), "isn't ready yet") {
		t.Fatal("disk not open yet, must not write to memory", w.Body)
	}
	if a.cfg.putUser("ann", "password9"); me(lan) != 401 {
		t.Fatal("changing the password must sign out")
	}
}

func TestReceiveFile(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("must be root to change file owners")
	}
	d := t.TempDir()
	os.Mkdir(d+"/s", 0755)
	os.WriteFile(d+"/secret", []byte("top"), 0600)
	os.Symlink("..", d+"/s/up")
	root, _ := os.OpenRoot(d + "/s")
	put := func(dir, name, body string, size int64) (string, error) {
		return receiveFile(root, dir, name, strings.NewReader(body), size, "1700000000000")
	}
	for i, want := range []string{"a.jpg", "a (2).jpg", "a (3).jpg"} {
		if got, err := put(".", "a.jpg", string(rune('0'+i)), 1); got != want || err != nil {
			t.Fatal(got, err)
		}
	}
	if b, _ := os.ReadFile(d + "/s/a.jpg"); string(b) != "0" {
		t.Fatal("the first file was overwritten")
	}
	if _, err := put(".", "short", "abc", 9); err == nil {
		t.Fatal("an incomplete file must not pass")
	}
	if _, err := put("up", "x", "abc", 3); err == nil {
		t.Fatal("symlink out of the share")
	}
	if _, _, err := listDir(root, "up", false); err == nil {
		t.Fatal("could read outside the share")
	}
	if got, _ := put(".", "../../etc/x", "abc", 3); strings.Contains(got, "/") || got == "" {
		t.Fatal(got)
	}
	ents, _ := os.ReadDir(d + "/s")
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), uploadPrefix) {
			t.Fatal("temporary file left behind")
		}
	}
	if err := renameTo(root, "a.jpg", "a (2).jpg"); err == nil {
		t.Fatal("rename overwrote a file")
	}
	if err := renameTo(root, "a.jpg", "../b.jpg"); err == nil {
		t.Fatal("could move out of the share")
	}
	if makeDir(root, ".", "one") != nil || makeDir(root, ".", "one") == nil || makeDir(root, ".", "two") != nil || renameTo(root, "one", "two") == nil || renameTo(root, "one", "three") != nil {
		t.Fatal("folder")
	}
	if err := root.RemoveAll("up"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d + "/secret"); err != nil {
		t.Fatal("deleting a symlink deleted its target")
	}
	old := d + "/s/" + uploadPrefix + "OLD"
	os.WriteFile(old, nil, 0600)
	os.Chtimes(old, time.Now(), time.Now().Add(-72*time.Hour))
	l, _, _ := listDir(root, ".", false)
	if _, err := os.Stat(old); err == nil || len(l) < 4 {
		t.Fatal("old partial files must be cleaned up", l)
	}
}

func TestFileNamesAndHeaders(t *testing.T) {
	for _, n := range []string{"", ".", "..", ".x", "a/b", `a\b`, "a:b", "a\nb", "x.", " x", strings.Repeat("ก", 90)} {
		if checkFileName(n) == nil {
			t.Errorf("%q", n)
		}
		if g := tidyName(n); checkFileName(g) != nil {
			t.Errorf("%q -> %q", n, g)
		}
	}
	if g := numbered(strings.Repeat("ก", 84)+".jpeg", 12); len(g) > 255 || !strings.HasSuffix(g, " (12).jpeg") || strings.ContainsRune(g, '\uFFFD') {
		t.Error(g)
	}
	for name, inline := range map[string]bool{"a.JPG": true, "a.pdf": true, "a.html": false, "a.svg": false, "a.xhtml": false, "a": false, "a.txt": true} {
		h := http.Header{}
		fileHeaders(h, name, false)
		if strings.HasPrefix(h.Get("Content-Disposition"), "inline") != inline || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Error(name, h)
		}
	}
	h := http.Header{}
	if fileHeaders(h, "รูป \"1\"\r\nX: y.jpg", true); strings.ContainsAny(h.Get("Content-Disposition"), "\r\n") {
		t.Error(h)
	}
	if !bytes.Contains(filesHTML, []byte("textContent")) || bytes.Contains(filesHTML, []byte("innerHTML")) {
		t.Error("the files page must not use innerHTML")
	}
}

func TestMoveFiles(t *testing.T) {
	d := t.TempDir()
	for _, p := range []string{"a/ชั้นใน", "a/v1.2", "b/v1.2", "b/x/v1.2"} {
		os.MkdirAll(d+"/"+p, 0755)
	}
	w := func(p, s string) { os.WriteFile(d+"/"+p, []byte(s), 0644) }
	r := func(p string) string { b, _ := os.ReadFile(d + "/" + p); return string(b) }
	w("a/1.txt", "one")
	w("a/2.txt", "two")
	w("b/2.txt", "keep")
	w("a/v1.2/in", "in")
	w("secret", "top")
	os.Symlink("..", d+"/a/up")
	a, _ := os.OpenRoot(d + "/a")
	b, _ := os.OpenRoot(d + "/b")
	got, err := moveAll(a, []string{"1.txt", "2.txt", "v1.2"}, b, ".", 1<<40)
	if err != nil || len(got) != 3 || got[0].Name != "1.txt" || got[1].Name != "2 (2).txt" || got[2].Name != "v1.2 (2)" {
		t.Fatal(got, err)
	}
	if r("b/1.txt") != "one" || r("b/2.txt") != "keep" || r("b/2 (2).txt") != "two" || r("b/v1.2 (2)/in") != "in" || r("a/1.txt") != "" {
		t.Fatal("moved wrongly or overwrote something")
	}
	for _, c := range []struct {
		why, dir string
		paths    []string
	}{
		{"same place", ".", []string{"1.txt"}}, {"same place through a subpath", "x", []string{"x/v1.2"}}, {"into itself", "x", []string{"x"}}, {"into a deeper folder of itself", "x/v1.2", []string{"x"}},
		{"no such destination", "none", []string{"1.txt"}}, {"destination is a file", "2.txt", []string{"1.txt"}}, {"the share itself", "x", []string{"."}}, {"the share itself", "x", []string{""}},
		{"out of the share", "x", []string{"../secret"}}, {"no such file", "x", []string{"none"}}, {"nothing chosen", "x", nil}, {"one bad path", "x", []string{"1.txt", "../secret"}},
	} {
		if got, err := moveAll(b, c.paths, b, c.dir, 1<<40); err == nil {
			t.Error(c.why, got)
		}
	}
	if r("b/1.txt") != "one" || r("secret") != "top" {
		t.Fatal("a refused command must not touch files")
	}
	if _, err := moveAll(b, []string{"1.txt"}, a, "up", 1<<40); err == nil {
		t.Fatal("destination is a link out of the share")
	}
	if _, err := moveAll(a, []string{"up/secret"}, b, ".", 1<<40); err == nil {
		t.Fatal("source goes through a link out of the share")
	}
	if _, err := moveAll(b, []string{"1.txt", "none"}, a, ".", 1<<40); err == nil || !strings.Contains(err.Error(), "1 of 2") || r("a/1.txt") != "one" {
		t.Fatal(err)
	}
}

func TestDescribe(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(d+"/s/p/q", 0755)
	os.WriteFile(d+"/big", make([]byte, 9000), 0644)
	os.WriteFile(d+"/s/p/a", make([]byte, 100), 0644)
	os.WriteFile(d+"/s/p/q/b", make([]byte, 20), 0644)
	os.WriteFile(d+"/s/p/.c", make([]byte, 3), 0644)
	os.WriteFile(d+"/s/p/"+uploadPrefix+"x", make([]byte, 5000), 0644)
	os.Symlink(d, d+"/s/p/out")
	os.Symlink("q", d+"/s/p/in")
	root, _ := os.OpenRoot(d + "/s")
	no := func() bool { return false }
	i, err := describe(context.Background(), root, "p", no)
	if err != nil || !i.Dir || i.Size != 123 || i.Files != 3 || i.Dirs != 1 || i.Hidden != 1 || i.Partial || i.MTime == 0 {
		t.Fatalf("%+v %v", i, err)
	}
	if i, err := describe(context.Background(), root, "p/a", no); err != nil || i.Dir || i.Size != 100 {
		t.Fatalf("%+v %v", i, err)
	}
	if i, err := describe(context.Background(), root, "p", func() bool { return true }); err != nil || !i.Partial {
		t.Fatalf("must stop counting when the NAS shuts down %+v %v", i, err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if _, err := describe(ctx, root, "p", no); err == nil {
		t.Fatal("must stop when the user closes the window")
	}
	if _, err := describe(context.Background(), root, "p/out", no); err == nil {
		t.Fatal("link out of the share")
	}
}

// the server must refuse every command that changes files, not only hide the buttons
func TestReadOnlyUser(t *testing.T) {
	const js, lan = "application/json", "192.168.1.9"
	a := testApp()
	a.cfg.putUser("ann", "password1")
	a.cfg.Shares = []Share{{Name: "mine"}, {Name: "look", Readers: []string{"ann"}}, {Name: "no", Users: []string{nobodyMark}}}
	w := filesReq(a, "POST", "/api/files/login", `{"name":"ann","password":"password1"}`, js, "", lan)
	c := strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	if w := filesReq(a, "GET", "/api/files/me", "", "", c, lan); !strings.Contains(w.Body.String(), `"shares":["mine","look"]`) || !strings.Contains(w.Body.String(), `"view":["look"]`) {
		t.Fatal(w.Body)
	}
	// the pool isn't open in this test, so requests that pass the access check get "isn't ready yet"
	for _, p := range []string{"list", "get", "info"} {
		if w := filesReq(a, "GET", "/api/files/"+p+"?share=look&path=x", "", "", c, lan); !strings.Contains(w.Body.String(), "isn't ready yet") {
			t.Error(p, w.Body)
		}
		if w := filesReq(a, "GET", "/api/files/"+p+"?share=no&path=x", "", "", c, lan); !strings.Contains(w.Body.String(), "don't have access") {
			t.Error(p, w.Body)
		}
	}
	for _, p := range []string{"mkdir", "rename", "delete", "move"} {
		if w := filesReq(a, "POST", "/api/files/"+p, `{"share":"look","path":"x","name":"y","paths":["x"],"to":"mine"}`, js, c, lan); w.Code != 400 || !strings.Contains(w.Body.String(), "only view") {
			t.Error(p, w.Code, w.Body)
		}
	}
	if w := filesReq(a, "POST", "/api/files/put?share=look&name=x", "x", "application/octet-stream", c, lan); w.Code != 400 || !strings.Contains(w.Body.String(), "only view") {
		t.Error("put", w.Code, w.Body)
	}
	for share, why := range map[string]string{"look": "only view", "no": "don't have access", "": "don't have access"} {
		if _, err := a.openFor(a.cfg.Users[0], share, true); err == nil || !strings.Contains(err.Error(), why) {
			t.Error(share, err)
		}
	}
}
