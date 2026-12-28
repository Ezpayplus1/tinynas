package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupSeal(t *testing.T) {
	k := newBackupKey("correct horse")
	conf := testConfig(t)
	b, _ := json.Marshal(conf)
	d := backupData{Version: "x", Files: map[string][]byte{configName: b, vpnSaved: []byte("state")}}
	s, err := sealBackup(d, k)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(s, []byte("state")) {
		t.Error("data is not encrypted")
	}
	got, err := openBackup(s, "correct horse")
	if err != nil || string(got.Files[vpnSaved]) != "state" {
		t.Fatal(got, err)
	}
	if _, err := openBackup(s, "wrong"); err == nil {
		t.Error("opened with a wrong password")
	}
	for _, i := range []int{0, 9, 30, len(s) - 1} {
		c := bytes.Clone(s)
		c[i] ^= 1
		if _, err := openBackup(c, "correct horse"); err == nil {
			t.Errorf("still opens after changing the byte at %d", i)
		}
	}
}

func testConfig(t *testing.T) Config {
	t.Helper()
	var c Config
	if err := c.setAdmin("correct horse"); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTOTP(t *testing.T) {
	// RFC 6238 appendix B (SHA1, last 6 digits)
	s := []byte("12345678901234567890")
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got := totpCode(s, at/30); got != want {
			t.Errorf("%d: %s must be %s", at, got, want)
		}
	}
	now := time.Unix(1234567890, 0)
	step, ok := totpMatch(s, "005924", now, 0)
	if !ok {
		t.Fatal("right code was refused")
	}
	if _, ok := totpMatch(s, "005924", now, step); ok {
		t.Error("the same code worked twice")
	}
	if _, ok := totpMatch(s, "005924", now.Add(90*time.Second), 0); ok {
		t.Error("a code that is too old still works")
	}
	plain, hashed := newRecoveryCodes()
	a := &App{}
	if h, ok := a.checkCode(TOTPConfig{s, hashed}, strings.ToLower(plain[3])); !ok || h != hashed[3] {
		t.Error("recovery code does not work")
	}
	if _, ok := a.checkCode(TOTPConfig{s, hashed}, "AAAAA-BBBBB"); ok {
		t.Error("a made-up recovery code works")
	}
}

func withKey(t *testing.T) func(string) string {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	old := releaseKey
	releaseKey = base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { releaseKey = old })
	return func(m string) string { return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(m))) }
}

func testUpdate(sign func(string) string, bend func(*SlotInfo)) []byte {
	files := map[string][]byte{"kernel": []byte("kkk"), "tailscaled.gz": []byte("ttt")}
	s := SlotInfo{Name: "tinynas", Arch: "amd64", Version: "9.9.9", Files: map[string]string{}}
	for n, b := range files {
		h := sha256.Sum256(b)
		s.Files[n] = hex.EncodeToString(h[:])
	}
	if sign != nil {
		s.Sig = sign(s.signedText())
	}
	if bend != nil {
		bend(&s)
	}
	info, _ := json.Marshal(s)
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for _, f := range []struct {
		n string
		b []byte
	}{{"info.json", info}, {"kernel", files["kernel"]}, {"tailscaled.gz", files["tailscaled.gz"]}} {
		w.WriteHeader(&tar.Header{Name: f.n, Size: int64(len(f.b)), Mode: 0600, Typeflag: tar.TypeReg})
		w.Write(f.b)
	}
	w.Close()
	return out.Bytes()
}

