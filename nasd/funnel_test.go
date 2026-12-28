package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const siteName = "tinynas.tail1.ts.net"

func TestReadProxy(t *testing.T) {
	r := bufio.NewReader(strings.NewReader("PROXY TCP4 203.0.113.9 100.64.0.1 5555 4443\r\nTLS"))
	if a, err := readProxy(r); err != nil || a.String() != "203.0.113.9:5555" {
		t.Fatal(a, err)
	}
	if rest, _ := io.ReadAll(r); string(rest) != "TLS" {
		t.Fatalf("ate the data that follows %q", rest)
	}
	if a, err := readProxy(strings.NewReader("PROXY TCP6 2001:db8::7 ::1 5 6\r\n")); err != nil || a.String() != "[2001:db8::7]:5" {
		t.Fatal(a, err)
	}
	for _, s := range []string{"", "PROXY", "GET / HTTP/1.1\r\n", "PROXY UNKNOWN\r\n", "PROXY TCP4 1.2.3.4 1.1.1.1 5\r\n", "PROXY TCP4 ::1 1.1.1.1 5 6\r\n", "PROXY TCP6 1.2.3.4 ::1 5 6\r\n",
		"PROXY TCP4 1.2.3.4 1.1.1.1 70000 6\r\n", "PROXY TCP4 1.2.3 1.1.1.1 5 6\r\n", "PROXY TCP6 fe80::1%eth0 ::1 5 6\r\n", "\x16\x03\x01" + strings.Repeat("x", 500), "PROXY TCP4 1.2.3.4 1.1.1.1 5 6\n"} {
		if a, err := readProxy(strings.NewReader(s)); err == nil || a.IsValid() {
			t.Errorf("must refuse %q", s)
		}
	}
}

func TestCanFunnel(t *testing.T) {
	caps := func(ks ...string) map[string]json.RawMessage {
		m := map[string]json.RawMessage{}
		for _, k := range ks {
			m[k] = nil
		}
		return m
	}
	const p = "https://tailscale.com/cap/funnel-ports?ports="
	if !canFunnel(caps("https", "funnel", p+"443,8443,10000")) || !canFunnel(caps("https", "funnel", p+"80,8000-10000")) || !canFunnel(caps("https", "funnel", p+"443%2C8443%2C10000")) {
		t.Fatal("must work")
	}
	for _, c := range [][]string{{}, {"https", "funnel"}, {"https", p + "8443,10000"}, {"funnel", p + "8443,10000"}, {"https", "funnel", p + "8443"}, {"https", "funnel", p + "1-2,x"}} {
		if canFunnel(caps(c...)) {
			t.Error("must not work", c)
		}
	}
}

