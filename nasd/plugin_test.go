package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodManifest = `{"api":1,"id":"demo","name":"ตัวอย่าง","version":"1.0","arch":"amd64","exec":["bin/demo"],"memory_mb":64,"shares":"ro",
"web":{"port":8080,"auth":"user"},"settings":[{"key":"pw","label":"รหัส","type":"password"},{"key":"site","label":"เว็บ","type":"share","mode":"ro"}]}`

type tarFile struct {
	name, body string
	typ        byte
}

func pack(files ...tarFile) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	t := tar.NewWriter(z)
	for _, f := range files {
		if f.typ == 0 {
			f.typ = tar.TypeReg
		}
		h := &tar.Header{Name: f.name, Typeflag: f.typ, Size: int64(len(f.body)), Mode: 0755}
		if f.typ != tar.TypeReg {
			h.Size, h.Linkname = 0, "/etc/passwd"
		}
		t.WriteHeader(h)
		if h.Size > 0 {
			t.Write([]byte(f.body))
		}
	}
	t.Close()
	z.Close()
	return b.Bytes()
}

func TestUnpackPlugin(t *testing.T) {
	man, bin := tarFile{name: "plugin.json", body: goodManifest}, tarFile{name: "bin/demo", body: strings.Repeat("x", 200000)}
	good := pack(man, bin)
	if m, err := unpackPlugin(bytes.NewReader(good), t.TempDir()); err != nil || m.ID != "demo" {
		t.Fatal(m.ID, err)
	}
	flipped := bytes.Clone(good)
	flipped[len(flipped)-6] ^= 1 // checksum ของ gzip
	for name, b := range map[string][]byte{
		"ไม่ใช่ gzip":    []byte("hello"),
		"ขาดท้าย":        good[:len(good)-20],
		"checksum":       flipped,
		"ไม่มี manifest": pack(bin, man),
		"หนีออกนอก":      pack(man, tarFile{name: "../evil"}, bin),
		"absolute":       pack(man, tarFile{name: "/etc/x"}, bin),
		"symlink":        pack(man, tarFile{name: "bin/demo", typ: tar.TypeSymlink}),
		"ไฟล์ซ้ำ":        pack(man, bin, bin),
		"ไม่มีไฟล์ที่รัน": pack(man),
		"api อื่น": pack(tarFile{name: "plugin.json", body: strings.Replace(goodManifest, `"api":1`, `"api":2`, 1)}, bin),
	} {
		dir := t.TempDir()
		if _, err := unpackPlugin(bytes.NewReader(b), filepath.Join(dir)); err == nil {
			t.Error("ยอมรับ", name)
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), "evil")); err == nil {
			t.Error("เขียนนอกโฟลเดอร์")
		}
	}
}

