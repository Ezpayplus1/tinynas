package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Public website: lets outsiders open one plugin's web page through Tailscale Funnel, without setting up the router.
// tailscaled sends raw TLS to gateAddr with a PROXY header that names the sender. Only that plugin is behind this gate,
// no admin page, files or API of the NAS, so there is no need to tell home and outside visitors apart

const (
	gateAddr  = "127.0.0.1:41643"
	gateConns = 128 // connections at the same time, all together
	gatePerIP = 32  // many phones share one address on mobile networks
	gateStall = 30 * time.Second
)

// funnelPorts: Funnel only has 443, 8443 and 10000. Never use 443, because tailscaled would take over the whole port
// and sending files over VPN on that port would be much slower
var funnelPorts = []uint16{8443, 10000}

// funnelTest can only be set when building the test version: the address of a fake relay instead of asking DNS
var funnelTest string

// ---- the gate ----

type gate struct {
	net.Listener
	mu    sync.Mutex
	perIP map[netip.Prefix]int
	total int
}

func (g *gate) Accept() (net.Conn, error) {
	c, err := g.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &gateConn{Conn: c, gate: g}, nil
}

func (g *gate) enter(k netip.Prefix) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.total >= gateConns || g.perIP[k] >= gatePerIP {
		return false
	}
	g.total++
	g.perIP[k]++
	return true
}

func (g *gate) leave(k netip.Prefix) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total--
	if g.perIP[k]--; g.perIP[k] <= 0 {
		delete(g.perIP, k)
	}
}

type gateConn struct {
	net.Conn
	gate    *gate
	once    sync.Once
	src     netip.AddrPort
	err     error
	mu      sync.Mutex
	counted bool
	closed  bool
}

// RemoteAddr is first called in the connection's own goroutine, so reading the header doesn't hold up others
func (c *gateConn) RemoteAddr() net.Addr {
	if c.once.Do(c.hello); !c.src.IsValid() {
		return c.Conn.RemoteAddr()
	}
	return net.TCPAddrFromAddrPort(c.src)
}

func (c *gateConn) Read(b []byte) (int, error) {
	if c.once.Do(c.hello); c.err != nil {
		return 0, c.err
	}
	return c.Conn.Read(b)
}

// Write cuts off people who stay connected without reading. Otherwise a few of them could keep everyone else out
func (c *gateConn) Write(b []byte) (int, error) {
	c.Conn.SetWriteDeadline(time.Now().Add(gateStall))
	return c.Conn.Write(b)
}

func (c *gateConn) SetWriteDeadline(time.Time) error { return nil }
func (c *gateConn) SetDeadline(t time.Time) error    { return c.Conn.SetReadDeadline(t) }

func (c *gateConn) Close() error {
	c.mu.Lock()
	if c.counted && !c.closed {
		c.gate.leave(netKey(c.src.Addr()))
	}
	c.closed = true
	c.mu.Unlock()
	return c.Conn.Close()
}

func (c *gateConn) hello() {
	c.Conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.Conn.SetReadDeadline(time.Time{})
	if c.src, c.err = readProxy(c.Conn); c.err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !c.gate.enter(netKey(c.src.Addr())) {
		c.err = errors.New("too many connections")
		return
	}
	c.counted = true
}

// readProxy reads a PROXY version 1 header byte by byte, so it doesn't eat the TLS data after it
func readProxy(r io.Reader) (src netip.AddrPort, err error) {
	bad := errors.New("bad PROXY header")
	var line []byte
	for b := make([]byte, 1); !bytes.HasSuffix(line, []byte("\r\n")); line = append(line, b[0]) {
		if len(line) >= 107 { // longest allowed by the specification
			return src, bad
		}
		if _, err := io.ReadFull(r, b); err != nil {
			return src, err
		}
	}
	f := strings.Split(string(line[:len(line)-2]), " ")
	if len(f) != 6 || f[0] != "PROXY" || f[1] != "TCP4" && f[1] != "TCP6" {
		return src, bad
	}
	ip, err := netip.ParseAddr(f[2])
	port, perr := strconv.ParseUint(f[4], 10, 16)
	if err != nil || perr != nil || ip.Zone() != "" || ip.Is4() != (f[1] == "TCP4") {
		return src, bad
	}
	return netip.AddrPortFrom(ip.Unmap(), uint16(port)), nil
}