// the owner's own Tailscale settings must all remain, whether the public website is on or off
func TestPlanFunnel(t *testing.T) {
	free := func(uint16) bool { return false }
	parse := func(s string) (m map[string]any) {
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return
	}
	const mine = `"8443":{"TCPForward":"127.0.0.1:41643","ProxyProtocol":1}`
	const theirs = `"443":{"HTTPS":true},"5432":{"TCPForward":"127.0.0.1:5432"}`
	const web = `"Web":{"n:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3000"}}}},"Services":{"svc:x":{}}`
	for i, c := range []struct {
		from string
		on   bool
		busy func(uint16) bool
		port uint16
		to   string
	}{
		{`{}`, true, free, 8443, `{"TCP":{` + mine + `},"AllowFunnel":{"n:8443":true}}`},
		{`{` + web + `,"TCP":{` + theirs + `},"AllowFunnel":{"n:443":true}}`, true, free, 8443, `{` + web + `,"TCP":{` + theirs + `,` + mine + `},"AllowFunnel":{"n:443":true,"n:8443":true}}`},
		{`{` + web + `,"TCP":{` + theirs + `,` + mine + `},"AllowFunnel":{"n:443":true,"n:8443":true}}`, false, free, 0, `{` + web + `,"TCP":{` + theirs + `},"AllowFunnel":{"n:443":true}}`},
		{`{"TCP":{` + mine + `},"AllowFunnel":{"old:8443":true}}`, true, free, 8443, `{"TCP":{` + mine + `},"AllowFunnel":{"n:8443":true}}`},
		{`{"TCP":{"8443":{"HTTPS":true}}}`, true, free, 10000, `{"TCP":{"8443":{"HTTPS":true},"10000":{"TCPForward":"127.0.0.1:41643","ProxyProtocol":1}},"AllowFunnel":{"n:10000":true}}`},
		{`{}`, true, func(p uint16) bool { return p == 8443 }, 10000, `{"TCP":{"10000":{"TCPForward":"127.0.0.1:41643","ProxyProtocol":1}},"AllowFunnel":{"n:10000":true}}`},
		// a link already given out doesn't change its port, even when the first port becomes free
		{`{"TCP":{"10000":{"TCPForward":"127.0.0.1:41643","ProxyProtocol":1}},"AllowFunnel":{"n:10000":true}}`, true, free, 10000, `{"TCP":{"10000":{"TCPForward":"127.0.0.1:41643","ProxyProtocol":1}},"AllowFunnel":{"n:10000":true}}`},
		{`{"TCP":{` + mine + `},"AllowFunnel":{"n:8443":true}}`, false, free, 0, `{}`},
	} {
		m := parse(c.from)
		port, err := planFunnel(m, c.on, "n", c.busy)
		if err != nil || port != c.port || !reflect.DeepEqual(m, parse(c.to)) {
			b, _ := json.Marshal(m)
			t.Errorf("case %d: %d %v\ngot %s\nwant %s", i, port, err, b, c.to)
		}
	}
	m := parse(`{"TCP":{"8443":{"HTTPS":true}}}`)
	if _, err := planFunnel(m, true, "n", func(p uint16) bool { return p == 10000 }); err == nil || !reflect.DeepEqual(m, parse(`{"TCP":{"8443":{"HTTPS":true}}}`)) {
		t.Error("with all ports taken the old value must not be touched", err, m)
	}
}

func TestPublicManifest(t *testing.T) {
	for auth, good := range map[string]bool{"none": true, "user": false, "admin": false} {
		m := Manifest{API: 1, ID: "xy", Name: "x", Version: "1", Arch: "amd64", Exec: []string{"bin/x"}, MemoryMB: 64, Web: &PluginWeb{Port: 9000, Auth: auth, Public: true}}
		if err := m.check(); (err == nil) != good {
			t.Error(auth, err)
		}
	}
}

// siteNAS opens the real gate on a random port. Behind it is a plugin that answers with what it received
type siteNAS struct {
	*App
	t    *testing.T
	addr string
}

func newSiteNAS(t *testing.T) siteNAS {
	a := testApp()
	a.vpn.setStatus(VPNStatus{State: "on", Name: siteName, certs: true, funnel: true})
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{siteName}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	a.https.set(&tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k, Leaf: leaf}, siteName, "")
	sock := filepath.Join(t.TempDir(), "http.sock")
	pl, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ps := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			io.CopyN(w, zeros{}, 64<<20)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "host": r.Host, "head": r.Header})
	})}
	go ps.Serve(pl)
	a.plugins.public = publicSite{known: true, id: "web", h: a.pluginHandler(installed{Manifest: Manifest{ID: "web", Web: &PluginWeb{Port: 8080, Auth: "none", Public: true}}}, sock)}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := a.publicServer()
	go s.ServeTLS(&gate{Listener: l, perIP: map[netip.Prefix]int{}}, "", "")
	t.Cleanup(func() { s.Close(); ps.Close() })
	return siteNAS{a, t, l.Addr().String()}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { return len(b), nil }

func (n siteNAS) dial(from string) (*tls.Conn, error) {
	c, err := net.Dial("tcp4", n.addr)
	if err != nil {
		n.t.Fatal(err)
	}
	fam := "TCP4"
	if strings.Contains(from, ":") {
		fam = "TCP6"
	}
	if from != "" {
		fmt.Fprintf(c, "PROXY %s %s 100.64.0.1 5555 4443\r\n", fam, from)
	}
	c.SetDeadline(time.Now().Add(20 * time.Second))
	s := tls.Client(c, &tls.Config{ServerName: siteName, InsecureSkipVerify: true})
	if err := s.Handshake(); err != nil {
		c.Close()
		return nil, err
	}
	return s, nil
}