func demo(t *testing.T) installed {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	os.MkdirAll(dir+"/pkg", 0755)
	os.WriteFile(dir+"/pkg/plugin.json", []byte(goodManifest), 0644)
	p, err := loadPlugin(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManifestLimits(t *testing.T) {
	for _, r := range [][2]string{
		{`"id":"demo"`, `"id":"../x"`}, {`"port":8080`, `"port":80`}, {`"auth":"user"`, `"auth":""`}, {`"shares":"ro"`, `"shares":"all"`},
		{`"memory_mb":64`, `"memory_mb":0`}, {`"exec":["bin/demo"]`, `"exec":["../../init"]`}, {`"key":"pw"`, `"key":"site"`},
		{`"shares":"ro"`, `"ports":[{"port":2000,"proto":"tcp"}]`}, {`"mode":"ro"`, `"mode":""`}, {`"arch":"amd64"`, `"arch":"arm64"`},
	} {
		b := pack(tarFile{name: "plugin.json", body: strings.Replace(goodManifest, r[0], r[1], 1)}, tarFile{name: "bin/demo", body: "x"})
		if _, err := unpackPlugin(bytes.NewReader(b), t.TempDir()); err == nil {
			t.Error("ยอมรับ", r[1])
		}
	}
}

func TestPluginPlan(t *testing.T) {
	p := demo(t)
	c := Config{Shares: []Share{{Name: "รูป"}, {Name: "web"}}}
	p.st = pluginState{Shares: []string{"รูป"}, Settings: map[string]string{"site": "web"}}
	s, problem := p.plan(c)
	if problem != "" || len(s.Binds) != 2 || s.Binds[0] != (sandboxBind{"/data/รูป", "/shares/รูป", false}) || s.Binds[1].Dst != "/share/site" {
		t.Fatal(problem, s.Binds)
	}
	// แชร์หายต้องหยุด ห้ามเปิดโดยเห็นแชร์ไม่ครบ
	for _, shares := range [][]Share{{{Name: "web"}}, {{Name: "รูป"}}, nil} {
		if _, problem := p.plan(Config{Shares: shares}); problem == "" {
			t.Error("เปิดทั้งที่แชร์หาย", shares)
		}
	}
	p.st.Shares = nil
	if _, problem := p.plan(c); problem == "" {
		t.Error("เปิดทั้งที่ไม่ได้เลือกแชร์")
	}
}

func TestPluginPermissionsGrow(t *testing.T) {
	p := demo(t)
	if newPerms(p) {
		t.Fatal("ติดตั้งครั้งแรกไม่นับว่าขอเพิ่ม")
	}
	p.st.Approved = p.permissions()
	if newPerms(p) {
		t.Fatal("สิทธิ์เท่าเดิม")
	}
	p.Shares = "rw"
	if !newPerms(p) {
		t.Fatal("จาก ro เป็น rw ต้องถามใหม่")
	}
}

func TestPluginClash(t *testing.T) {
	p := demo(t)
	other := p
	other.ID, other.Name = "other", "อีกตัว"
	if err := p.clash([]installed{other}); err == nil {
		t.Error("พอร์ตซ้ำ")
	}
	if err := p.clash([]installed{p}); err != nil {
		t.Error("อัปเดตตัวเองต้องไม่ชน:", err)
	}
	p.Ports = []PluginPort{{Port: 41641, Proto: "udp"}}
	if err := p.clash(nil); err == nil {
		t.Error("พอร์ตของ Tailscale")
	}
}

// ปลั๊กอินปลอมที่ฟังอยู่บน socket และตอบสิ่งที่ได้รับกลับมา
func fakePlugin(t *testing.T, auth string) (*App, http.Handler) {
	a := &App{sessions: map[string]time.Time{"admintoken": time.Now().Add(time.Hour)}}
	a.cfg = Config{Users: []User{{Name: "ann", NTHash: ntHash("ann-password"), VPN: true}, {Name: "bob", NTHash: ntHash("bob-password")}},
		Shares: []Share{{Name: "รูป"}, {Name: "ลับ", Users: []string{"bob"}}, {Name: "อื่น"}, {Name: "look", Users: []string{"bob"}, Readers: []string{"ann"}}}}
	p := demo(t)
	p.Web.Auth = auth
	p.st.Shares = []string{"look", "รูป", "ลับ"}
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "s=evil; Path=/")
		w.Header().Add("Set-Cookie", "theme=dark")
		w.Header().Set("X-Seen", strings.Join([]string{r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get(userHeader), r.Header.Get(sharesHeader), r.Header.Get(readHeader)}, "|"))
		io.Copy(w, r.Body)
	})}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return a, a.pluginHandler(p, sock)
}

func basic(u, p string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p))
}