// netKey is what counts as one person: with IPv6 a home gets a whole /64
func netKey(ip netip.Addr) netip.Prefix {
	n := 32
	if ip.Is6() {
		n = 64
	}
	p, _ := ip.Prefix(n)
	return p
}

// ---- behind the gate ----

// publicSite is the plugin the admin shows to outsiders. Only syncPlugins changes it
type publicSite struct {
	known bool   // the pool has been read. Before that nobody knows what the admin chose
	id    string // empty = not open
	h     http.Handler
}

// openToPublic covers every reason to open the gate: a plugin's website and share links
func (a *App) openToPublic() publicSite {
	s := a.plugins.publicSite()
	if a.config().Links.Public {
		s.id += "+links"
	}
	return s
}

func (pl *Plugins) publicSite() publicSite {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	return pl.public
}

func (m Manifest) canPublic() bool { return m.Web != nil && m.Web.Public && m.Web.Auth == "none" }

func (a *App) publicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 { // nothing here accepts data. Don't let anyone hold a connection by sending slowly
			http.NewResponseController(w).SetReadDeadline(time.Now().Add(time.Second))
			w.Header().Set("Connection", "close")
			failIn(w, a.lang(nil), "Read-only", http.StatusRequestEntityTooLarge)
			return
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		s, name := a.plugins.publicSite(), a.vpn.status().Name
		links := a.config().Links.Public
		switch {
		case name == "" || !strings.EqualFold(host, name):
			failIn(w, a.lang(nil), "Invalid host", http.StatusMisdirectedRequest)
		case links && strings.HasPrefix(r.URL.Path, linkPath) && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			r.Header.Del("Cookie")
			a.serveLink(w, r)
		case s.known && s.id == "":
			http.NotFound(w, r)
		case s.h == nil:
			w.Header().Set("Retry-After", "60")
			failIn(w, a.lang(nil), "This website is closed for now", http.StatusServiceUnavailable)
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			w.Header().Set("Allow", "GET, HEAD")
			failIn(w, a.lang(nil), "Read-only", http.StatusMethodNotAllowed)
		default:
			// the owner's browser sends NAS cookies too, because the machine name is the same
			r.Header.Del("Cookie")
			r.Header.Set(langHeader, a.lang(nil))
			r.Header.Del("Authorization")
			s.h.ServeHTTP(w, r)
		}
	})
}

func (a *App) publicServer() *http.Server {
	// don't set ReadTimeout: Go would also cut downloads that take longer
	return &http.Server{Handler: a.publicHandler(), ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 20 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(quietTLS{}, "", 0),
		HTTP2:     &http.HTTP2Config{MaxConcurrentStreams: 32},
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.https.get}}
}

// ---- turning Funnel on and off ----

type Funnel struct {
	op sync.Mutex // one change to tailscaled's settings at a time
	mu sync.Mutex
	st funnelState
}

type funnelState struct {
	port  uint16
	name  string // the name that was opened successfully from the internet
	err   string
	fault string // can't be set up, a person has to fix it
	link  string // Tailscale's permission page
}

