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

// HTTPS for the phone app: browsers only allow installing apps and notifications on pages with a real certificate.
// tailscaled gets one from Let's Encrypt for tinynas.<tailnet>.ts.net. The NAS pages only open over VPN. The public website is in funnel.go

const certsSaved = "tailscale-certs.json" // on the USB drive: Let's Encrypt gives the same certificate only 5 times a week, so never ask again at every boot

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

// ready returns the name that really opens with HTTPS right now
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
	if !a.config().VPN.HTTPS { // the certificate may be there only for the public website
		return ""
	}
	if n, v := a.https.ready(), a.vpn.status(); n != "" && v.State == "on" && v.Name == n { // after renaming the machine, wait for a new certificate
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

// keepCert gets a certificate when everything is ready, and looks for one renewed by tailscaled every 12 hours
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
		if a.wantCert() { // may have signed out while waiting
			keepCerts(a.vpn.save) // kept even after a failure, because the ACME account key is in there too
		}
		if err != nil {
			// wait longer each time: Let's Encrypt locks out for an hour after 5 failures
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
	h.detail = "Couldn't get a certificate. It will try again by itself: " + cutRunes(err.Error(), 300)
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

// keep copies the certificate and key to the USB drive when they change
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

// restoreCerts puts the old certificate back before tailscaled starts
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

// toHTTPS sends people who opened the VPN name over HTTP to the page that can install the app. Opening by IP is left alone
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

// quietTLS keeps failed handshakes out of the log, but other errors, such as a crash in a request, must be seen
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
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}, // HTTP/1.1, the same as port 80 where sending files was tested
		TLSConfig:    &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.https.get}}
	l, err := listenWeb(port)
	if err != nil {
		return err
	}
	return s.ServeTLS(l, "", "")
}