func TestPluginProxy(t *testing.T) {
	do := func(h http.Handler, method, from string, hdr ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://192.168.1.5:8080/x", strings.NewReader("body"))
		r.RemoteAddr = from + ":5000"
		for i := 0; i < len(hdr); i += 2 {
			r.Header.Add(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	a, h := fakePlugin(t, "user")
	if w := do(h, "PUT", "192.168.1.9"); w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
		t.Error("ไม่มีรหัส", w.Code)
	}
	if w := do(h, "PUT", "192.168.1.9", "Authorization", basic("ann", "wrong-password")); w.Code != 401 {
		t.Error("รหัสผิด", w.Code)
	}
	w := do(h, "PUT", "192.168.1.9", "Authorization", basic("ann", "ann-password"), "Cookie", "s=admintoken; theme=x; u=abc",
		"X-Tinynas-User", "bob", "X-Tinynas-Shares", "all", "X-Tinynas-Readonly", "all")
	// ann ไม่มีสิทธิ์ใน "ลับ" ดู "look" ได้อย่างเดียว และปลั๊กอินไม่ได้รับ "อื่น" คุกกี้และรหัสของระบบต้องไม่ถึงปลั๊กอิน
	if got, want := w.Header().Get("X-Seen"), "theme=x||ann|%5B%22%E0%B8%A3%E0%B8%B9%E0%B8%9B%22%5D|%5B%22look%22%5D"; w.Code != 200 || got != want || w.Body.String() != "body" {
		t.Errorf("%d %q %q", w.Code, got, w.Body)
	}
	if c := w.Header().Values("Set-Cookie"); len(c) != 1 || c[0] != "theme=dark" {
		t.Error("ปลั๊กอินตั้งคุกกี้ของระบบได้", c)
	}
	if w := do(h, "PUT", "100.64.0.9", "Authorization", basic("bob", "bob-password")); w.Code != 401 {
		t.Error("bob ไม่มีสิทธิ์ VPN", w.Code)
	}
	if w := do(h, "PUT", "192.168.1.9", "Authorization", basic("ann", "ann-password"), "Origin", "http://192.168.1.5:9999"); w.Code != 403 {
		t.Error("หน้าอื่นสั่งงานข้ามพอร์ตได้", w.Code)
	}
	a.mu.Lock()
	a.cfg.Users[0].NTHash = ntHash("new-password")
	a.mu.Unlock()
	if w := do(h, "PUT", "192.168.1.9", "Authorization", basic("ann", "ann-password")); w.Code != 401 {
		t.Error("รหัสเก่ายังใช้ได้หลังเปลี่ยน", w.Code)
	}

	_, h = fakePlugin(t, "admin")
	if w := do(h, "GET", "192.168.1.9"); w.Code != 401 || !strings.Contains(w.Body.String(), "http://192.168.1.5/admin") {
		t.Error("ไม่ใช่ผู้ดูแล", w.Code, w.Body)
	}
	if w := do(h, "GET", "192.168.1.9", "Cookie", "s=admintoken"); w.Code != 200 || w.Header().Get("X-Seen") != "||||" {
		t.Error("ผู้ดูแล", w.Code, w.Header().Get("X-Seen"))
	}
}

func TestDialPluginRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	l, err := net.Listen("unix", dir+"/real")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	os.Symlink(dir+"/real", dir+"/link")
	os.WriteFile(dir+"/file", nil, 0600)
	if c, err := dialPlugin(context.Background(), dir+"/real"); err != nil {
		t.Error(err)
	} else {
		c.Close()
	}
	for _, n := range []string{"/link", "/file", "/none"} {
		if _, err := dialPlugin(context.Background(), dir+n); err == nil {
			t.Error("ยอมต่อ", n)
		}
	}
}

func TestWaitPlugin(t *testing.T) {
	sock := t.TempDir() + "/late"
	go func() {
		time.Sleep(200 * time.Millisecond)
		if l, err := net.Listen("unix", sock); err == nil {
			t.Cleanup(func() { l.Close() })
		}
	}()
	c, err := waitPlugin(context.Background(), sock, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestEitherListener(t *testing.T) {
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			io.WriteString(w, "tls")
		} else {
			io.WriteString(w, "plain")
		}
	}))
	ref := httptest.NewTLSServer(nil) // ยืมใบรับรองทดสอบ
	defer ref.Close()
	e := newEitherListener(ts.Listener, ref.TLS)
	go ts.Config.Serve(e)
	silent, _ := net.Dial("tcp", ts.Listener.Addr().String()) // การต่อที่ไม่ส่งอะไรต้องไม่ขวางคนอื่น
	defer silent.Close()
	for scheme, want := range map[string]string{"http": "plain", "https": "tls"} {
		r, err := ref.Client().Get(scheme + "://" + ts.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if string(b) != want {
			t.Error(scheme, string(b))
		}
	}
	e.Close()
	if _, err := e.Accept(); err == nil {
		t.Error("ปิดแล้วยังรับ")
	}
}
