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

// เว็บสาธารณะ: ให้คนนอกเปิดหน้าเว็บของปลั๊กอินหนึ่งตัวได้ผ่าน Tailscale Funnel โดยไม่ต้องตั้งเราเตอร์
// tailscaled ส่ง TLS ดิบมาที่ gateAddr พร้อมหัว PROXY ที่บอกต้นทาง หลังประตูนี้มีแค่ปลั๊กอินตัวนั้น
// ไม่มีหน้าผู้ดูแล ไฟล์ หรือ API ของ NAS อยู่เลย จึงไม่ต้องแยกว่าใครมาจากในบ้านหรือข้างนอก

const (
	gateAddr  = "127.0.0.1:41643"
	gateConns = 128 // สายพร้อมกันทั้งหมด
	gatePerIP = 32  // เน็ตมือถือหลายคนใช้ที่อยู่เดียวกัน
	gateStall = 30 * time.Second
)

// funnelPorts: Funnel มีแค่ 443, 8443 และ 10000 ห้ามใช้ 443 เพราะ tailscaled จะรับแทนเราทั้งพอร์ต
// การส่งไฟล์ผ่าน VPN ที่พอร์ตนั้นจะช้าลงมาก
var funnelPorts = []uint16{8443, 10000}

// funnelTest ใส่ได้เฉพาะตอนบิลด์ชุดทดสอบ: ที่อยู่ของรีเลย์จำลองแทนที่จะถาม DNS
var funnelTest string

// ---- ประตู ----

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

// RemoteAddr ถูกเรียกครั้งแรกในงานของสายนั้นเอง การอ่านหัวจึงไม่ขวางสายอื่น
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

// Write ตัดคนที่ต่อค้างไว้แต่ไม่รับข้อมูล ไม่อย่างนั้นไม่กี่คนก็กันคนอื่นได้หมด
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

// readProxy อ่านหัว PROXY รุ่น 1 ทีละไบต์ ไม่ให้กินข้อมูล TLS ที่ตามมา
func readProxy(r io.Reader) (src netip.AddrPort, err error) {
	bad := errors.New("bad PROXY header")
	var line []byte
	for b := make([]byte, 1); !bytes.HasSuffix(line, []byte("\r\n")); line = append(line, b[0]) {
		if len(line) >= 107 { // ยาวที่สุดตามข้อกำหนด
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

// netKey คือหน่วยที่นับเป็นหนึ่งคน: IPv6 หนึ่งบ้านได้ทั้ง /64
func netKey(ip netip.Addr) netip.Prefix {
	n := 32
	if ip.Is6() {
		n = 64
	}
	p, _ := ip.Prefix(n)
	return p
}

// ---- หลังประตู ----

// publicSite คือปลั๊กอินที่ผู้ดูแลให้คนนอกเห็น เปลี่ยนได้เฉพาะใน syncPlugins
type publicSite struct {
	known bool   // อ่านพูลได้แล้ว ก่อนหน้านั้นยังไม่รู้ว่าผู้ดูแลเลือกอะไรไว้
	id    string // ว่าง = ไม่ได้เปิด
	h     http.Handler
}

// openToPublic รวมทุกเหตุผลที่ต้องเปิดประตู: เว็บของปลั๊กอิน และลิงก์แชร์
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
		if r.ContentLength != 0 { // ไม่มีอะไรรับข้อมูลเข้า ห้ามให้ใครค้างสายไว้ด้วยการส่งช้า ๆ
			http.NewResponseController(w).SetReadDeadline(time.Now().Add(time.Second))
			w.Header().Set("Connection", "close")
			http.Error(w, "อ่านได้อย่างเดียว", http.StatusRequestEntityTooLarge)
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
			http.Error(w, "host ไม่ถูกต้อง", http.StatusMisdirectedRequest)
		case links && strings.HasPrefix(r.URL.Path, linkPath) && (r.Method == http.MethodGet || r.Method == http.MethodHead):
			r.Header.Del("Cookie")
			a.serveLink(w, r)
		case s.known && s.id == "":
			http.NotFound(w, r)
		case s.h == nil:
			w.Header().Set("Retry-After", "60")
			http.Error(w, "เว็บนี้ปิดอยู่ชั่วคราว", http.StatusServiceUnavailable)
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "อ่านได้อย่างเดียว", http.StatusMethodNotAllowed)
		default:
			// เบราว์เซอร์ของเจ้าของส่งคุกกี้ของ NAS มาด้วยเพราะเป็นชื่อเครื่องเดียวกัน
			r.Header.Del("Cookie")
			r.Header.Del("Authorization")
			s.h.ServeHTTP(w, r)
		}
	})
}

