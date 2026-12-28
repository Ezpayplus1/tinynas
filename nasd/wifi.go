package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Wi-Fi for the USB version: remembers one network. wpa_supplicant handles the connection, and the IP uses the same code as the LAN cable (net.go).
// On an existing Linux, Wi-Fi belongs to that machine

type WifiConfig struct {
	SSID string `json:"ssid,omitempty"`
	Pass string `json:"pass,omitempty"` // empty = open network
}

const (
	wifiDir  = "/run/wifi"
	wifiBin  = "/bin/wpa_supplicant"
	wifiConf = wifiDir + "/wpa.conf"
)

func (c WifiConfig) check() error {
	if c.SSID == "" || len(c.SSID) > 32 || strings.ContainsRune(c.SSID, 0) {
		return errors.New("Invalid Wi-Fi name")
	}
	if n := len(c.Pass); n > 0 && (n < 8 || n > 63) || strings.ContainsFunc(c.Pass, func(r rune) bool { return r < 32 || r > 126 }) {
		return errors.New("The Wi-Fi password must be 8-63 characters: English letters, numbers or symbols")
	}
	return nil
}

// wpa writes the wpa_supplicant config. The network name is in hex, and a password is read up to the last quote on the line, so no new line can be slipped in
func (c WifiConfig) wpa() string {
	s := "ctrl_interface=" + wifiDir + "\nap_scan=1\nsae_pwe=2\n"
	if c.SSID == "" {
		return s
	}
	s += "network={\n ssid=" + hex.EncodeToString([]byte(c.SSID)) + "\n scan_ssid=1\n"
	if c.Pass == "" {
		return s + " key_mgmt=NONE\n}\n"
	}
	return s + " key_mgmt=WPA-PSK WPA-PSK-SHA256 SAE\n ieee80211w=1\n psk=\"" + c.Pass + "\"\n}\n"
}

func isWifi(name string) bool {
	_, err := os.Stat("/sys/class/net/" + name + "/phy80211")
	return err == nil
}

// ownPort: a port TinyNAS manages, not a virtual one or part of a bridge
func ownPort(name string) bool {
	dir := "/sys/class/net/" + name
	if _, err := os.Stat(dir + "/device"); err != nil {
		return false
	}
	_, err := os.Stat(dir + "/master")
	return err != nil
}

type wifiStatus struct {
	Port   string `json:"port"`
	SSID   string `json:"ssid"`  // the chosen one
	State  string `json:"state"` // off, starting, joining, on, error
	Detail string `json:"detail,omitempty"`
	Signal int    `json:"signal,omitempty"` // dBm
}

type wifiNet struct {
	SSID   string `json:"ssid"`
	Signal int    `json:"signal"`
	Open   bool   `json:"open"`
	Usable bool   `json:"usable"` // enterprise networks and WEP don't work
	bss    string
}

type Wifi struct {
	extras *Extras
	op     sync.Mutex // one network change at a time
	mu     sync.Mutex
	cfg    WifiConfig
	port   string
	fail   string // the last reason it couldn't connect
	broken string // wpa_supplicant can't start
}

func (w *Wifi) current() (cfg WifiConfig, port string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfg, w.port
}

func (w *Wifi) setFail(s string) {
	w.mu.Lock()
	w.fail = s
	w.mu.Unlock()
}

func findWifi() string {
	ents, _ := os.ReadDir("/sys/class/net")
	for _, e := range ents {
		if isWifi(e.Name()) && ownPort(e.Name()) {
			return e.Name()
		}
	}
	return ""
}

// run starts wpa_supplicant when there is a Wi-Fi card. The program itself also stays on the USB drive until needed
func (w *Wifi) run(ctx context.Context) {
	for wait := time.Second; ctx.Err() == nil; sleepCtx(ctx, wait) {
		port := findWifi()
		w.mu.Lock()
		w.port = port
		w.mu.Unlock()
		if wait = 3 * time.Second; port == "" {
			continue
		}
		err := w.supplicant(ctx, port)
		if ctx.Err() != nil || findWifi() != port { // the card was removed
			continue
		}
		logf("wifi: %v", err)
		w.mu.Lock()
		w.broken = err.Error()
		w.mu.Unlock()
		wait = 15 * time.Second
	}
}

