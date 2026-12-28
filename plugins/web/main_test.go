package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSite(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(dir+"/บล็อก", 0755)
	os.MkdirAll(dir+"/.git", 0755)
	os.MkdirAll(dir+"/.well-known", 0755)
	os.MkdirAll(dir+"/empty", 0755)
	for n, b := range map[string]string{"index.html": "home", "บล็อก/index.html": "blog", "a.css": "css", ".git/config": "secret", ".env": "secret", ".well-known/x": "wk"} {
		os.WriteFile(dir+"/"+n, []byte(b), 0644)
	}
	os.Symlink("/etc/passwd", dir+"/leak")
	root, _ := os.OpenRoot(dir)
	get := func(s site, p string) (int, string, string) {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest("GET", "http://x"+p, nil))
		return w.Code, w.Body.String(), w.Header().Get("Location")
	}
	s := site{root, false}
	for p, want := range map[string]string{"/": "home", "/%E0%B8%9A%E0%B8%A5%E0%B9%87%E0%B8%AD%E0%B8%81/": "blog", "/a.css": "css", "/index.html": "home", "/.well-known/x": "wk"} {
		if c, b, _ := get(s, p); c != 200 || b != want {
			t.Error(p, c, b)
		}
	}
	if c, _, l := get(s, "/empty?q=1"); c != 302 || l != "/empty/?q=1" {
		t.Error("folder", c, l)
	}
	if _, _, l := get(s, "//evil.com/.."); strings.HasPrefix(l, "//") {
		t.Error("led out of the website", l)
	}
	for _, p := range []string{"/.env", "/.git/config", "/leak", "/none", "/empty/", "/a.css/", "/../../etc/passwd", "/.well-known/../.env"} {
		if c, b, _ := get(s, p); c != 404 || strings.Contains(b, "secret") || strings.Contains(b, "root:") {
			t.Error(p, c, b)
		}
	}
	s.spa = true
	if c, b, _ := get(s, "/user/5"); c != 200 || b != "home" {
		t.Error("spa", c, b)
	}
	if c, _, _ := get(s, "/missing.js"); c != 404 {
		t.Error("a missing file in an spa", c)
	}
	os.WriteFile(dir+"/404.html", []byte("mine"), 0644)
	if c, b, _ := get(site{root, false}, "/none"); c != 404 || b != "mine" {
		t.Error("the website's 404", c, b)
	}
}