func (n siteNAS) do(method, path, head, body string) (int, string) {
	n.t.Helper()
	c, err := n.dial("203.0.113.9")
	if err != nil {
		n.t.Fatal(err)
	}
	defer c.Close()
	if !strings.Contains(head, "Host:") {
		head += "Host: " + siteName + ":8443\r\n"
	}
	fmt.Fprintf(c, "%s %s HTTP/1.1\r\n%s\r\n%s", method, path, head, body)
	r, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: method})
	if err != nil {
		n.t.Fatal(method, path, err)
	}
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

func TestPublicSite(t *testing.T) {
	n := newSiteNAS(t)
	code, body := n.do("GET", "/hello", "Cookie: s=secret; u=x; other=1\r\nAuthorization: Basic eDp5\r\nX-Tinynas-User: admin\r\nX-Forwarded-For: 10.0.0.1\r\n", "")
	if code != 200 || !strings.Contains(body, `"path":"/hello"`) || !strings.Contains(body, `"X-Forwarded-For":["203.0.113.9"]`) {
		t.Fatal(code, body)
	}
	for _, s := range []string{"secret", "other", "eDp5", "admin", "10.0.0.1"} {
		if strings.Contains(body, s) {
			t.Error("reached the plugin", s, body)
		}
	}
	// the NAS pages don't exist behind this gate, every address goes to the plugin
	for _, p := range []string{"/admin", "/api/state", "/files/api/list", "/setup"} {
		if code, body := n.do("GET", p, "", ""); code != 200 || !strings.Contains(body, `"path":"`+p+`"`) {
			t.Error(p, code, body)
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "OPTIONS", "PROPFIND"} {
		if code, _ := n.do(m, "/", "", ""); code != 405 {
			t.Error(m, code)
		}
	}
	for _, h := range []string{"evil.example", "tinynas", "192.168.1.5", ""} {
		if code, _ := n.do("GET", "/", "Host: "+h+"\r\n", ""); code != 421 {
			t.Error("host", h, code)
		}
	}
	start := time.Now()
	if code, _ := n.do("GET", "/", "Content-Length: 100000\r\n", "x"); code != 413 || time.Since(start) > 3*time.Second {
		t.Error("data left half sent", code, time.Since(start))
	}
	n.plugins.mu.Lock()
	n.plugins.public.h = nil
	n.plugins.mu.Unlock()
	if code, _ := n.do("GET", "/", "", ""); code != 503 {
		t.Error("plugin stopped", code)
	}
}

func TestPublicGate(t *testing.T) {
	n := newSiteNAS(t)
	if c, err := n.dial(""); err == nil {
		c.Close()
		t.Fatal("must not connect without a PROXY header")
	}
	var open []*tls.Conn
	defer func() {
		for _, c := range open {
			c.Close()
		}
	}()
	fill := func(from string, want int) {
		t.Helper()
		got := 0
		for range want + 3 {
			if c, err := n.dial(from); err == nil {
				open = append(open, c)
				got++
			}
		}
		if got != want {
			t.Fatalf("%s could open %d connections, want %d", from, got, want)
		}
	}
	fill("203.0.113.9", gatePerIP)
	fill("2001:db8::1", gatePerIP)
	if _, err := n.dial("2001:db8::ffff"); err == nil {
		t.Fatal("a new address in the same /64 must count as the same person")
	}
	fill("203.0.113.10", gatePerIP)
	fill("203.0.113.11", gateConns-3*gatePerIP)
	if _, err := n.dial("203.0.113.12"); err == nil {
		t.Fatal("over the total limit")
	}
	for _, c := range open {
		c.Close()
	}
	open = nil
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if c, err := n.dial("203.0.113.9"); err == nil {
			c.Close()
			break
		} else if time.Now().After(end) {
			t.Fatal("closing a connection must give its place back", err)
		}
	}
}