func (w *Wifi) supplicant(ctx context.Context, port string) error {
	if _, err := os.Stat(wifiBin); err != nil {
		w.extras.mu.Lock()
		left, err := w.extras.extract([]string{"bin/wpa_supplicant"}, func(_ string, r io.Reader) error { return writeProgram(wifiBin, r) })
		w.extras.mu.Unlock()
		if err != nil {
			return err
		}
		if len(left) > 0 {
			return errors.New("wpa_supplicant is missing on the USB drive")
		}
	}
	if err := os.MkdirAll(wifiDir, 0700); err != nil {
		return err
	}
	cfg, _ := w.current()
	if err := os.WriteFile(wifiConf, []byte(cfg.wpa()), 0600); err != nil {
		return err
	}
	os.Remove(filepath.Join(wifiDir, port)) // a socket left from last time keeps it from starting
	log := tailBuffer{max: 4 << 10}
	cmd := exec.CommandContext(ctx, wifiBin, "-i", port, "-D", "nl80211", "-c", wifiConf)
	cmd.Stdout, cmd.Stderr = &log, &log
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go w.events(port, done)
	err := cmd.Wait()
	close(done)
	if l := log.lastLine(); l != "" {
		return errors.New(l)
	}
	return fmt.Errorf("wpa_supplicant: %w", err)
}

func writeProgram(dst string, r io.Reader) error {
	f, err := os.OpenFile(dst+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst + ".tmp")
		return err
	}
	return os.Rename(dst+".tmp", dst)
}

// ---- talking to wpa_supplicant ----

var wifiSeq struct {
	sync.Mutex
	n int
}

// wpaDial connects to the control socket. Our side needs its own name so it can be answered
func wpaDial(port string) (*net.UnixConn, error) {
	wifiSeq.Lock()
	wifiSeq.n++
	me := fmt.Sprintf("%s/nasd-%d", wifiDir, wifiSeq.n)
	wifiSeq.Unlock()
	c, err := net.DialUnix("unixgram", &net.UnixAddr{Name: me, Net: "unixgram"}, &net.UnixAddr{Name: filepath.Join(wifiDir, port), Net: "unixgram"})
	if err != nil {
		os.Remove(me)
	}
	return c, err
}

func wpaClose(c *net.UnixConn) {
	me := c.LocalAddr().String()
	c.Close()
	os.Remove(me)
}

func wpaAsk(port, cmd string) (string, error) {
	c, err := wpaDial(port)
	if err != nil {
		return "", errors.New("Wi-Fi isn't ready yet")
	}
	defer wpaClose(c)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(cmd)); err != nil {
		return "", err
	}
	b := make([]byte, 64<<10)
	n, err := c.Read(b)
	if err != nil {
		return "", err
	}
	s := string(b[:n])
	if strings.HasPrefix(s, "FAIL") {
		return s, errors.New("Wi-Fi rejected the command " + cmd)
	}
	return s, nil
}

func wpaFields(s string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(s, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			m[k] = v
		}
	}
	return m
}

// wifiFailure turns a wpa_supplicant event into a reason the user can fix. ok = this event changes the state
func wifiFailure(ev string) (why string, ok bool) {
	switch {
	case strings.Contains(ev, "CTRL-EVENT-CONNECTED"):
		return "", true
	case strings.Contains(ev, "reason=WRONG_KEY"):
		return "Wrong Wi-Fi password", true
	case strings.Contains(ev, "CTRL-EVENT-SSID-TEMP-DISABLED"), strings.Contains(ev, "CTRL-EVENT-ASSOC-REJECT"):
		return "The router refused the connection. Check the Wi-Fi password", true
	case strings.Contains(ev, "CTRL-EVENT-NETWORK-NOT-FOUND"):
		return "This network can't be found nearby", true
	}
	return "", false
}

