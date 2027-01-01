package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"rsc.io/qr"
)

// tailscaledSHA is set at build time (hash of the unpacked file)
var tailscaledSHA string

const (
	vpnIface    = "tailscale0"
	vpnBin      = "/bin/tailscaled"
	vpnDir      = "/run/tailscale"
	vpnState    = vpnDir + "/tailscaled.state"
	vpnOwnSock  = vpnDir + "/tailscaled.sock"
	vpnSaved    = "tailscale.state" // on the USB drive
	defaultCtrl = "https://controlplane.tailscale.com"
)

// VPN runs tailscaled, which is only in memory while turned on
type VPN struct {
	op     sync.Mutex // one start or stop at a time
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	st     VPNStatus
	save   func(name string, b []byte) error
	// each version's tailscaled is in that version's slot
	archive string
}

type VPNStatus struct {
	State   string     `json:"state"` // off, starting, login, approval, on, error
	Detail  string     `json:"detail,omitempty"`
	URL     string     `json:"url,omitempty"`
	QR      string     `json:"qr,omitempty"`
	IP      string     `json:"ip,omitempty"`
	Name    string     `json:"name,omitempty"`
	Expires *time.Time `json:"expires,omitempty"`
	Host    bool       `json:"host,omitempty"` // uses the Tailscale of the Linux we live in
	certs   bool       // HTTPS Certificates is on in the account
	funnel  bool       // the account allows Funnel on this machine
}

func (v *VPN) status() VPNStatus {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.st.State == "" {
		return VPNStatus{State: "off"}
	}
	return v.st
}

func (v *VPN) setStatus(s VPNStatus) {
	v.mu.Lock()
	v.st = s
	v.mu.Unlock()
}

// checkServer accepts nothing (Tailscale) or a Headscale address
func checkServer(s string) error {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(s) > 200 {
		return errors.New("The server address must start with https://")
	}
	return nil
}

// unpack unpacks from the USB drive into memory, and refuses it if the hash is wrong
func unpack(archive, dst, wantSHA string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	z.Multistream(false) // extras follow it (extras.go)
	out, err := os.OpenFile(dst+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	defer os.Remove(dst + ".tmp")
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), io.LimitReader(z, 100<<20))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != wantSHA {
		return errors.New("The VPN file on the system drive is damaged or from another version. Install TinyNAS on it again")
	}
	return os.Rename(dst+".tmp", dst)
}

func (v *VPN) start(server string) error {
	v.op.Lock()
	defer v.op.Unlock()
	if v.cancel != nil {
		return nil
	}
	if usesHostVPN() {
		v.setStatus(VPNStatus{State: "starting", Host: true})
		ctx, cancel := context.WithCancel(context.Background())
		v.cancel, v.done = cancel, make(chan struct{})
		go v.watchHost(ctx, v.done)
		return nil
	}
	v.setStatus(VPNStatus{State: "starting"})
	fail := func(err error) error {
		v.setStatus(VPNStatus{State: "error", Detail: err.Error()})
		return err
	}
	if hosted == nil {
		if err := unpack(v.archive, vpnBin, tailscaledSHA); err != nil {
			return fail(err)
		}
	}
	if err := os.MkdirAll(vpnDir, 0700); err != nil {
		return fail(err)
	}
	saved, err := os.ReadFile(filepath.Join(bootDir, vpnSaved))
	if err == nil && json.Valid(saved) {
		if err := os.WriteFile(vpnState, saved, 0600); err != nil {
			return fail(err)
		}
	} else {
		saved = nil
	}
	restoreCerts(bootDir, vpnDir)
	ctx, cancel := context.WithCancel(context.Background())
	v.cancel, v.done = cancel, make(chan struct{})
	go v.supervise(ctx, v.done, server, saved)
	return nil
}

func (v *VPN) stop() {
	v.op.Lock()
	defer v.op.Unlock()
	if v.cancel == nil {
		v.setStatus(VPNStatus{})
		return
	}
	v.cancel()
	<-v.done
	v.cancel = nil
	os.RemoveAll(vpnDir)
	if hosted == nil {
		os.Remove(vpnBin) // give the memory back
	}
	v.setStatus(VPNStatus{})
}

func (v *VPN) supervise(ctx context.Context, done chan struct{}, server string, saved []byte) {
	defer close(done)
	for ctx.Err() == nil {
		cmd := exec.Command(vpnBin, "-no-logs-no-support", "-tun", vpnIface, "-state", vpnState, "-statedir", vpnDir, "-socket", vpnOwnSock, "-port", "41641")
		cmd.Env = []string{"PATH=/bin", "HOME=" + vpnDir, "GOMEMLIMIT=40MiB", "GOGC=50", "TS_NO_LOGS_NO_SUPPORT=true"}
		tail := &tailBuffer{}
		cmd.Stdout, cmd.Stderr = tail, tail
		if err := cmd.Start(); err != nil {
			v.setStatus(VPNStatus{State: "error", Detail: err.Error()})
			sleepCtx(ctx, 10*time.Second)
			continue
		}
		exited := make(chan struct{})
		go func() { cmd.Wait(); close(exited) }()
		saved = v.follow(ctx, exited, server, saved)
		select {
		case <-exited:
			logf("tailscaled exited: %s", tail.String())
			v.setStatus(VPNStatus{State: "error", Detail: "VPN stopped and is starting again: " + tail.lastLine()})
			sleepCtx(ctx, 5*time.Second)
		default: // told to stop
			cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				cmd.Process.Kill()
				<-exited
			}
			v.keepState(saved)
		}
	}
	exec.Command(vpnBin, "-cleanup", "-tun", vpnIface).Run()
}