type PublicStatus struct {
	State  string `json:"state"` // vpn, unsupported, enable, opening, on, error
	URL    string `json:"url,omitempty"`
	Link   string `json:"link,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (f *Funnel) get() funnelState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *Funnel) edit(change func(*funnelState)) {
	f.mu.Lock()
	change(&f.st)
	f.mu.Unlock()
}

func (a *App) publicStatus() PublicStatus {
	v, st := a.vpn.status(), a.funnel.get()
	a.https.mu.Lock()
	certErr := a.https.detail
	a.https.mu.Unlock()
	p := PublicStatus{}
	if v.Name != "" && st.port != 0 {
		p.URL = fmt.Sprintf("https://%s:%d", v.Name, st.port)
	}
	switch {
	case v.State != "on":
		return PublicStatus{State: "vpn"}
	case !v.funnel && a.config().VPN.Server != "" && !usesHostVPN():
		return PublicStatus{State: "unsupported"}
	case !v.funnel:
		return PublicStatus{State: "enable", Link: st.link}
	case st.fault != "":
		return PublicStatus{State: "error", Detail: st.fault}
	case !a.https.covers(v.Name) && certErr != "":
		p.State, p.Detail = "error", certErr
	case st.name == v.Name && st.err == "":
		p.State = "on"
	case st.name == v.Name:
		p.State, p.Detail = "error", st.err
	default:
		p.State, p.Detail = "opening", st.err
	}
	return p
}

// wantCert: one certificate serves both the phone app and the public website
func (a *App) wantCert() bool { return a.config().VPN.HTTPS || a.openToPublic().id != "" }

// keepPublic keeps tailscaled open to the internet exactly as the admin chose, and tries the address from the internet to know that it really works
func (a *App) keepPublic() {
	var srv *http.Server
	var check, ask, apply time.Time
	misses, clean, was := 0, false, ""
	fail := func(msg string) { // keep trying, but don't flood the log
		if apply = time.Now().Add(15 * time.Second); a.funnel.get().fault != msg {
			logf("public site: %s", msg)
			a.funnel.edit(func(s *funnelState) { s.fault = msg })
		}
	}
	for ; ; time.Sleep(3 * time.Second) {
		v, s := a.vpn.status(), a.openToPublic()
		if a.closing.Load() {
			return
		}
		if v.State != "on" {
			clean, was = false, ""
			continue
		}
		if !s.known {
			continue
		}
		if now := v.Name + " " + s.id; now != was { // just changed, don't wait for the next round
			was, apply = now, time.Time{}
		}
		if s.id == "" {
			if srv != nil {
				srv.Close()
				srv = nil
			}
			if clean || time.Now().Before(apply) {
				continue
			}
			if _, err := a.applyFunnel(false, v.Name); err != nil {
				fail("Couldn't turn off Funnel: " + cutRunes(err.Error(), 200))
				continue
			}
			clean = true
			a.funnel.edit(func(s *funnelState) { *s = funnelState{} })
			check, ask, misses = time.Time{}, time.Time{}, 0
			continue
		}
		clean = false
		if !v.funnel {
			if time.Now().After(ask) {
				ask = time.Now().Add(10 * time.Minute)
				link := funnelLink()
				a.funnel.edit(func(s *funnelState) { s.link = link })
			}
			continue
		}
		if srv == nil { // open the gate before sending anyone to it
			l, err := net.Listen("tcp4", gateAddr)
			if err != nil {
				fail("Another program is using the internal port " + gateAddr)
				continue
			}
			srv = a.publicServer()
			go srv.ServeTLS(&gate{Listener: l, perIP: map[netip.Prefix]int{}}, "", "")
		}
		if !a.https.covers(v.Name) {
			continue
		}
		if time.Now().After(apply) {
			port, err := a.applyFunnel(true, v.Name)
			if err != nil {
				fail("Couldn't set up Funnel: " + cutRunes(err.Error(), 200))
				continue
			}
			apply = time.Now().Add(time.Minute)
			a.funnel.edit(func(s *funnelState) {
				if s.fault = ""; s.port != port || s.name != v.Name {
					s.port, s.name, s.err, check = port, "", "", time.Time{}
				}
			})
		}
		if time.Now().Before(check) || a.funnel.get().fault != "" {
			continue
		}
		err := a.reachable(v.Name, a.funnel.get().port)
		a.funnel.edit(func(s *funnelState) {
			if err == nil {
				s.name, s.err, misses = v.Name, "", 0
				check = time.Now().Add(15 * time.Minute)
				return
			}
			check = time.Now().Add(20 * time.Second)
			if misses++; s.name != v.Name || misses >= 3 { // one miss may only be a network hiccup
				s.err = cutRunes(err.Error(), 200)
			}
		})
	}
}

// dropPublic takes the name out of the machine's Tailscale before this program stops, so no port is left without anyone behind it
func (a *App) dropPublic() {
	if usesHostVPN() && a.vpn.status().State == "on" {
		if _, err := a.applyFunnel(false, ""); err != nil {
			logf("public site: %v", err)
		}
	}
}

// planFunnel changes only our port, other settings belong to the machine's owner. It returns the port used
func planFunnel(conf map[string]any, on bool, name string, busy func(uint16) bool) (uint16, error) {
	section := func(k string) map[string]any {
		m, _ := conf[k].(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		return m
	}
	tcp, open, web := section("TCP"), section("AllowFunnel"), section("Web")
	ours := func(port string) bool {
		h, _ := tcp[port].(map[string]any)
		return h != nil && h["TCPForward"] == gateAddr
	}
	uses := func(m map[string]any, port string) bool {
		for k := range m {
			if strings.HasSuffix(k, ":"+port) {
				return true
			}
		}
		return false
	}
	var port uint16
	if on {
		for _, p := range funnelPorts { // a link already given out must not change
			if port == 0 && ours(strconv.Itoa(int(p))) {
				port = p
			}
		}
		for _, p := range funnelPorts {
			if n := strconv.Itoa(int(p)); port == 0 && tcp[n] == nil && !uses(web, n) && !uses(open, n) && !busy(p) {
				port = p
			}
		}
		if port == 0 {
			return 0, errors.New("Ports 8443 and 10000 are both in use")
		}
	}
	for n := range tcp {
		if ours(n) {
			delete(tcp, n)
			for k := range open {
				if strings.HasSuffix(k, ":"+n) {
					delete(open, k)
				}
			}
		}
	}
	if on {
		n := strconv.Itoa(int(port))
		tcp[n] = map[string]any{"TCPForward": gateAddr, "ProxyProtocol": 1.0}
		open[name+":"+n] = true
	}
	for k, m := range map[string]map[string]any{"TCP": tcp, "AllowFunnel": open} {
		if delete(conf, k); len(m) > 0 {
			conf[k] = m
		}
	}
	return port, nil
}

func (a *App) applyFunnel(on bool, name string) (uint16, error) {
	a.funnel.op.Lock()
	defer a.funnel.op.Unlock()
	if on && a.closing.Load() {
		return 0, errors.New("Closing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	load := func() (now, edit map[string]any, err error) { // two copies that share no memory
		var raw json.RawMessage
		if err = tsCall(ctx, "GET", "serve-config", nil, &raw); err != nil {
			return
		}
		for _, m := range []*map[string]any{&now, &edit} {
			if err = json.Unmarshal(raw, m); err != nil {
				return
			}
			if *m == nil {
				*m = map[string]any{}
			}
			for _, k := range []string{"TCP", "AllowFunnel"} { // an empty part and a missing one are the same thing
				if l, ok := (*m)[k].(map[string]any); (*m)[k] == nil || ok && len(l) == 0 {
					delete(*m, k)
				}
			}
		}
		return
	}
	old, conf, err := load()
	if err != nil {
		return 0, err
	}
	port, err := planFunnel(conf, on, name, a.portBusy)
	if err != nil || reflect.DeepEqual(old, conf) {
		return port, err
	}
	if err := tsCall(ctx, "POST", "serve-config", conf, nil); err != nil || !on {
		return port, err
	}
	now, undo, err := load()
	if err != nil {
		return port, err
	}
	tcp, _ := now["TCP"].(map[string]any)
	got, _ := tcp[strconv.Itoa(int(port))].(map[string]any)
	ours := got["TCPForward"] == gateAddr
	if ours && got["ProxyProtocol"] == 1.0 {
		return port, nil
	}
	planFunnel(undo, false, "", nil)
	tsCall(ctx, "POST", "serve-config", undo, nil)
	if ours { // old versions don't know ProxyProtocol and drop it silently
		return 0, errors.New("Tailscale on this machine is too old. Update Tailscale first")
	}
	b, _ := json.Marshal(tcp)
	return 0, fmt.Errorf("Tailscale didn't keep the setting. It has %s", b)
}

// portBusy: a port used by the NAS or a plugin. tailscaled would take its connections over VPN
func (a *App) portBusy(port uint16) bool {
	pl := &a.plugins
	pl.mu.Lock()
	defer pl.mu.Unlock()
	is := func(p fwPort) bool { return p.Proto == 6 && p.Port == port }
	return int(port) == httpPort() || int(port) == httpsPort() || slices.ContainsFunc(pl.declared, is) ||
		slices.ContainsFunc(pl.opened.Plugins, is) || slices.ContainsFunc(pl.opened.Containers, is)
}

// funnelLink asks Tailscale for the link that allows Funnel in this account. If that fails it returns nothing and the page explains how to do it by hand
func funnelLink() string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var q struct{ URL string }
	if err := tsCall(ctx, "POST", "query-feature?feature=funnel", map[string]any{}, &q); err != nil {
		return ""
	}
	if u, err := url.Parse(q.URL); err != nil || u.Scheme != "https" || u.Host != "tailscale.com" && !strings.HasSuffix(u.Host, ".tailscale.com") {
		return ""
	}
	return q.URL
}

var tailnetNets = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix(vpnNet6)}

// publicAddr finds the address outsiders see. The home's or Tailscale's DNS may give an internal one, so public DNS servers are asked too
func publicAddr(ctx context.Context, name string) (netip.Addr, error) {
	via := func(server string) *net.Resolver {
		return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, server)
		}}
	}
	for _, r := range []*net.Resolver{net.DefaultResolver, via("1.1.1.1:53"), via("8.8.8.8:53")} {
		one, cancel := context.WithTimeout(ctx, 6*time.Second) // a first server that hangs must not use up the next one's time
		ips, _ := r.LookupNetIP(one, "ip4", name+".")
		cancel()
		for _, ip := range ips {
			if ip = ip.Unmap(); ip.IsGlobalUnicast() && !ip.IsPrivate() && !tailnetNets[0].Contains(ip) {
				return ip, nil
			}
		}
	}
	return netip.Addr{}, errors.New("This name isn't in DNS yet. It usually takes up to 10 minutes")
}

// reachable connects from the internet the way outsiders do, and checks that the other end holds the same certificate as ours
func (a *App) reachable(name string, port uint16) error {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	addr := funnelTest
	if addr == "" {
		ip, err := publicAddr(ctx, name)
		if err != nil {
			return err
		}
		addr = netip.AddrPortFrom(ip, port).String()
	}
	mine, err := a.https.get(nil)
	if err != nil {
		return err
	}
	c, err := (&tls.Dialer{Config: &tls.Config{ServerName: name, InsecureSkipVerify: true, // compared with our own certificate as a whole, stricter than checking the name
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || !bytes.Equal(s.PeerCertificates[0].Raw, mine.Certificate[0]) {
				return errors.New("The address doesn't lead to this NAS")
			}
			return nil
		}}}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return fmt.Errorf("Can't connect from the internet: %w", err)
	}
	return c.Close()
}

// canFunnel checks what Tailscale allows this machine: it needs HTTPS, Funnel and our port
func canFunnel(caps map[string]json.RawMessage) bool {
	_, h := caps["https"]
	_, f := caps["funnel"]
	if !h || !f {
		return false
	}
	allowed := func(port uint16) bool {
		for k := range caps {
			if s, ok := strings.CutPrefix(k, "https://tailscale.com/cap/funnel-ports?ports="); ok {
				s, _ = url.QueryUnescape(s)
				for p := range strings.SplitSeq(s, ",") {
					lo, hi, ranged := strings.Cut(p, "-")
					if !ranged {
						hi = lo
					}
					a, err1 := strconv.Atoi(lo)
					b, err2 := strconv.Atoi(hi)
					if err1 == nil && err2 == nil && a <= int(port) && int(port) <= b {
						return true
					}
				}
			}
		}
		return false
	}
	return !slices.ContainsFunc(funnelPorts, func(p uint16) bool { return !allowed(p) })
}
