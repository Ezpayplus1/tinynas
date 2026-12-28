package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDAV(t *testing.T) {
	base := t.TempDir()
	s := shares{}
	for _, n := range []string{"รูป", "ลับ"} {
		os.Mkdir(base+"/"+n, 0755)
		s[n], _ = os.OpenRoot(base + "/" + n)
	}
	os.WriteFile(base+"/ลับ/x", []byte("secret"), 0644)
	os.WriteFile(base+"/outside", []byte("outside"), 0644)
	os.Symlink(base+"/outside", base+"/รูป/link")
	ts := httptest.NewServer(handler(s))
	defer ts.Close()
	do := func(method, p, body string, hdr ...string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(method, ts.URL+(&url.URL{Path: p}).EscapedPath(), strings.NewReader(body))
		r.Header.Set("X-Tinynas-User", "ann")
		r.Header.Set("X-Tinynas-Shares", url.QueryEscape("[\"รูป\"]"))
		for i := 0; i < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		w, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Body.Close()
		b, _ := io.ReadAll(w.Body)
		return w.StatusCode, string(b)
	}
	want := func(code int, method, p, body string, hdr ...string) string {
		t.Helper()
		c, b := do(method, p, body, hdr...)
		if c != code {
			t.Errorf("%s %s = %d must be %d: %s", method, p, c, code, b)
		}
		return b
	}
	dest := func(p string) string { return ts.URL + (&url.URL{Path: p}).EscapedPath() }

	if b := want(207, "PROPFIND", "/", "", "Depth", "1"); !strings.Contains(b, url.PathEscape("รูป")) || strings.Contains(b, url.PathEscape("ลับ")) || !strings.Contains(b, "quota-available-bytes") {
		t.Error("list of shares", b)
	}
	want(403, "PROPFIND", "/", "", "Depth", "infinity")
	for _, m := range []string{"GET", "PROPFIND", "DELETE"} {
		if c, b := do(m, "/ลับ/x", ""); c != 404 && c != 405 || strings.Contains(b, "secret") {
			t.Error("entered a share without access", m, c, b)
		}
	}
	if b, _ := os.ReadFile(base + "/ลับ/x"); string(b) != "secret" {
		t.Fatal("a file in a share without access was touched")
	}
	if _, b := do("GET", "/รูป/link", ""); strings.Contains(b, "outside") {
		t.Error("followed a link out of the share")
	}
	want(201, "MKCOL", "/รูป/2026", "")
	want(201, "PUT", "/รูป/2026/a.jpg", "one", "X-OC-Mtime", "1700000000")
	if fi, err := os.Stat(base + "/รูป/2026/a.jpg"); err != nil || !fi.ModTime().Equal(time.Unix(1700000000, 0)) {
		t.Error("date of the photo", err)
	}
	want(201, "PUT", "/รูป/2026/a.jpg", "two")
	if b := want(200, "GET", "/รูป/2026/a.jpg", ""); b != "two" {
		t.Error(b)
	}
	want(400, "PUT", "/รูป/2026/a.jpg", "xx", "Content-Range", "bytes 0-1/10")
	if b := want(207, "PROPPATCH", "/รูป/2026/a.jpg", `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:"><D:set><D:prop><Z xmlns="urn:x">1</Z></D:prop></D:set></D:propertyupdate>`); !strings.Contains(b, "403") || !strings.Contains(b, "Z") {
		t.Error("PROPPATCH", b)
	}
	want(201, "MOVE", "/รูป/2026/a.jpg", "", "Destination", dest("/รูป/b.jpg"))
	want(201, "COPY", "/รูป/b.jpg", "", "Destination", dest("/รูป/c.jpg"))
	for _, d := range []string{"/ลับ/b.jpg", "/b.jpg"} {
		if c, _ := do("MOVE", "/รูป/b.jpg", "", "Destination", dest(d)); c < 400 {
			t.Error("moved to a forbidden place", d, c)
		}
	}
	for _, p := range []string{"/รูป", "/"} {
		if c, _ := do("DELETE", p, ""); c < 400 {
			t.Error("could delete the share itself", p, c)
		}
	}
	if b, _ := os.ReadFile(base + "/รูป/c.jpg"); string(b) != "two" {
		t.Error("file after trying to delete the share", string(b))
	}
	want(204, "DELETE", "/รูป/2026", "")
	if c, _ := do("PUT", "/รูป/.tinynas-upload-x", "x"); c < 400 {
		t.Error("wrote a reserved name")
	}
}