// a slow download that is still being read must finish, even if it takes longer than the time allowed for headers
func TestPublicSlowDownload(t *testing.T) {
	t.Parallel()
	n := newSiteNAS(t)
	c, err := n.dial("203.0.113.9")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Minute))
	fmt.Fprintf(c, "GET /big HTTP/1.1\r\nHost: %s:8443\r\n\r\n", siteName)
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	total, start := int64(0), time.Now()
	for {
		m, err := io.CopyN(io.Discard, r.Body, 5<<20)
		if total += m; err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(total, err)
		}
		time.Sleep(time.Second)
	}
	if total != 64<<20 || time.Since(start) < 11*time.Second {
		t.Fatal(total, time.Since(start))
	}
}

func TestReachable(t *testing.T) {
	n := newSiteNAS(t)
	p := relay(t, n.addr)
	old := funnelTest
	defer func() { funnelTest = old }()
	funnelTest = p
	if err := n.reachable(siteName, 8443); err != nil {
		t.Fatal(err)
	}
	other := newSiteNAS(t)
	funnelTest = relay(t, other.addr)
	if err := n.reachable(siteName, 8443); err == nil {
		t.Fatal("a certificate for another machine must not pass")
	}
}

// relay does what Tailscale does: adds the PROXY header and passes on
func relay(t *testing.T, to string) string {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			d, err := net.Dial("tcp4", to)
			if err != nil {
				c.Close()
				continue
			}
			fmt.Fprint(d, "PROXY TCP4 203.0.113.9 100.64.0.1 5555 8443\r\n")
			go func() { io.Copy(d, c); d.Close() }()
			go func() { io.Copy(c, d); c.Close() }()
		}
	}()
	return l.Addr().String()
}

// a fake tailscaled that keeps the settings it gets, or always answers with stuck. Old versions don't know ProxyProtocol and drop that field silently
func fakeTailscaled(t *testing.T, old bool, start string, stuck ...string) (now func() string, posts *int) {
	conf, posts := start, new(int)
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "ts.sock"))
	if err != nil {
		t.Fatal(err)
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			b, _ := io.ReadAll(r.Body)
			*posts++
			if conf = string(b); old {
				conf = strings.ReplaceAll(conf, `"ProxyProtocol":1,`, "")
			}
			if stuck != nil {
				conf = stuck[0]
			}
			return
		}
		io.WriteString(w, conf)
	})}
	go s.Serve(l)
	was := tsHTTP
	tsHTTP = &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return net.Dial("unix", l.Addr().String()) }}}
	t.Cleanup(func() { tsHTTP = was; s.Close() })
	return func() string { return conf }, posts
}

func TestApplyFunnel(t *testing.T) {
	a := testApp()
	now, posts := fakeTailscaled(t, false, "null")
	for range 3 {
		if p, err := a.applyFunnel(true, "n"); err != nil || p != 8443 {
			t.Fatal(p, err)
		}
	}
	if *posts != 1 {
		t.Error("the same value must not be written again", *posts)
	}
	for range 2 {
		if _, err := a.applyFunnel(false, "n"); err != nil {
			t.Fatal(err)
		}
	}
	if *posts != 2 || now() != "{}" {
		t.Error(*posts, now())
	}
	const theirs = `{"TCP":{"5432":{"TCPForward":"127.0.0.1:5432"}}}`
	now, _ = fakeTailscaled(t, true, theirs)
	if _, err := a.applyFunnel(true, "n"); err == nil || !strings.Contains(err.Error(), "too old") || now() != theirs {
		t.Error("an old version must ask for an update and leave nothing behind", err, now())
	}
	fakeTailscaled(t, false, "null", "null")
	if _, err := a.applyFunnel(true, "n"); err == nil || strings.Contains(err.Error(), "too old") || !strings.Contains(err.Error(), "didn't keep") {
		t.Error("a setting that vanished is not about the version", err)
	}
	a.closing.Store(true)
	if _, err := a.applyFunnel(true, "n"); err == nil {
		t.Error("must not open again while closing")
	}
}
