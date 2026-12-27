package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// HTTPS สำหรับแอปบนมือถือ: เบราว์เซอร์ยอมให้ติดตั้งแอปและรับแจ้งเตือนเฉพาะหน้าที่มีใบรับรองจริง
// tailscaled ขอใบจาก Let's Encrypt ให้ในชื่อ tinynas.<tailnet>.ts.net หน้าของ NAS เปิดได้ผ่าน VPN เท่านั้น ส่วนเว็บสาธารณะอยู่ใน funnel.go

const certsSaved = "tailscale-certs.json" // บน USB: Let's Encrypt ให้ใบซ้ำได้แค่ 5 ใบต่อสัปดาห์ ห้ามขอใหม่ทุกครั้งที่บูต

type HTTPS struct {
	mu     sync.Mutex
	cert   *tls.Certificate
	name   string
	detail string
	busy   bool
}

type HTTPSStatus struct {
	State  string `json:"state"` // off, vpn, enable, issuing, on, error
	URL    string `json:"url,omitempty"`
	QR     string `json:"qr,omitempty"`
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (h *HTTPS) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cert == nil {
		return nil, errors.New("no certificate")
	}
	return h.cert, nil
}

// ready คืนชื่อที่เปิดด้วย HTTPS ได้จริงในตอนนี้
func (h *HTTPS) ready() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cert == nil || h.cert.Leaf == nil || time.Now().After(h.cert.Leaf.NotAfter) {
		return ""
	}
	return h.name
}

func (h *HTTPS) covers(name string) bool { return name != "" && h.ready() == name }

func (a *App) appURL() string {
	if !a.config().VPN.HTTPS { // ใบรับรองอาจมีไว้ให้เว็บสาธารณะอย่างเดียว
		return ""
	}
	if n, v := a.https.ready(), a.vpn.status(); n != "" && v.State == "on" && v.Name == n { // เปลี่ยนชื่อเครื่องแล้วต้องรอใบใหม่
		return "https://" + n + webPort(httpsPort(), 443)
	}
	return ""
}

func (a *App) httpsStatus() HTTPSStatus {
	c, v := a.config().VPN, a.vpn.status()
	s := HTTPSStatus{Name: v.Name}
	if u := a.appURL(); c.HTTPS && u != "" {
		return HTTPSStatus{State: "on", URL: u, QR: qrPNG(u), Name: v.Name}
	}
	a.https.mu.Lock()
	defer a.https.mu.Unlock()
	switch {
	case !c.HTTPS:
		s.State = "off"
	case v.State != "on":
		s.State = "vpn"
	case !v.certs:
		s.State = "enable"
	case a.https.detail != "" && !a.https.busy:
		s.State, s.Detail = "error", a.https.detail
	default:
		s.State = "issuing"
	}
	return s
}

// keepCert ขอใบเมื่อทุกอย่างพร้อม และมาดูใบที่ tailscaled ต่ออายุให้ทุก 12 ชั่วโมง
func (a *App) keepCert() {
	const again = 12 * time.Hour
	var next time.Time
	var wait time.Duration
	name := ""
	for ; ; time.Sleep(3 * time.Second) {
		v := a.vpn.status()
		if !a.wantCert() {
			a.https.set(nil, "", "")
			name = ""
			continue
		}
		if a.closing.Load() || v.State != "on" || !v.certs {
			continue
		}
		if v.Name != name {
			name, next, wait = v.Name, time.Time{}, 0
		}
		if time.Now().Before(next) {
			continue
		}
		cert, err := a.https.fetch(name)
		if a.wantCert() { // อาจออกจากบัญชีระหว่างรอ
			keepCerts(a.vpn.save) // เก็บแม้ล้มเหลว เพราะกุญแจบัญชี ACME ก็อยู่ในนั้น
		}
		if err != nil {
			// ถอยห่างขึ้นเรื่อย ๆ: Let's Encrypt ล็อกหนึ่งชั่วโมงเมื่อล้มเหลวเกิน 5 ครั้ง
			wait = min(max(2*wait, 10*time.Minute), 6*time.Hour)
			next = time.Now().Add(wait)
			a.https.fail(err)
			logf("https certificate: %v", err)
			continue
		}
		a.https.set(cert, name, "")
		next, wait = time.Now().Add(again), 0
	}
}