func (a *App) publicServer() *http.Server {
	// ห้ามตั้ง ReadTimeout: Go จะตัดการดาวน์โหลดที่นานกว่านั้นด้วย
	return &http.Server{Handler: a.publicHandler(), ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 20 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(quietTLS{}, "", 0),
		HTTP2:     &http.HTTP2Config{MaxConcurrentStreams: 32},
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.https.get}}
}

// ---- เปิดปิด Funnel ----

type Funnel struct {
	op sync.Mutex // แก้ค่าใน tailscaled ทีละครั้ง
	mu sync.Mutex
	st funnelState
}

type funnelState struct {
	port  uint16
	name  string // ชื่อที่ลองเปิดจากอินเทอร์เน็ตแล้วได้
	err   string
	fault string // ตั้งค่าไม่ได้ ต้องให้คนแก้
	link  string // หน้าอนุญาตของ Tailscale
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

// wantCert: ใบรับรองใบเดียวใช้ทั้งแอปบนมือถือและเว็บสาธารณะ
func (a *App) wantCert() bool { return a.config().VPN.HTTPS || a.openToPublic().id != "" }

// keepPublic ให้ tailscaled เปิดรับจากอินเทอร์เน็ตตรงกับที่ผู้ดูแลตั้งไว้เสมอ และลองเข้าจากอินเทอร์เน็ตเองเพื่อให้รู้ว่าใช้ได้จริง
func (a *App) keepPublic() {
	var srv *http.Server
	var check, ask, apply time.Time
	misses, clean, was := 0, false, ""
	fail := func(msg string) { // ลองใหม่เรื่อย ๆ แต่ไม่ท่วมบันทึก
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
		if now := v.Name + " " + s.id; now != was { // เพิ่งเปลี่ยน ไม่ต้องรอรอบ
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
				fail("ปิด Funnel ไม่สำเร็จ: " + cutRunes(err.Error(), 200))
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
		if srv == nil { // เปิดประตูก่อนให้ใครเดินมา
			l, err := net.Listen("tcp4", gateAddr)
			if err != nil {
				fail("พอร์ตภายใน " + gateAddr + " มีโปรแกรมอื่นใช้อยู่")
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
				fail("ตั้งค่า Funnel ไม่สำเร็จ: " + cutRunes(err.Error(), 200))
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
			if misses++; s.name != v.Name || misses >= 3 { // พลาดครั้งเดียวอาจแค่เน็ตสะดุด
				s.err = cutRunes(err.Error(), 200)
			}
		})
	}
}

// dropPublic ถอนชื่อออกจาก Tailscale ของเครื่องก่อนโปรแกรมนี้หยุด ไม่ให้เหลือพอร์ตที่ไม่มีคนรับ
func (a *App) dropPublic() {
	if usesHostVPN() && a.vpn.status().State == "on" {
		if _, err := a.applyFunnel(false, ""); err != nil {
			logf("public site: %v", err)
		}
	}
}

// planFunnel แก้เฉพาะพอร์ตของเรา ค่าอื่นเป็นของเจ้าของเครื่อง คืนพอร์ตที่ใช้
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
		for _, p := range funnelPorts { // ลิงก์ที่แจกไปแล้วต้องไม่เปลี่ยน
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
			return 0, errors.New("พอร์ต 8443 และ 10000 ถูกใช้อยู่แล้วทั้งคู่")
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
		return 0, errors.New("กำลังปิด")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	load := func() (now, edit map[string]any, err error) { // สองชุดที่ไม่ใช้หน่วยความจำร่วมกัน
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
			for _, k := range []string{"TCP", "AllowFunnel"} { // ส่วนที่ว่างกับไม่มีคือเรื่องเดียวกัน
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
	if now, undo, err := load(); err != nil {
		return port, err
	} else if !reflect.DeepEqual(now["TCP"], conf["TCP"]) { // รุ่นเก่าไม่รู้จัก ProxyProtocol และทิ้งไปเงียบ ๆ
		planFunnel(undo, false, "", nil)
		tsCall(ctx, "POST", "serve-config", undo, nil)
		return 0, errors.New("Tailscale ของเครื่องนี้เก่าเกินไป อัปเดต Tailscale ก่อน")
	}
	return port, nil
}

// portBusy: พอร์ตที่ NAS หรือปลั๊กอินใช้อยู่ tailscaled จะแย่งรับแทนเมื่อเข้าผ่าน VPN
func (a *App) portBusy(port uint16) bool {
	pl := &a.plugins
	pl.mu.Lock()
	defer pl.mu.Unlock()
	is := func(p fwPort) bool { return p.Proto == 6 && p.Port == port }
	return int(port) == httpPort() || int(port) == httpsPort() || slices.ContainsFunc(pl.declared, is) ||
		slices.ContainsFunc(pl.opened.Plugins, is) || slices.ContainsFunc(pl.opened.Containers, is)
}

// funnelLink ขอลิงก์เปิด Funnel ของบัญชีนี้จาก Tailscale ไม่ได้ก็คืนค่าว่าง หน้าเว็บจะบอกวิธีเปิดเอง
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

// publicAddr หาที่อยู่ที่คนข้างนอกเห็น DNS ของบ้านหรือของ Tailscale อาจตอบที่อยู่ภายใน จึงถาม DNS สาธารณะต่อ
func publicAddr(ctx context.Context, name string) (netip.Addr, error) {
	via := func(server string) *net.Resolver {
		return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, server)
		}}
	}
	for _, r := range []*net.Resolver{net.DefaultResolver, via("1.1.1.1:53"), via("8.8.8.8:53")} {
		one, cancel := context.WithTimeout(ctx, 6*time.Second) // เซิร์ฟเวอร์แรกที่ค้างต้องไม่กินเวลาของตัวถัดไป
		ips, _ := r.LookupNetIP(one, "ip4", name+".")
		cancel()
		for _, ip := range ips {
			if ip = ip.Unmap(); ip.IsGlobalUnicast() && !ip.IsPrivate() && !tailnetNets[0].Contains(ip) {
				return ip, nil
			}
		}
	}
	return netip.Addr{}, errors.New("ชื่อนี้ยังไม่ขึ้นใน DNS ปกติใช้เวลาไม่เกิน 10 นาที")
}

// reachable ต่อจากอินเทอร์เน็ตแบบเดียวกับคนข้างนอก และดูว่าปลายทางถือใบรับรองใบเดียวกับเรา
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
	c, err := (&tls.Dialer{Config: &tls.Config{ServerName: name, InsecureSkipVerify: true, // เทียบกับใบของเราเองทั้งใบ เข้มกว่าการตรวจชื่อ
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || !bytes.Equal(s.PeerCertificates[0].Raw, mine.Certificate[0]) {
				return errors.New("ปลายทางไม่ใช่ NAS เครื่องนี้")
			}
			return nil
		}}}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return fmt.Errorf("เข้าจากอินเทอร์เน็ตไม่ได้: %w", err)
	}
	return c.Close()
}

// canFunnel ตรวจสิทธิ์ที่ Tailscale ให้เครื่องนี้: ต้องมี HTTPS, Funnel และพอร์ตที่เราใช้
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