func (w *Wifi) events(port string, done chan struct{}) {
	var c *net.UnixConn
	for i := 0; c == nil && i < 50; i++ {
		c, _ = wpaDial(port)
		select {
		case <-done:
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	if c == nil {
		return
	}
	w.mu.Lock()
	w.broken = ""
	w.mu.Unlock()
	go func() { <-done; wpaClose(c) }()
	c.Write([]byte("ATTACH"))
	b := make([]byte, 4096)
	for {
		n, err := c.Read(b)
		if err != nil {
			return
		}
		if why, ok := wifiFailure(string(b[:n])); ok {
			w.mu.Lock()
			if why == "" || w.fail == "" || !strings.HasPrefix(why, "This network can't") { // not found after a wrong password: the password is the cause
				w.fail = why
			}
			w.mu.Unlock()
		}
	}
}

func (w *Wifi) status() *wifiStatus {
	w.mu.Lock()
	s := &wifiStatus{Port: w.port, SSID: w.cfg.SSID, State: "off", Detail: w.fail}
	broken := w.broken
	w.mu.Unlock()
	if s.Port == "" {
		return nil
	}
	if broken != "" {
		s.State, s.Detail = "error", broken
		return s
	}
	st, err := wpaAsk(s.Port, "STATUS")
	switch {
	case err != nil:
		s.State, s.Detail = "starting", ""
	case s.SSID == "":
		s.Detail = ""
	case wpaFields(st)["wpa_state"] == "COMPLETED":
		s.State, s.Detail = "on", ""
		if p, err := wpaAsk(s.Port, "SIGNAL_POLL"); err == nil {
			s.Signal, _ = strconv.Atoi(wpaFields(p)["RSSI"])
		}
	default:
		s.State = "joining"
	}
	return s
}

// unescapeSSID turns names printed by wpa_supplicant as \xNN back. Thai names come this way
func unescapeSSID(s string) string {
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			out = append(out, s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'e':
			out = append(out, 27)
		case 'x':
			if i+2 < len(s) {
				if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
					out = append(out, b...)
					i += 2
				}
			}
		default:
			out = append(out, s[i])
		}
	}
	return string(out)
}

// parseScan reads SCAN_RESULTS: bssid, frequency, signal, flags, name. Of networks with the same name the strongest stays
func parseScan(s string) []wifiNet {
	best := map[string]wifiNet{}
	for _, l := range strings.Split(s, "\n") {
		f := strings.SplitN(l, "\t", 5)
		if len(f) != 5 {
			continue
		}
		sig, err := strconv.Atoi(f[2])
		name := unescapeSSID(f[4])
		if err != nil || strings.Trim(name, "\x00") == "" || !utf8.ValidString(name) {
			continue
		}
		psk := strings.Contains(f[3], "-PSK") || strings.Contains(f[3], "SAE")
		open := !strings.Contains(f[3], "WPA") && !strings.Contains(f[3], "RSN") && !strings.Contains(f[3], "WEP") && !strings.Contains(f[3], "OWE")
		n := wifiNet{SSID: name, Signal: sig, Open: open, Usable: psk || open, bss: f[0]}
		if old, ok := best[name]; !ok || n.Usable && !old.Usable || n.Usable == old.Usable && n.Signal > old.Signal {
			best[name] = n
		}
	}
	out := []wifiNet{}
	for _, n := range best {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b wifiNet) int {
		if a.Signal != b.Signal {
			return b.Signal - a.Signal
		}
		return strings.Compare(a.SSID, b.SSID)
	})
	return out
}

func (w *Wifi) scan() ([]wifiNet, error) {
	_, port := w.current()
	if port == "" {
		return nil, errors.New("No Wi-Fi card found")
	}
	c, err := wpaDial(port)
	if err != nil {
		return nil, errors.New("Wi-Fi isn't ready yet. Wait a moment")
	}
	defer wpaClose(c)
	c.SetDeadline(time.Now().Add(12 * time.Second))
	c.Write([]byte("ATTACH"))
	c.Write([]byte("SCAN")) // if a scan is already running it answers FAIL-BUSY, and the results of that one are just as good
	for b := make([]byte, 4096); ; {
		n, err := c.Read(b)
		if err != nil || strings.Contains(string(b[:n]), "CTRL-EVENT-SCAN-RESULTS") || strings.Contains(string(b[:n]), "CTRL-EVENT-SCAN-FAILED") {
			break
		}
	}
	s, err := wpaAsk(port, "SCAN_RESULTS")
	if err != nil {
		return nil, err
	}
	return parseScan(s), nil
}