func (h *HTTPS) set(c *tls.Certificate, name, detail string) {
	h.mu.Lock()
	h.cert, h.name, h.detail = c, name, detail
	h.mu.Unlock()
}

func (h *HTTPS) fail(err error) {
	h.mu.Lock()
	h.detail = "ขอใบรับรองไม่สำเร็จ จะลองใหม่เอง: " + cutRunes(err.Error(), 300)
	h.mu.Unlock()
}

func (h *HTTPS) fetch(name string) (*tls.Certificate, error) {
	h.mu.Lock()
	h.busy = true
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.busy = false; h.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", "http://local-tailscaled.sock/localapi/v0/cert/"+name+"?type=pair", nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: tsHTTP.Transport}).Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, errors.New(strings.TrimSpace(string(b)))
	}
	c, err := tls.X509KeyPair(b, b)
	if err != nil {
		return nil, err
	}
	return &c, c.Leaf.VerifyHostname(name)
}

// keep คัดลอกใบและกุญแจลง USB เมื่อเปลี่ยน
func keepCerts(save func(string, []byte) error) {
	files := map[string][]byte{}
	ents, _ := os.ReadDir(vpnDir + "/certs")
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && fi.Size() < 64<<10 && len(files) < 10 {
			if b, err := os.ReadFile(filepath.Join(vpnDir, "certs", e.Name())); err == nil {
				files[e.Name()] = b
			}
		}
	}
	b, err := json.Marshal(files)
	if old, _ := os.ReadFile(filepath.Join(bootDir, certsSaved)); err != nil || len(files) == 0 || bytes.Equal(b, old) {
		return
	}
	if err := save(certsSaved, b); err != nil {
		logf("saving certificate: %v", err)
	}
}

// restoreCerts วางใบเดิมกลับก่อนเปิด tailscaled
func restoreCerts(from, vpnDir string) {
	b, err := os.ReadFile(filepath.Join(from, certsSaved))
	files := map[string][]byte{}
	if err != nil || json.Unmarshal(b, &files) != nil {
		return
	}
	dir := filepath.Join(vpnDir, "certs")
	os.MkdirAll(dir, 0700)
	for n, b := range files {
		if n != "" && n[0] != '.' && filepath.Base(n) == n {
			os.WriteFile(filepath.Join(dir, n), b, 0600)
		}
	}
}

// toHTTPS พาผู้ที่เปิดชื่อ VPN ด้วย HTTP ไปหน้าที่ติดตั้งแอปได้ ส่วนการเปิดด้วย IP ไม่ถูกแตะ
func (a *App) toHTTPS(w http.ResponseWriter, r *http.Request) bool {
	u := a.appURL()
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	name, _, _ := strings.Cut(strings.TrimPrefix(u, "https://"), ":")
	short, _, _ := strings.Cut(name, ".")
	if r.TLS != nil || u == "" || !fromVPN(r) || !strings.EqualFold(host, name) && !strings.EqualFold(host, short) {
		return false
	}
	http.Redirect(w, r, u+r.URL.RequestURI(), http.StatusFound)
	return true
}

// quietTLS ไม่ให้การจับมือที่ล้มเหลวรกจอ แต่ข้อผิดพลาดอื่น เช่น โปรแกรมล้มกลางคำขอ ต้องเห็น
type quietTLS struct{}

func (quietTLS) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte("TLS handshake error")) {
		logf("%s", bytes.TrimSpace(p))
	}
	return len(p), nil
}

func (a *App) serveTLS(port int, h http.Handler) error {
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		ErrorLog:     log.New(quietTLS{}, "", 0),
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}, // HTTP/1.1 แบบเดียวกับพอร์ต 80 ที่ทดสอบการส่งไฟล์แล้ว
		TLSConfig:    &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.https.get}}
	l, err := listenWeb(port)
	if err != nil {
		return err
	}
	return s.ServeTLS(l, "", "")
}
