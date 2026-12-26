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

// Wi-Fi ของแบบ USB: จำเครือข่ายเดียว wpa_supplicant ดูแลการเชื่อมต่อ ส่วน IP ใช้โค้ดเดียวกับสายแลน (net.go)
// บน Linux ที่มีอยู่แล้ว Wi-Fi เป็นเรื่องของเครื่องนั้น

type WifiConfig struct {
	SSID string `json:"ssid,omitempty"`
	Pass string `json:"pass,omitempty"` // ว่าง = เครือข่ายเปิด
}

const (
	wifiDir  = "/run/wifi"
	wifiBin  = "/bin/wpa_supplicant"
	wifiConf = wifiDir + "/wpa.conf"
)

func (c WifiConfig) check() error {
	if c.SSID == "" || len(c.SSID) > 32 || strings.ContainsRune(c.SSID, 0) {
		return errors.New("ชื่อ Wi-Fi ไม่ถูกต้อง")
	}
	if n := len(c.Pass); n > 0 && (n < 8 || n > 63) || strings.ContainsFunc(c.Pass, func(r rune) bool { return r < 32 || r > 126 }) {
		return errors.New("รหัส Wi-Fi ต้องยาว 8-63 ตัว และเป็นตัวอักษรอังกฤษ ตัวเลข หรือเครื่องหมาย")
	}
	return nil
}

// wpa เขียนค่าของ wpa_supplicant ชื่อเครือข่ายเป็นเลขฐานสิบหก ส่วนรหัสอ่านถึงเครื่องหมายคำพูดตัวสุดท้ายของบรรทัด จึงแทรกบรรทัดใหม่ไม่ได้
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

// ownPort บอกว่าเป็นพอร์ตที่ TinyNAS ดูแลเอง ไม่ใช่ของเสมือนหรือที่ถูกรวมเข้าบริดจ์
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
	SSID   string `json:"ssid"`  // ที่ตั้งไว้
	State  string `json:"state"` // off, starting, joining, on, error
	Detail string `json:"detail,omitempty"`
	Signal int    `json:"signal,omitempty"` // dBm
}

type wifiNet struct {
	SSID   string `json:"ssid"`
	Signal int    `json:"signal"`
	Open   bool   `json:"open"`
	Usable bool   `json:"usable"` // แบบองค์กรและ WEP ใช้ไม่ได้
	bss    string
}

type Wifi struct {
	extras *Extras
	op     sync.Mutex // เปลี่ยนเครือข่ายทีละครั้ง
	mu     sync.Mutex
	cfg    WifiConfig
	port   string
	fail   string // เหตุผลล่าสุดที่ต่อไม่ได้
	broken string // เปิด wpa_supplicant ไม่ได้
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

// run เปิด wpa_supplicant เมื่อมีการ์ด Wi-Fi โปรแกรมเองก็อยู่บน USB จนกว่าจะต้องใช้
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
		if ctx.Err() != nil || findWifi() != port { // ถอดการ์ดออก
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
			return errors.New("ไม่มี wpa_supplicant บน USB")
		}
	}
	if err := os.MkdirAll(wifiDir, 0700); err != nil {
		return err
	}
	cfg, _ := w.current()
	if err := os.WriteFile(wifiConf, []byte(cfg.wpa()), 0600); err != nil {
		return err
	}
	os.Remove(filepath.Join(wifiDir, port)) // socket ที่ค้างจากครั้งก่อนทำให้เปิดไม่ขึ้น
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

// ---- คุยกับ wpa_supplicant ----

var wifiSeq struct {
	sync.Mutex
	n int
}

// wpaDial ต่อ socket ควบคุม ฝั่งเราต้องมีชื่อของตัวเองเพื่อให้ตอบกลับได้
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
		return "", errors.New("Wi-Fi ยังไม่พร้อม")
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
		return s, errors.New("Wi-Fi ไม่รับคำสั่ง " + cmd)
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

