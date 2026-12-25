package main

import (
	"bytes"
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
		t.Error("ฟอร์มจากเว็บอื่นต้องไม่ผ่าน", w.Code)
	}
	login := func(name, pw, from string) string {
		w := filesReq(a, "POST", "/api/files/login", `{"name":"`+name+`","password":"`+pw+`"}`, js, "", from)
		return strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	}
	if login("ann", "", lan) != "" || login("", "", lan) != "" || login("ghost", "", lan) != "" || login("ann", "password2", lan) != "" {
		t.Fatal("เข้าได้ทั้งที่ไม่ควร")
	}
	if login("ann", "password1", vpn) != "" {
		t.Fatal("ยังไม่เปิดสิทธิ์ VPN ห้ามเข้าผ่าน VPN")
	}
	c := login(" Ann", "password1", lan)
	me := func(from string) int { return filesReq(a, "GET", "/api/files/me", "", "", c, from).Code }
	if c == "" || me(lan) != 200 || me(vpn) != 401 {
		t.Fatal("เซสชันจากในบ้านต้องใช้ผ่าน VPN ไม่ได้ถ้าไม่มีสิทธิ์")
	}
	if a.cfg.setUserVPN("ann", true); me(vpn) != 200 {
		t.Fatal("เปิดสิทธิ์แล้วต้องใช้ได้")
	}
	if w := filesReq(a, "GET", "/api/files/me", "", "", c, lan); strings.Contains(w.Body.String(), "bobs") {
		t.Fatal(w.Body)
	}
	if w := filesReq(a, "GET", "/api/status", "", "", strings.Replace(c, "u=", "s=", 1), lan); w.Code != 401 {
		t.Fatal("โทเคนผู้ใช้ต้องใช้เป็นผู้ดูแลไม่ได้")
	}
	if w := filesReq(a, "GET", "/api/files/list?share=docs", "", "", c, lan); w.Code != 400 || !strings.Contains(w.Body.String(), "ยังไม่พร้อม") {
		t.Fatal("ยังไม่เปิดดิสก์ ห้ามเขียนลงแรม", w.Body)
	}
	if a.cfg.putUser("ann", "password9"); me(lan) != 401 {
		t.Fatal("เปลี่ยนรหัสแล้วต้องหลุด")
	}
}

func TestReceiveFile(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("ต้องเป็น root เพื่อเปลี่ยนเจ้าของไฟล์")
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
		t.Fatal("ไฟล์แรกถูกทับ")
	}
	if _, err := put(".", "short", "abc", 9); err == nil {
		t.Fatal("ไฟล์ไม่ครบต้องไม่ผ่าน")
	}
	if _, err := put("up", "x", "abc", 3); err == nil {
		t.Fatal("symlink ออกนอกแชร์")
	}
	if _, _, err := listDir(root, "up"); err == nil {
		t.Fatal("อ่านนอกแชร์ได้")
	}
	if got, _ := put(".", "../../etc/x", "abc", 3); strings.Contains(got, "/") || got == "" {
		t.Fatal(got)
	}
	ents, _ := os.ReadDir(d + "/s")
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), uploadPrefix) {
			t.Fatal("เหลือไฟล์ชั่วคราว")
		}
	}
	if err := renameTo(root, "a.jpg", "a (2).jpg"); err == nil {
		t.Fatal("เปลี่ยนชื่อทับได้")
	}
	if err := renameTo(root, "a.jpg", "../b.jpg"); err == nil {
		t.Fatal("ย้ายออกนอกแชร์ได้")
	}
	if makeDir(root, ".", "one") != nil || makeDir(root, ".", "one") == nil || makeDir(root, ".", "two") != nil || renameTo(root, "one", "two") == nil || renameTo(root, "one", "three") != nil {
		t.Fatal("โฟลเดอร์")
	}
	if err := root.RemoveAll("up"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d + "/secret"); err != nil {
		t.Fatal("ลบ symlink แล้วไฟล์ปลายทางหาย")
	}
	old := d + "/s/" + uploadPrefix + "OLD"
	os.WriteFile(old, nil, 0600)
	os.Chtimes(old, time.Now(), time.Now().Add(-72*time.Hour))
	l, _, _ := listDir(root, ".")
	if _, err := os.Stat(old); err == nil || len(l) < 4 {
		t.Fatal("ไฟล์ค้างเก่าต้องถูกเก็บกวาด", l)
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
		t.Error("หน้าไฟล์ต้องไม่ใช้ innerHTML")
	}
}