// use changes the network of the running one
func (w *Wifi) use(c WifiConfig) error {
	w.mu.Lock()
	w.cfg, w.fail = c, ""
	port := w.port
	w.mu.Unlock()
	if port == "" {
		return nil
	}
	if err := os.WriteFile(wifiConf, []byte(c.wpa()), 0600); err != nil {
		return err
	}
	_, err := wpaAsk(port, "RECONFIGURE")
	return err
}

// join tries a new network until it really connects, and only then it may be saved. Otherwise the old one comes back
func (w *Wifi) join(c WifiConfig, limit time.Duration) error {
	if err := c.check(); err != nil {
		return err
	}
	w.op.Lock()
	defer w.op.Unlock()
	old, port := w.current()
	if port == "" {
		return errors.New("No Wi-Fi card found")
	}
	if err := w.use(c); err != nil {
		w.use(old)
		return err
	}
	why := "Couldn't connect to Wi-Fi in time. Try moving the NAS closer to the router"
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		s := w.status()
		if s == nil {
			why = "The Wi-Fi card was removed"
			break
		}
		if s.State == "on" {
			return nil
		}
		if s.Detail != "" {
			if why = s.Detail; strings.HasPrefix(why, "Wrong Wi-Fi") {
				break
			}
		}
	}
	w.use(old)
	return errors.New(why)
}

// parseWifiFile reads wifi.txt: first line the name, second line the password
func parseWifiFile(b []byte) (c WifiConfig, err error) {
	s := strings.TrimPrefix(string(b), "\ufeff")
	var l []string
	for _, x := range strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n") {
		if x != "" {
			l = append(l, x)
		}
	}
	if len(l) > 0 {
		c.SSID = l[0]
	}
	if len(l) > 1 {
		c.Pass = l[1]
	}
	return c, c.check()
}

// wifiFromUSB sets up Wi-Fi on a machine without any LAN cable: put wifi.txt on the USB drive and boot.
// The file is deleted after reading, and the password moves to the settings file
func wifiFromUSB(c *Config) {
	files, _ := filepath.Glob(bootDir + "/[wW][iI][fF][iI].[tT][xX][tT]*")
	if len(files) == 0 {
		return
	}
	b, err := os.ReadFile(files[0])
	var w WifiConfig
	if err == nil {
		w, err = parseWifiFile(b)
	}
	if err != nil {
		logf("wifi.txt: %v", err)
		return
	}
	n := *c
	n.Wifi = w
	if err := saveToBoot(n); err != nil {
		logf("wifi.txt: %v", err)
	} else {
		withBootWritable(func() error {
			for _, f := range files {
				os.Remove(f)
			}
			return nil
		})
	}
	*c = n
	logf("wifi network was set from wifi.txt")
}

func (a *App) wifiRoutes(m *http.ServeMux, body func(http.ResponseWriter, *http.Request) (req, bool)) {
	m.HandleFunc("POST /api/wifi/scan", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := body(w, r); !ok {
			return
		}
		nets, err := a.wifi.scan()
		reply(w, map[string]any{"nets": nets}, err)
	})
	m.HandleFunc("POST /api/wifi", func(w http.ResponseWriter, r *http.Request) {
		q, ok := body(w, r)
		if !ok {
			return
		}
		c := WifiConfig{SSID: q.Name, Pass: q.Password}
		reply(w, map[string]any{}, a.setWifi(c))
	})
}

// setWifi: empty name = stop using it. a.op isn't held while connecting, because that can take half a minute
func (a *App) setWifi(c WifiConfig) error {
	old, _ := a.wifi.current()
	if c.SSID != "" {
		if err := a.wifi.join(c, 30*time.Second); err != nil {
			return err
		}
	}
	a.op.Lock()
	defer a.op.Unlock()
	if err := a.update(false, func(x *Config) error { x.Wifi = c; return nil }); err != nil {
		if c.SSID != "" {
			a.wifi.use(old)
		}
		return err
	}
	if c.SSID == "" { // let the answer go out first, the user may have the page open over this Wi-Fi
		time.AfterFunc(time.Second, func() { a.wifi.use(c) })
	}
	return nil
}