func TestUpdateSignature(t *testing.T) {
	sign := withKey(t)
	dir := t.TempDir()
	if _, err := spool(bytes.NewReader(testUpdate(sign, nil)), dir); err != nil || !slotSigned(dir) {
		t.Fatal("properly signed file:", err, slotSigned(dir))
	}
	dir = t.TempDir()
	if _, err := spool(bytes.NewReader(testUpdate(nil, nil)), dir); err != nil || slotSigned(dir) {
		t.Fatal("unsigned file:", err)
	}
	if _, err := spool(bytes.NewReader(testUpdate(sign, func(s *SlotInfo) { s.Version = "9.9.8" })), t.TempDir()); err == nil {
		t.Error("still passes after changing the version")
	}
	other := withKey(t)
	_ = other
	if _, err := spool(bytes.NewReader(testUpdate(sign, nil)), t.TempDir()); err == nil {
		t.Error("someone else's signature passes")
	}
	sum := strings.Repeat("ab", 32)
	head := "#!/bin/sh\n# tinynas-linux amd64 1.2.3 " + sum + "\n# tinynas-sig " + other(runSignedText("1.2.3", sum)) + "\n__PAYLOAD__\n"
	v, s, sig, err := readRunHeader(bufio.NewReader(strings.NewReader(head)))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := checkSig(runSignedText(v, s), sig); !ok || err != nil {
		t.Error("signature of the .run file:", ok, err)
	}
	if ok, err := checkSig(runSignedText("1.2.4", s), sig); ok || err == nil {
		t.Error("a signature for another version passes")
	}
}

func TestCatalog(t *testing.T) {
	sign := withKey(t)
	h := strings.Repeat("ab", 32)
	good := `{"version":"0.14.0","update":{"name":"a.update","size":1,"sha256":"` + h + `"},"linux":{"name":"a.run","size":1,"sha256":"` + h + `"},"plugins":[{"id":"web","version":"1","file":{"name":"web.tnp","size":2,"sha256":"` + h + `"}}]}`
	if c, err := parseCatalog([]byte(good), sign("tinynas-catalog\n"+good)+"\n"); err != nil || c.Version != "0.14.0" || len(c.Plugins) != 1 {
		t.Fatal(c, err)
	}
	for name, x := range map[string][2]string{
		"no signature":    {good, ""},
		"changed content": {strings.Replace(good, "0.14.0", "0.15.0", 1), sign("tinynas-catalog\n" + good)},
	} {
		if _, err := parseCatalog([]byte(x[0]), x[1]); err == nil {
			t.Error(name, "passed")
		}
	}
	for _, bad := range []string{strings.Replace(good, "a.update", "../a", 1), strings.Replace(good, h, "zz", 1), strings.Replace(good, `"web"`, `"../x"`, 1), "[]"} {
		if _, err := parseCatalog([]byte(bad), sign("tinynas-catalog\n"+bad)); err == nil {
			t.Error("passed:", bad)
		}
	}
	for _, x := range []struct {
		a, b string
		want bool
	}{{"0.13.0", "0.12.9", true}, {"0.13.0", "0.13.0", false}, {"0.13.0-good", "0.13.0", false}, {"1.0", "0.99.9", true}, {"0.9.0", "0.10.0", false}, {"0.13.1", "0.13", true}} {
		if newer(x.a, x.b) != x.want {
			t.Error(x)
		}
	}
}