// wifiFailure แปลเหตุการณ์ของ wpa_supplicant เป็นเหตุผลที่ผู้ใช้แก้ได้ ok = เหตุการณ์นี้เปลี่ยนสถานะ
func wifiFailure(ev string) (why string, ok bool) {
	switch {
	case strings.Contains(ev, "CTRL-EVENT-CONNECTED"):
		return "", true
	case strings.Contains(ev, "reason=WRONG_KEY"):
		return "รหัส Wi-Fi ไม่ถูกต้อง", true
	case strings.Contains(ev, "CTRL-EVENT-SSID-TEMP-DISABLED"), strings.Contains(ev, "CTRL-EVENT-ASSOC-REJECT"):
		return "เราเตอร์ไม่รับการเชื่อมต่อ ตรวจรหัส Wi-Fi", true
	case strings.Contains(ev, "CTRL-EVENT-NETWORK-NOT-FOUND"):
		return "ไม่พบเครือข่ายชื่อนี้ในระยะ", true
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
			if why == "" || w.fail == "" || !strings.HasPrefix(why, "ไม่พบ") { // หาไม่เจอหลังรหัสผิด: รหัสผิดคือสาเหตุ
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

// unescapeSSID แปลงชื่อที่ wpa_supplicant พิมพ์แบบ \xNN กลับ ชื่อภาษาไทยมาแบบนี้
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

// parseScan อ่าน SCAN_RESULTS: bssid, ความถี่, สัญญาณ, flags, ชื่อ เครือข่ายชื่อเดียวกันเหลือตัวที่แรงที่สุด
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
		return nil, errors.New("ไม่พบการ์ด Wi-Fi")
	}
	c, err := wpaDial(port)
	if err != nil {
		return nil, errors.New("Wi-Fi ยังไม่พร้อม รอสักครู่")
	}
	defer wpaClose(c)
	c.SetDeadline(time.Now().Add(12 * time.Second))
	c.Write([]byte("ATTACH"))
	c.Write([]byte("SCAN")) // ถ้ากำลังสแกนอยู่แล้วจะตอบ FAIL-BUSY ผลของรอบนั้นใช้ได้เหมือนกัน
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

// use เปลี่ยนเครือข่ายของตัวที่รันอยู่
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

// join ลองเครือข่ายใหม่จนต่อได้จริงก่อนให้บันทึก ถ้าไม่ได้จะกลับไปใช้ของเดิม
func (w *Wifi) join(c WifiConfig, limit time.Duration) error {
	if err := c.check(); err != nil {
		return err
	}
	w.op.Lock()
	defer w.op.Unlock()
	old, port := w.current()
	if port == "" {
		return errors.New("ไม่พบการ์ด Wi-Fi")
	}
	if err := w.use(c); err != nil {
		w.use(old)
		return err
	}
	why := "ต่อ Wi-Fi ไม่ได้ภายในเวลา ลองย้ายเครื่องเข้าใกล้เราเตอร์"
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		s := w.status()
		if s == nil {
			why = "การ์ด Wi-Fi หายไป"
			break
		}
		if s.State == "on" {
			return nil
		}
		if s.Detail != "" {
			if why = s.Detail; strings.HasPrefix(why, "รหัส") {
				break
			}
		}
	}
	w.use(old)
	return errors.New(why)
}

// parseWifiFile อ่าน wifi.txt: บรรทัดแรกชื่อ บรรทัดสองรหัส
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

// wifiFromUSB คือทางตั้ง Wi-Fi ให้เครื่องที่ไม่มีสายแลนเลย: วาง wifi.txt บน USB แล้วบูต
// ไฟล์ถูกลบหลังอ่าน รหัสไปอยู่ในไฟล์ตั้งค่าแทน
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

// setWifi ชื่อว่าง = เลิกใช้ ไม่ถือ a.op ระหว่างรอต่อ เพราะอาจนานครึ่งนาที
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
	if c.SSID == "" { // ให้คำตอบออกไปก่อน ผู้ใช้อาจเปิดหน้าเว็บผ่าน Wi-Fi นี้
		time.AfterFunc(time.Second, func() { a.wifi.use(c) })
	}
	return nil
}
