package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func b64(s string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// ตัวอย่างจาก RFC 8291 ภาคผนวก A
func TestPushEncryptionRFC8291(t *testing.T) {
	as, err := ecdh.P256().NewPrivateKey(b64("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encryptPush([]byte("When I grow up, I want to be a watermelon"),
		b64("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"), b64("BTBZMqHH6r4Tts7J_aSIgg"), as, b64("DGv6ra1nlYgDCS1FRnbzlw"))
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if g := base64.RawURLEncoding.EncodeToString(got); err != nil || g != want {
		t.Fatalf("%v\n%s\n%s", err, g, want)
	}
}

func TestCheckEndpoint(t *testing.T) {
	for _, s := range []string{"https://fcm.googleapis.com/fcm/send/x", "https://web.push.apple.com/QaBC", "https://updates.push.services.mozilla.com/wpush/v2/x", "https://wns2-sg2p.notify.windows.com/w/?token=x"} {
		if err := checkEndpoint(s); err != nil {
			t.Error(s, err)
		}
	}
	for _, s := range []string{"", "http://fcm.googleapis.com/x", "https://192.168.1.1/", "https://fcm.googleapis.com.evil.com/", "https://evilpush.apple.com/", "https://fcm.googleapis.com:8443/", "https://a@fcm.googleapis.com/", "https://evil.com/fcm.googleapis.com", "file:///etc/passwd"} {
		if checkEndpoint(s) == nil {
			t.Error("must be refused", s)
		}
	}
}

type fakePhone struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newPhone() fakePhone {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	a := make([]byte, 16)
	rand.Read(a)
	return fakePhone{k, a}
}

func (p fakePhone) sub(endpoint string) string {
	e := base64.RawURLEncoding.EncodeToString
	return `{"label":"iPhone","sub":{"endpoint":"` + endpoint + `","keys":{"p256dh":"` + e(p.key.PublicKey().Bytes()) + `","auth":"` + e(p.auth) + `"}}}`
}

func (p fakePhone) open(t *testing.T, b []byte) (a pastAlert) {
	t.Helper()
	salt, pub, ct := b[:16], b[21:86], b[86:]
	k, err := ecdh.P256().NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := p.key.ECDH(k)
	ikm, _ := hkdf.Key(sha256.New, s, p.auth, "WebPush: info\x00"+string(p.key.PublicKey().Bytes())+string(pub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	c, _ := aes.NewCipher(cek)
	g, _ := cipher.NewGCM(c)
	pt, err := g.Open(nil, nonce, ct, nil)
	if err != nil || pt[len(pt)-1] != 2 || json.Unmarshal(pt[:len(pt)-1], &a) != nil {
		t.Fatal(err, string(pt))
	}
	return
}

func TestPushToPhones(t *testing.T) {
	const js, lan = "application/json", "192.168.1.9"
	var got [][]byte
	var code atomic.Int32
	code.Store(201)
	var lastAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if c := int(code.Load()); strings.HasPrefix(r.URL.Path, "/flaky") && c != 201 {
			w.WriteHeader(c)
			return
		}
		got, lastAuth = append(got, b), r.Header.Get("Authorization")
		w.WriteHeader(201)
	}))
	defer srv.Close()
	pushTest = srv.URL
	defer func() { pushTest = "" }()
	a := testApp()
	var disk []byte
	a.app.save = func(b []byte) error { disk = b; return nil }
	a.cfg.putUser("ann", "password1")
	a.cfg.putUser("bob", "password2")
	login := func(n, pw string) string {
		w := filesReq(a, "POST", "/api/files/login", `{"name":"`+n+`","password":"`+pw+`"}`, js, "", lan)
		return strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	}
	ann, bob := login("ann", "password1"), login("bob", "password2")
	if strings.Contains(string(disk), strings.TrimPrefix(ann, "u=")) || strings.Contains(string(disk), a.cfg.Users[0].NTHash) {
		t.Fatal("must not store cookies or password hashes in the file")
	}
	p1, p2 := newPhone(), newPhone()
	do := func(path, body, cookie string) int {
		return filesReq(a, "POST", "/api/app/"+path, body, js, cookie, lan).Code
	}
	if do("subscribe", p1.sub(srv.URL+"/ok"), "") != 401 || do("subscribe", p1.sub("https://192.168.1.1/"), ann) != 400 {
		t.Fatal("must be signed in, and only real services are accepted")
	}
	if do("subscribe", p1.sub(srv.URL+"/ok"), ann) != 200 || do("subscribe", p2.sub(srv.URL+"/flaky"), bob) != 200 || len(got) != 2 {
		t.Fatal("must get a confirmation right after registering", len(got))
	}
	if do("subscribe", p1.sub(srv.URL+"/ok"), ann) != 200 || len(got) != 2 || len(a.app.devices()) != 2 {
		t.Fatal("opening the app again must not send it again")
	}
	// VAPID: ลายเซ็นตรงกับกุญแจที่ให้แอปไป
	parts := strings.Split(strings.TrimPrefix(strings.Split(lastAuth, ", k=")[0], "vapid t="), ".")
	k, _ := a.app.key()
	sig, h := b64(parts[2]), sha256.Sum256([]byte(parts[0]+"."+parts[1]))
	if !ecdsa.Verify(&k.PublicKey, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) || !strings.Contains(string(b64(parts[1])), `"aud":"`+srv.URL+`"`) {
		t.Fatal("VAPID", string(b64(parts[1])))
	}
	if do("test", p1.sub(srv.URL+"/flaky"), ann) != 400 {
		t.Fatal("can't use someone else's device")
	}

	// เครื่องหนึ่งส่งไม่ได้ อีกเครื่องต้องได้ทันที และเครื่องที่ค้างได้ครั้งเดียวเมื่อกลับมา
	got = nil
	code.Store(503)
	a.app.announce([]Alert{{Title: "disk missing", Text: strings.Repeat("ก", 3000), Urgent: true}}, time.Now())
	a.app.flush(time.Now(), "en")
	a.app.flush(time.Now(), "en")
	if len(got) != 1 {
		t.Fatal(len(got))
	}
	if x := p1.open(t, got[0]); x.Title != "disk missing" || !x.Urgent || len(got[0]) > 4096 {
		t.Fatal(x, len(got[0]))
	}
	code.Store(201)
	a.app.flush(time.Now(), "en")
	a.app.flush(time.Now(), "en")
	if len(got) != 2 || p2.open(t, got[1]).Title != "disk missing" {
		t.Fatal(len(got))
	}

	// รีบูต: อ่านไฟล์เดิมแล้วยังเข้าสู่ระบบอยู่ และกุญแจเดิม
	dir := t.TempDir()
	os.WriteFile(dir+"/"+webAppSaved, disk, 0600)
	b := testApp()
	b.cfg = a.cfg
	b.app.load(dir)
	if filesReq(b, "GET", "/api/files/me", "", "", ann, lan).Code != 200 || len(b.app.devices()) != 2 {
		t.Fatal("must stay signed in after a reboot")
	}
	if k2, _ := b.app.key(); !k2.Equal(k) {
		t.Fatal("key changed")
	}
	if w := filesReq(b, "GET", "/api/app/alerts", "", "", ann, lan); !strings.Contains(w.Body.String(), "disk missing") {
		t.Fatal(w.Body)
	}

	// ถอนแอป = เลิกส่ง, เปลี่ยนรหัส = บอกลาแล้วเลิกส่ง, ลบผู้ใช้ = เลิกส่ง
	code.Store(410)
	a.app.announce([]Alert{{Title: "x"}}, time.Now())
	a.app.flush(time.Now(), "en")
	if d := a.app.devices(); len(d) != 1 || d[0].User != "ann" {
		t.Fatal(d)
	}
	got = nil
	a.cfg.putUser("ann", "password9")
	a.pruneDevices()
	if len(a.app.devices()) != 0 || len(got) != 1 || !strings.Contains(p1.open(t, got[0]).Title, "sign in") {
		t.Fatal(len(got))
	}
	code.Store(201)
	do("subscribe", p2.sub(srv.URL+"/flaky"), bob)
	got = nil
	if a.cfg.deleteUser("bob"); len(a.app.devices()) != 1 {
		t.Fatal()
	}
	if a.pruneDevices(); len(a.app.devices()) != 0 || len(got) != 0 {
		t.Fatal("deleted user")
	}
}

func TestPushErrors(t *testing.T) {
	key, _ := new(WebApp).key()
	p := newPhone()
	pushTest = "http://127.0.0.1:1/"
	defer func() { pushTest = "" }()
	d := PushDevice{Endpoint: pushTest + "secret-endpoint", P256dh: p.key.PublicKey().Bytes(), Auth: p.auth}
	err := sendPush(key, d, pastAlert{})
	if !errors.Is(err, errPushRetry) || !errors.Is(err, errPushNet) || strings.Contains(err.Error(), "secret-endpoint") {
		t.Fatal(err)
	}
}

func TestSessionLimits(t *testing.T) {
	var w WebApp
	u := User{Name: "ann", NTHash: "h"}
	first := w.newSession(u)
	for range maxSessions {
		w.newSession(u)
	}
	if _, ok := w.session(first); ok || len(w.st.Sessions) != maxSessions {
		t.Fatal(len(w.st.Sessions))
	}
	tok := w.newSession(u)
	if w.extend(tok) {
		t.Fatal("too early to renew, must not write the USB drive")
	}
	s := w.st.Sessions[hash64(tok)]
	s.Exp = time.Now().Add(24 * time.Hour)
	w.st.Sessions[hash64(tok)] = s
	if !w.extend(tok) || time.Until(w.st.Sessions[hash64(tok)].Exp) < userLife-time.Hour {
		t.Fatal("must renew")
	}
	s.Exp = time.Now().Add(-time.Second)
	w.st.Sessions[hash64(tok)] = s
	if _, ok := w.session(tok); ok || w.extend(tok) {
		t.Fatal("expired")
	}
}

func TestHTTPSRedirectAndCookies(t *testing.T) {
	a := testApp()
	a.cfg.putUser("ann", "password1")
	a.cfg.setUserVPN("ann", true)
	a.vpn.setStatus(VPNStatus{State: "on", Name: "tinynas.tail1.ts.net", certs: true})
	get := func(host, remote string, sec bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host, r.RemoteAddr = host, remote+":9"
		if sec {
			r.TLS = &tls.ConnectionState{}
		}
		w := httptest.NewRecorder()
		a.handler().ServeHTTP(w, r)
		return w
	}
	if get("tinynas.tail1.ts.net", "100.64.0.9", false).Code != 200 || a.httpsStatus().State != "off" {
		t.Fatal("no certificate yet, must not send people to HTTPS")
	}
	a.cfg.VPN.HTTPS = true
	if s := a.httpsStatus().State; s != "issuing" {
		t.Fatal(s)
	}
	a.https.fail(errors.New("x"))
	if s := a.httpsStatus().State; s != "error" {
		t.Fatal(s)
	}
	a.https.set(&tls.Certificate{Leaf: &x509.Certificate{NotAfter: time.Now().Add(time.Hour)}}, "tinynas.tail1.ts.net", "")
	if s := a.httpsStatus(); s.State != "on" || s.URL != "https://tinynas.tail1.ts.net" {
		t.Fatal(s)
	}
	for _, h := range []string{"tinynas.tail1.ts.net", "tinynas"} {
		if w := get(h, "100.64.0.9", false); w.Code != 302 || w.Header().Get("Location") != "https://tinynas.tail1.ts.net/" {
			t.Fatal(h, w.Code, w.Header())
		}
	}
	if get("tinynas.tail1.ts.net", "100.64.0.9", true).Code != 200 || get("100.64.0.1", "100.64.0.9", false).Code != 200 || get("tinynas", "192.168.1.9", false).Code != 200 {
		t.Fatal("HTTPS, IP and home must open directly")
	}
	a.https.set(&tls.Certificate{Leaf: &x509.Certificate{NotAfter: time.Now().Add(-time.Hour)}}, "tinynas.tail1.ts.net", "")
	if get("tinynas.tail1.ts.net", "100.64.0.9", false).Code != 200 {
		t.Fatal("with an expired certificate HTTP must still work")
	}
	r := httptest.NewRequest("POST", "/api/files/login", strings.NewReader(`{"name":"ann","password":"password1"}`))
	r.Host, r.RemoteAddr, r.TLS = "tinynas.tail1.ts.net", "100.64.0.9:9", &tls.ConnectionState{}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.handler().ServeHTTP(w, r)
	if c := w.Header().Get("Set-Cookie"); !strings.HasPrefix(c, "__Host-u=") || !strings.Contains(c, "Secure") || !strings.Contains(c, "HttpOnly") {
		t.Fatal(c)
	}
}

func TestRestoreCerts(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()
	b, _ := json.Marshal(map[string][]byte{"a.crt": []byte("1"), "../evil": []byte("2"), ".x": []byte("3")})
	os.WriteFile(from+"/"+certsSaved, b, 0600)
	restoreCerts(from, to)
	if ents, _ := os.ReadDir(to + "/certs"); len(ents) != 1 || ents[0].Name() != "a.crt" {
		t.Fatal(ents)
	}
	if _, err := os.Stat(to + "/evil"); err == nil {
		t.Fatal("wrote out of the folder")
	}
}

func TestNotifierFeedsAppOnce(t *testing.T) {
	var n Notifier
	a := []Alert{{Key: "a", Title: "x"}}
	n.update(time.Now(), a)
	if len(n.take()) != 1 || len(n.take()) != 0 || len(n.current()) != 1 {
		t.Fatal()
	}
	n.flush(NotifyConfig{}, "en")
	n.resend()
	if len(n.queue) != 1 || len(n.take()) != 0 {
		t.Fatal("turning on ntfy must send what is pending to ntfy only")
	}
}