// GitHub only serves the files of the newest release, so installing must not trust a list from yesterday
func TestInstallAsksForTheNewestList(t *testing.T) {
	sign, h := withKey(t), strings.Repeat("ab", 32)
	list := func(v string) string {
		return `{"version":"` + v + `","update":{"name":"a.update","size":1,"sha256":"` + h + `"},"linux":{"name":"a.run","size":1,"sha256":"` + h + `"},"plugins":[{"id":"web","version":"1","file":{"name":"web-` + v + `.tnp","size":2,"sha256":"` + h + `"}}]}`
	}
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/tinynas.json":
			io.WriteString(w, list("2.0"))
		case "/tinynas.json.sig":
			io.WriteString(w, sign("tinynas-catalog\n"+list("2.0")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	defer func(was string) { releaseBase = was }(releaseBase)
	releaseBase = s.URL + "/"
	a := testApp()
	a.release.last, _ = parseCatalog([]byte(list("1.0")), sign("tinynas-catalog\n"+list("1.0")))
	a.releaseRoutes(func(path string, _ bool, run func(http.ResponseWriter, req) error) {
		if path == "release/install" {
			run(httptest.NewRecorder(), req{Name: "web"})
		}
	}, func(func(req) error) func(http.ResponseWriter, req) error { return nil })
	if len(asked) == 0 || asked[len(asked)-1] != "/web-2.0.tnp" {
		t.Error("asked for", asked)
	}
}

func TestVerifiedBody(t *testing.T) {
	sum := sha256.Sum256([]byte("hello world"))
	for body, ok := range map[string]bool{"hello world": true, "hello worle": false, "hello": false} {
		v := &verifiedBody{r: strings.NewReader(body), h: sha256.New(), want: hex.EncodeToString(sum[:]), l: &Release{}}
		io.CopyN(io.Discard, v, 3) // the receiver doesn't have to read to the end
		if err := verifyBody(v); (err == nil) != ok {
			t.Error(body, err)
		}
	}
}

func TestQ1(t *testing.T) {
	for s, want := range map[string]upsState{
		"(226.0 195.0 226.0 014 49.0 27.5 30.0 00001000\r":        {Percent: -1, Runtime: -1},
		"(000.0 195.0 226.0 014 49.0 24.5 30.0 10001000\r":        {OnBattery: true, Percent: -1, Runtime: -1},
		"\x00\x00(0.0 1 2 3 4 5 6 11001000\r\x00\x00\x00":         {OnBattery: true, Low: true, Percent: -1, Runtime: -1},
		"junk(226.0 195.0 226.0 014 49.0 27.5 30.0 01001000\rxxx": {Percent: -1, Runtime: -1},
	} {
		if got, err := parseQ1(s); err != nil || got != want {
			t.Errorf("%q: %+v %v", s, got, err)
		}
	}
	for _, s := range []string{"", "(", "NAK\r", "(1 2 3 4 5 6 7 0000100\r", "(1 2 3 4 5 6 7 0000100x\r"} {
		if _, err := parseQ1(s); err == nil {
			t.Errorf("%q passed", s)
		}
	}
}

// upsReport is a short report descriptor of an HID UPS: charge/time (report 12), state (report 22)
var upsReport = []byte{
	0x05, 0x84, 0x09, 0x04, 0xa1, 0x01, // Power Device / UPS / Application
	0x09, 0x24, 0xa1, 0x02, // PowerSummary
	0x05, 0x85, 0x15, 0x00, // Battery System, logical min 0
	0x85, 0x0c, 0x75, 0x08, 0x95, 0x01, 0x26, 0xff, 0x00, 0x09, 0x66, 0xb1, 0x02, // RemainingCapacity
	0x75, 0x10, 0x27, 0xff, 0xff, 0x00, 0x00, 0x09, 0x68, 0xb1, 0x02, // RunTimeToEmpty
	0x85, 0x16, 0x75, 0x01, 0x25, 0x01, 0x95, 0x04, 0x09, 0xd0, 0x09, 0x44, 0x09, 0x45, 0x09, 0x42, 0xb1, 0x02, // AC, Charging, Discharging, Below
	0x05, 0x84, 0x95, 0x01, 0x09, 0x69, 0xb1, 0x02, 0x95, 0x03, 0xb1, 0x03, // ShutdownImminent, then fill up the byte
	0xc0, 0xc0,
}

func TestHIDUPS(t *testing.T) {
	f := parseHID(upsReport)
	if !isUPS(f) {
		t.Fatalf("not seen as a UPS: %+v", f)
	}
	read := func(status byte) upsState {
		s, err := readHID(f, func(kind, report byte, b []byte) (int, error) {
			switch {
			case kind != 3:
				return 0, errors.New("stall")
			case report == 0x0c:
				return copy(b, []byte{0x0c, 87, 0x10, 0x0e}), nil
			case report == 0x16:
				return copy(b, []byte{0x16, status}), nil
			}
			return 0, errors.New("stall")
		})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := read(0b00011); s.OnBattery || s.Low || s.Percent != 87 || s.Runtime != time.Hour {
		t.Errorf("power is fine: %+v", s)
	}
	if s := read(0b00100); !s.OnBattery || s.Low {
		t.Errorf("on battery: %+v", s)
	}
	if s := read(0b01100); !s.Low {
		t.Errorf("battery low: %+v", s)
	}
	if s := read(0b10100); !s.Low {
		t.Errorf("about to run out: %+v", s)
	}
	mouse := []byte{0x05, 1, 0x09, 2, 0xa1, 1, 0x09, 1, 0xa1, 0, 0x05, 9, 0x19, 1, 0x29, 3, 0x15, 0, 0x25, 1, 0x95, 3, 0x75, 1, 0x81, 2, 0xc0, 0xc0}
	if isUPS(parseHID(mouse)) {
		t.Error("a mouse is not a UPS")
	}
	for i := range upsReport { // data cut in the middle must not crash
		parseHID(upsReport[:i])
	}
}

func TestUPSVerdict(t *testing.T) {
	const m = time.Minute
	for _, x := range []struct {
		name string
		s    upsState
		c    UPSConfig
		on   time.Duration
		stop bool
	}{
		{"power is fine", upsState{Percent: 5, Runtime: 0, Low: true}, UPSConfig{}, 0, false},
		{"battery is high", upsState{OnBattery: true, Percent: 80, Runtime: 40 * m}, UPSConfig{}, 60 * m, false},
		{"reached the limit", upsState{OnBattery: true, Percent: 30, Runtime: 40 * m}, UPSConfig{}, m, true},
		{"custom limit", upsState{OnBattery: true, Percent: 30, Runtime: 40 * m}, UPSConfig{Percent: 20}, m, false},
		{"little time left", upsState{OnBattery: true, Percent: 90, Runtime: 4 * m}, UPSConfig{}, 0, true},
		{"the UPS says it is low", upsState{OnBattery: true, Low: true, Percent: 90, Runtime: -1}, UPSConfig{}, 0, true},
		{"longer than what was set", upsState{OnBattery: true, Percent: 90, Runtime: -1}, UPSConfig{Minutes: 10}, 10 * m, true},
		{"says nothing", upsState{OnBattery: true, Percent: -1, Runtime: -1}, UPSConfig{}, 5 * m, true},
		{"says nothing, not long yet", upsState{OnBattery: true, Percent: -1, Runtime: -1}, UPSConfig{}, 4 * m, false},
	} {
		if got := x.s.verdict(x.c, x.on); (got != "") != x.stop {
			t.Errorf("%s: %q", x.name, got)
		}
	}
}

func jpegWith(turn byte, thumb []byte) []byte {
	m := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := range 200 {
		for x := range 400 {
			c := color.RGBA{255, 0, 0, 255}
			if x >= 200 {
				c = color.RGBA{0, 0, 255, 255}
			}
			m.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, m, nil)
	if turn == 0 {
		return b.Bytes()
	}
	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, turn, 0, 0, 0, 0, 0, 0}
	if thumb != nil {
		tiff[25] = 26
		tiff = append(tiff, 0, 2, 2, 1, 0, 4, 0, 0, 0, 1, 0, 0, 0, 56, 2, 2, 0, 4, 0, 0, 0, 1, 0, 0, byte(len(thumb)>>8), byte(len(thumb)), 0, 0, 0, 0)
		tiff = append(tiff, thumb...)
	}
	seg := append([]byte("Exif\x00\x00"), tiff...)
	out := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte((len(seg) + 2) >> 8), byte(len(seg) + 2)}, seg...)
	return append(out, b.Bytes()[2:]...)
}

func TestShrink(t *testing.T) {
	look := func(b []byte) image.Image {
		t.Helper()
		out, err := shrink(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		m, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	red := func(m image.Image, x, y int) bool { r, _, b, _ := m.At(x, y).RGBA(); return r > b*2 }
	if m := look(jpegWith(0, nil)); m.Bounds().Dx() != 160 || m.Bounds().Dy() != 80 || !red(m, 10, 40) || red(m, 150, 40) {
		t.Error("scaled wrongly", m.Bounds())
	}
	if m := look(jpegWith(6, nil)); m.Bounds().Dx() != 80 || !red(m, 40, 10) || red(m, 40, 150) { // turned right: the left side goes to the top
		t.Error("rotation 6 is wrong", m.Bounds())
	}
	if m := look(jpegWith(8, nil)); m.Bounds().Dx() != 80 || red(m, 40, 10) || !red(m, 40, 150) {
		t.Error("rotation 8 is wrong")
	}
	if m := look(jpegWith(3, nil)); red(m, 10, 40) || !red(m, 150, 40) {
		t.Error("rotation 3 is wrong")
	}
	green := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for i := range green.Pix {
		green.Pix[i] = 255 * byte(i%2)
	}
	var tb bytes.Buffer
	jpeg.Encode(&tb, green, nil)
	if m := look(jpegWith(1, tb.Bytes())); m.Bounds().Dy() != 120 {
		t.Error("the EXIF thumbnail was not used", m.Bounds())
	}
	var p bytes.Buffer
	png.Encode(&p, image.NewRGBA(image.Rect(0, 0, 20, 10))) // transparent must become white, and small pictures aren't enlarged
	if m := look(p.Bytes()); m.Bounds().Dx() != 20 || !func() bool { r, _, _, _ := m.At(5, 5).RGBA(); return r > 0xf000 }() {
		t.Error("transparent PNG")
	}
	big := bytes.Clone(p.Bytes()) // a picture that claims to be huge must be refused before memory is reserved
	copy(big[16:], []byte{0, 1, 0x86, 0xa0, 0, 1, 0x86, 0xa0})
	if _, err := shrink(bytes.NewReader(big)); err == nil {
		t.Error("a giant picture passed")
	}
	whole := jpegWith(6, tb.Bytes())
	for i := 0; i < 600; i++ {
		readEXIF(whole[:i])
		c := bytes.Clone(whole[:700])
		c[i] ^= 0xff
		readEXIF(c)
	}
}

func TestZipDir(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "top/sub"), 0755)
	os.WriteFile(filepath.Join(dir, "top/a.txt"), []byte("aaa"), 0644)
	os.WriteFile(filepath.Join(dir, "top/sub/ไทย.txt"), []byte("bbb"), 0644)
	os.WriteFile(filepath.Join(dir, "top/.secret"), []byte("no"), 0644)
	os.WriteFile(filepath.Join(dir, "outside"), []byte("no"), 0644)
	os.Symlink("../outside", filepath.Join(dir, "top/link"))
	root, _ := os.OpenRoot(filepath.Join(dir, "top"))
	defer root.Close()
	w := httptest.NewRecorder()
	(&App{}).zipDir(w, httptest.NewRequest("GET", "/", nil), root, ".", "top")
	z, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range z.File {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, " "); got != "top/a.txt top/sub/ top/sub/ไทย.txt" {
		t.Error(got)
	}
}

func TestTimeLeft(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Minute:              "This link works for less than 2 more hours",
		24*time.Hour - time.Second:    "This link works for about 24 more hours",
		7*24*time.Hour - time.Second:  "This link works for about 7 more days",
		2*24*time.Hour + 13*time.Hour: "This link works for about 3 more days",
	} {
		if got := timeLeft(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
	if got := tr("th", timeLeft(7*24*time.Hour)); got != "ลิงก์ใช้ได้อีกประมาณ 7 วัน" {
		t.Error(got)
	}
}

func TestLinkAlive(t *testing.T) {
	now := time.Now()
	c := Config{Users: []User{{Name: "ann"}, {Name: "bob"}}, Shares: []Share{{Name: "docs", Users: []string{"ann"}, Readers: []string{"bob"}}}}
	l := Link{Share: "docs", By: "bob", Expires: now.Add(time.Hour).Unix()}
	if c.linkAlive(l, now) {
		t.Error("someone who can only view must not share outside")
	}
	l.By = "ann"
	if !c.linkAlive(l, now) {
		t.Error("someone who can edit must be able to share")
	}
	if c.linkAlive(l, now.Add(2*time.Hour)) {
		t.Error("still works after it expired")
	}
	c.Shares[0].Users = []string{"bob"}
	if c.linkAlive(l, now) {
		t.Error("the link still works after losing access")
	}
	c.Shares[0].Users, c.Shares[0].Readers = nil, nil // the share is open to everyone, but its creator was deleted
	c.Users = c.Users[1:]
	if c.linkAlive(l, now) {
		t.Error("the link still works after the user was deleted")
	}
}