// follow watches the state until told to stop or the process dies
func (v *VPN) follow(ctx context.Context, exited chan struct{}, server string, saved []byte) []byte {
	configured, lastLogin := false, time.Time{}
	for {
		if !configured {
			configured = v.configure(ctx, server) == nil
		} else if st, err := tsStatus(ctx); err == nil {
			s, needLogin := st.view()
			if needLogin && s.URL == "" && time.Since(lastLogin) > 20*time.Second {
				lastLogin = time.Now()
				if err := tsCall(ctx, "POST", "login-interactive", nil, nil); err != nil {
					s.Detail = err.Error()
				}
			}
			v.setStatus(s)
		}
		saved = v.keepState(saved)
		select {
		case <-ctx.Done():
			return saved
		case <-exited:
			return saved
		case <-time.After(2 * time.Second):
		}
	}
}

// keepState copies the machine's key to the USB drive when it changes, so nobody has to sign in again after a reboot
func (v *VPN) keepState(saved []byte) []byte {
	b, err := os.ReadFile(vpnState)
	if err != nil || !json.Valid(b) || bytes.Equal(b, saved) {
		return saved
	}
	if err := v.save(vpnSaved, b); err != nil {
		logf("saving VPN key: %v", err)
		return saved
	}
	return b
}

func (v *VPN) configure(ctx context.Context, server string) error {
	if server == "" {
		server = defaultCtrl
	}
	return errors.Join(
		tsCall(ctx, "PATCH", "prefs", map[string]any{
			"ControlURL": server, "ControlURLSet": true,
			"WantRunning": true, "WantRunningSet": true,
			"Hostname": "tinynas", "HostnameSet": true,
			"NetfilterMode": 0, "NetfilterModeSet": true, // we have our own firewall
			"CorpDNS": false, "CorpDNSSet": true,
			"RouteAll": false, "RouteAllSet": true,
		}, nil),
		tsCall(ctx, "POST", "start", map[string]any{}, nil))
}

// vpnSock is the way to talk to the tailscaled in use
func vpnSock() string {
	if usesHostVPN() {
		return hostTSSock
	}
	return vpnOwnSock
}

// watchHost only reads the state of the machine's Tailscale and changes nothing
func (v *VPN) watchHost(ctx context.Context, done chan struct{}) {
	defer close(done)
	for ; ctx.Err() == nil; sleepCtx(ctx, 2*time.Second) {
		st, err := tsStatus(ctx)
		if err != nil {
			v.setStatus(VPNStatus{State: "error", Host: true, Detail: "Can't reach Tailscale on this Linux machine. Try sudo systemctl start tailscaled"})
			continue
		}
		s, needLogin := st.view()
		if s.Host = true; needLogin || st.BackendState == "Stopped" {
			s = VPNStatus{State: "error", Host: true, Detail: "Tailscale on this Linux machine isn't connected. Try sudo tailscale up"}
		}
		v.setStatus(s)
	}
}

// logout removes this machine from the account
func (v *VPN) logout() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return tsCall(ctx, "POST", "logout", nil, nil)
}

var tsHTTP = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
	DisableKeepAlives: true,
	DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", vpnSock())
	}}}

func tsCall(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://local-tailscaled.sock/localapi/v0/"+path, body)
	if err != nil {
		return err
	}
	resp, err := tsHTTP.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("tailscaled: %s", strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

type tsState struct {
	BackendState string
	AuthURL      string
	TailscaleIPs []string
	Health       []string
	CertDomains  []string
	Self         *struct {
		DNSName   string
		KeyExpiry *time.Time
		CapMap    map[string]json.RawMessage
	}
}

func tsStatus(ctx context.Context) (s tsState, err error) {
	return s, tsCall(ctx, "GET", "status?peers=false", nil, &s)
}

// view turns the state into what the page shows
func (t tsState) view() (s VPNStatus, needLogin bool) {
	switch t.BackendState {
	case "Running":
		s.State = "on"
		for _, ip := range t.TailscaleIPs {
			if p := net.ParseIP(ip); p != nil && p.To4() != nil {
				s.IP = ip
			}
		}
		if t.Self != nil {
			s.Name = strings.TrimSuffix(t.Self.DNSName, ".")
			s.certs = slices.Contains(t.CertDomains, s.Name)
			s.funnel = canFunnel(t.Self.CapMap)
			if e := t.Self.KeyExpiry; e != nil && !e.IsZero() {
				s.Expires = e
			}
		}
		s.Detail = strings.Join(t.Health, " · ")
	case "NeedsLogin":
		s.State = "login"
		// the link comes from an outside server, only http(s) is accepted
		if u, err := url.Parse(t.AuthURL); err == nil && (u.Scheme == "https" || u.Scheme == "http") {
			s.URL = t.AuthURL
			s.QR = qrPNG(s.URL)
		}
		return s, true
	case "NeedsMachineAuth":
		s.State = "approval"
	default:
		s.State = "starting"
	}
	return s, false
}

func qrPNG(text string) string {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	c.Scale = 5
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(c.PNG())
}

// tailBuffer keeps only the end of the text, so logs don't eat memory
type tailBuffer struct {
	mu  sync.Mutex
	b   []byte
	max int // 0 = 4096
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if limit := max(t.max, 4096); len(t.b) > limit {
		t.b = append([]byte(nil), t.b[len(t.b)-limit/2:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

func (t *tailBuffer) lastLine() string {
	lines := strings.Split(strings.TrimSpace(t.String()), "\n")
	return strings.ToValidUTF8(lines[len(lines)-1], "")
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