func TestReadOnlyShare(t *testing.T) {
	base := t.TempDir()
	s := shares{}
	for _, n := range []string{"งาน", "ดู"} {
		os.Mkdir(base+"/"+n, 0755)
		os.WriteFile(base+"/"+n+"/a", []byte(n), 0644)
		s[n], _ = os.OpenRoot(base + "/" + n)
	}
	os.Mkdir(base+"/ดู/d", 0755)
	ts := httptest.NewServer(handler(s))
	defer ts.Close()
	do := func(method, p, dest string) (int, string) {
		esc := func(p string) string { return ts.URL + (&url.URL{Path: p}).EscapedPath() }
		body := ""
		if method == "PUT" {
			body = "new"
		}
		r, _ := http.NewRequest(method, esc(p), strings.NewReader(body))
		r.Header.Set("X-Tinynas-User", "ann")
		r.Header.Set("X-Tinynas-Shares", url.QueryEscape("[\"งาน\"]"))
		r.Header.Set("X-Tinynas-Readonly", url.QueryEscape("[\"ดู\"]"))
		if r.Header.Set("Depth", "1"); dest != "" {
			r.Header.Del("Depth")
			r.Header.Set("Destination", esc(dest))
		}
		w, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer w.Body.Close()
		b, _ := io.ReadAll(w.Body)
		return w.StatusCode, string(b)
	}
	if c, b := do("PROPFIND", "/", ""); c != 207 || !strings.Contains(b, url.PathEscape("ดู")) || !strings.Contains(b, url.PathEscape("งาน")) {
		t.Error("must see both shares", c, b)
	}
	if c, b := do("GET", "/ดู/a", ""); c != 200 || b != "ดู" {
		t.Error("must be readable", c, b)
	}
	for _, x := range [][3]string{{"PUT", "/ดู/a"}, {"PUT", "/ดู/new"}, {"PUT", "//ดู/./a"}, {"DELETE", "/ดู/a"}, {"DELETE", "/ดู/d"}, {"MKCOL", "/ดู/n"}, {"LOCK", "/ดู/new"}, {"PROPPATCH", "/ดู/a"},
		{"MOVE", "/ดู/a", "/ดู/b"}, {"MOVE", "/ดู/a", "/งาน/b"}, {"MOVE", "/งาน/a", "/ดู/b"}, {"COPY", "/งาน/a", "/ดู/b"}, {"COPY", "/งาน/a", "/ดู/a"}, {"COPY", "/ดู/a", "/ดู/b"}} {
		if c, b := do(x[0], x[1], x[2]); c != 403 {
			t.Error(x, c, b)
		}
	}
	if ents, _ := os.ReadDir(base + "/ดู"); len(ents) != 2 {
		t.Error("a view-only share was changed", ents)
	}
	if b, _ := os.ReadFile(base + "/ดู/a"); string(b) != "ดู" {
		t.Error("a file was overwritten", string(b))
	}
	if b, _ := os.ReadFile(base + "/งาน/a"); string(b) != "งาน" {
		t.Error("the source is gone", string(b))
	}
	if c, b := do("COPY", "/ดู/a", "/งาน/b"); c != 201 {
		t.Error("could copy out of it", c, b)
	}
}

// a dropped connection must not overwrite the old file or leave a temporary file
func TestBrokenUploadKeepsOld(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(dir+"/a", 0755)
	os.WriteFile(dir+"/a/f", []byte("original"), 0644)
	root, _ := os.OpenRoot(dir + "/a")
	ts := httptest.NewServer(handler(shares{"a": root}))
	defer ts.Close()
	pr, pw := io.Pipe()
	r, _ := http.NewRequest("PUT", ts.URL+"/a/f", pr)
	r.Header.Set("X-Tinynas-User", "ann")
	r.Header.Set("X-Tinynas-Shares", url.QueryEscape(`["a"]`))
	go func() {
		pw.Write([]byte("new da"))
		time.Sleep(50 * time.Millisecond)
		pw.CloseWithError(io.ErrClosedPipe)
	}()
	http.DefaultClient.Do(r)
	for range 40 {
		time.Sleep(25 * time.Millisecond)
		if ents, _ := os.ReadDir(dir + "/a"); len(ents) == 1 {
			break
		}
	}
	b, _ := os.ReadFile(dir + "/a/f")
	if ents, _ := os.ReadDir(dir + "/a"); string(b) != "original" || len(ents) != 1 {
		t.Error(string(b), ents)
	}
}
