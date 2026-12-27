package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

const bootDir = "/boot"

type App struct {
	op        sync.Mutex // งานที่เปลี่ยนค่าทำทีละงาน
	mu        sync.RWMutex
	cfg       Config
	bootDisk  string
	fatal     string // ไม่ว่าง = ยังใช้งานไม่ได้ และห้ามเปิดโหมดตั้งค่า
	blocked   bool
	pool      Pool
	vpn       VPN
	snaps     Snapshots
	smart     Smart
	scrub     Scrub
	notifier  Notifier
	updater   Updater
	net       Network
	closing   atomic.Bool
	smb       smbServer
	save      func(Config) error
	login     sync.Mutex // ตรวจรหัสทีละครั้ง จำกัดความเร็วการเดา
	sessions  map[string]time.Time
	app       WebApp
	https     HTTPS
	funnel    Funnel
	transfers transfers
	files     sync.RWMutex // ถือแบบเขียน = ห้ามใครแตะไฟล์ผ่านหน้าเว็บ
	quota     Quota
	links     Links
	release   Release
	ups       UPS
	thumbs    Thumbs
	heartbeat Heartbeat
	totp      totpState
	plugins   Plugins
	logins    goodLogins
	terminal  Terminal
	extras    Extras
	wifi      Wifi
}

func newApp() *App {
	a := &App{fatal: "กำลังเริ่มระบบ…", sessions: map[string]time.Time{}, save: saveToBoot}
	a.pool.state = "none"
	a.vpn.save = saveBootFile
	a.app.save = func(b []byte) error { return saveBootFile(webAppSaved, b) }
	a.pool.event = a.notifier.event
	a.wifi.extras = &a.extras
	a.heartbeat.wake = make(chan struct{}, 1)
	return a
}

func (a *App) config() Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg.clone()
}

func (a *App) setFatal(s string) {
	a.mu.Lock()
	a.fatal = s
	a.mu.Unlock()
	if s != "" {
		logf("system is not ready, open the web page for details")
	}
}

const bootFlags = syscall.MS_NOATIME | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_SYNCHRONOUS

var bootMu sync.Mutex

func saveToBoot(c Config) error {
	if sealed.Load() {
		return errors.New("กำลังเริ่มใหม่")
	}
	return withBootWritable(func() error { return saveConfig(bootDir, c) })
}

func saveBootFile(name string, b []byte) error {
	if sealed.Load() {
		return nil
	}
	return withBootWritable(func() error {
		p := filepath.Join(bootDir, name)
		if err := writeSync(p+".new", b); err != nil {
			return err
		}
		return os.Rename(p+".new", p)
	})
}

// withBootWritable เปิดเขียน USB เฉพาะช่วงสั้น ๆ ที่บันทึก
func withBootWritable(write func() error) error {
	bootMu.Lock()
	defer bootMu.Unlock()
	if hosted != nil { // โฟลเดอร์ธรรมดาในเครื่อง
		if err := write(); err != nil {
			return fmt.Errorf("บันทึกลง %s ไม่ได้: %w", hostConfig, err)
		}
		if d, err := os.Open(bootDir); err == nil {
			d.Sync()
			d.Close()
		}
		return nil
	}
	if err := syscall.Mount("", bootDir, "", syscall.MS_REMOUNT|bootFlags, ""); err != nil {
		return fmt.Errorf("เขียน USB บูตไม่ได้: %w", err)
	}
	err := write()
	syscall.Sync()
	syscall.Mount("", bootDir, "", syscall.MS_REMOUNT|bootFlags|syscall.MS_RDONLY, "")
	if err != nil {
		return fmt.Errorf("บันทึกลง USB บูตไม่ได้: %w", err)
	}
	return nil
}

// mountBoot เปิด USB บูต คืนชื่อดิสก์ หรือว่างถ้าเปิดไม่ได้
func (a *App) mountBoot() string {
	var part, disk string
	for i := 0; ; i++ { // USB บางรุ่นใช้เวลาหลายวินาทีกว่าจะโผล่
		if part, disk = findBoot(); part != "" {
			break
		}
		if i == 30 {
			a.setFatal("ไม่พบ USB บูต (พาร์ทิชันชื่อ TINYNAS) เสียบกลับแล้วรอสักครู่")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if n, err := freeLostClusters("/dev/" + part); err != nil {
		logf("boot USB: %v", err)
	} else if n > 0 {
		logf("boot USB: freed %d KB left by an interrupted update", n>>10)
	}
	if err := syscall.Mount("/dev/"+part, bootDir, "vfat", bootFlags|syscall.MS_RDONLY, "umask=0077"); err != nil {
		a.setFatal("เปิด USB บูตไม่ได้: " + err.Error())
		return ""
	}
	a.vpn.archive = filepath.Join(bootDir, a.updater.slot, "tailscaled.gz")
	a.extras.archive = a.vpn.archive
	a.checkRollback()
	return disk
}

func (a *App) boot() {
	disk, where := "", hostConfig
	if hosted == nil {
		if disk = a.mountBoot(); disk == "" {
			return
		}
		where = "USB"
	} else {
		a.checkRollback()
	}
	c, err := loadConfig(bootDir)
	if err != nil {
		a.setFatal("ไฟล์ตั้งค่าใน " + where + " เสีย ลบ config.json* ออกจาก " + where + " แล้วเริ่มตั้งค่าใหม่ ข้อมูลในดิสก์ยังอยู่ (" + err.Error() + ")")
		return
	}
	a.resetTOTP(&c)
	if hosted == nil {
		resetNet(&c)
		wifiFromUSB(&c)
		a.wifi.cfg = c.Wifi
		go a.extras.watchDevices()
		go a.wifi.run(context.Background())
	}
	a.app.load(bootDir)
	a.net.set(c.Net)
	a.mu.Lock()
	a.cfg, a.bootDisk, a.fatal = c, disk, ""
	a.mu.Unlock()
	a.op.Lock()
	defer a.op.Unlock()
	if c.VPN.Enabled || usesHostVPN() {
		go a.vpn.start(c.VPN.Server) // รอดิสก์ไม่ได้: ต้องเข้าผ่าน VPN มาดูได้แม้ดิสก์มีปัญหา
	}
	if c.Pool == "" {
		return
	}
	if hosted != nil && c.File != "" {
		var err error
		for n := 0; n < 40; n++ { // ดิสก์ที่เก็บไฟล์อาจยังเปิดไม่เสร็จ
			if _, err = a.pool.attach(c.File); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			logf("pool file: %v", err)
			a.pool.set("missing", "เปิดไฟล์ "+c.File+" ไม่ได้: "+err.Error())
			return
		}
	}
	if err := a.pool.open(c.Pool, 40*time.Second); err != nil {
		logf("pool: %v", err)
		return
	}
	if err := a.applyShares(c, false); err != nil {
		logf("shares: %v", err)
	}
}

// applyShares เปิด SMB เฉพาะเมื่อพูลเปิดอยู่ ไม่เช่นนั้นไฟล์จะถูกเขียนลงแรมแล้วหาย
func (a *App) applyShares(c Config, drop bool) error {
	if hosted != nil { // ปิดทางเข้าก่อนลดสิทธิ์
		if err := hosted.setUsers(c); err != nil {
			return err
		}
	}
	if _, _, mounted := a.pool.get(); !mounted {
		return nil
	}
	err := a.makeShares(c) // พลาดก็ยังต้องเปิด SMB กับปลั๊กอินที่หยุดไปกลับมา
	if e := a.smb.apply(c, drop); err == nil {
		err = e
	}
	if e := a.applyLimits(c); err == nil {
		err = e
	}
	a.syncPlugins()
	a.tidyShares()
	return err
}

// update แก้ค่า บันทึกลง USB ให้สำเร็จก่อน แล้วจึงใช้จริง ผู้เรียกต้องถือ a.op
func (a *App) update(drop bool, edit func(*Config) error) error {
	c := a.config()
	if err := edit(&c); err != nil {
		return err
	}
	if err := a.save(c); err != nil {
		return err
	}
	a.mu.Lock()
	a.cfg = c
	a.mu.Unlock()
	return a.applyShares(c, drop)
}

// closePool ถอดพูลก่อนจบโปรแกรม ไม่คืนล็อก: รอบดูแลที่ยังวิ่งอยู่ต้องเขียนให้เสร็จก่อนถอด หรือไม่ได้เขียนเลย
// ไม่เช่นนั้นจะเขียนลงโฟลเดอร์เปล่าที่พูลเคยเปิดทับ ซึ่งในโหมด Linux คือดิสก์ของเครื่อง
func (a *App) closePool() {
	a.snaps.stop()
	a.quota.stop()
	a.release.stop()
	a.scrub.stop()
	a.snaps.mu.Lock()
	a.scrub.mu.Lock()
	a.pool.close()
}

func (a *App) shutdown(how int) {
	a.op.Lock() // ไม่ปลดล็อก: หลังจากนี้ห้ามเปลี่ยนอะไรอีก
	a.closing.Store(true)
	a.terminal.close(true)
	a.transfers.stop()
	logf("shutting down")
	a.plugins.stop()
	a.smb.stop()
	a.dropPublic()
	a.vpn.stop()
	a.closePool()
	bootMu.Lock()
	if hosted != nil {
		removeHostFirewall()
		if how == syscall.LINUX_REBOOT_CMD_RESTART {
			os.Exit(exitAgain)
		}
		os.Exit(0)
	}
	syscall.Unmount(bootDir, 0)
	syscall.Sync()
	if err := syscall.Reboot(how); err != nil {
		logf("reboot: %v", err)
	}
}

// ---- HTTP ----

type req struct {
	r        *http.Request
	Password string    `json:"password"`
	Old      string    `json:"old"`
	Name     string    `json:"name"`
	Users    []string  `json:"users"`
	Readers  []string  `json:"readers"`
	Disks    []Disk    `json:"disks"`
	Raid     string    `json:"raid"`
	Confirm  string    `json:"confirm"`
	UUID     string    `json:"uuid"`
	Action   string    `json:"action"`
	Enabled  bool      `json:"enabled"`
	Server   string    `json:"server"`
	Snap     string    `json:"snap"`
	Share    string    `json:"share"`
	Path     string    `json:"path"`
	Label    string    `json:"label"`
	Code     string    `json:"code"`  // รหัสชั้นที่สอง
	Limit    uint64    `json:"limit"` // ไบต์
	Size     uint64    `json:"size"`  // GB
	Percent  int       `json:"percent"`
	Minutes  int       `json:"minutes"`
	Net      NetConfig `json:"net"`

	VPN      bool              `json:"vpn"`
	Public   bool              `json:"public"`
	Shares   []string          `json:"shares"`
	Settings map[string]string `json:"settings"`
}

// hostOK กันเว็บอื่นใช้ DNS rebinding มาสั่งเครื่องนี้
func hostOK(h, vpnName string) bool {
	if n, _, err := net.SplitHostPort(h); err == nil {
		h = n
	}
	if net.ParseIP(strings.Trim(h, "[]")) != nil {
		return true
	}
	h = strings.ToLower(h)
	if short, _, _ := strings.Cut(vpnName, "."); vpnName != "" && (h == strings.ToLower(vpnName) || h == strings.ToLower(short)) {
		return true
	}
	name, suffix, _ := strings.Cut(h, ".")
	return (name == "tinynas" || hosted != nil && (name == hostname() || name == "localhost")) && slices.Contains([]string{"", "local", "lan", "home", "home.arpa", "localdomain", "internal"}, suffix)
}

func (a *App) handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		if !a.toHTTPS(w, r) {
			servePage(w, indexHTML, "; img-src data:")
		}
	})
	a.fileRoutes(m)
	a.webAppRoutes(m)
	m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		a.mu.RLock()
		fatal, setup, totp := a.fatal, a.cfg.AdminHash == nil, a.cfg.TOTP.on()
		a.mu.RUnlock()
		reply(w, map[string]any{"fatal": fatal, "setup": setup && fatal == "", "auth": a.authed(r), "totp": totp}, nil)
	})
	m.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			http.Error(w, `{"error":"กรุณาเข้าสู่ระบบ"}`, http.StatusUnauthorized)
			return
		}
		reply(w, a.status(), nil)
	})
	post := func(path string, public bool, h func(w http.ResponseWriter, q req) error) {
		m.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			if q, ok := a.readBody(w, r, public); ok {
				reply(w, map[string]bool{"ok": true}, h(w, q))
			}
		})
	}
	locked := func(h func(q req) error) func(http.ResponseWriter, req) error {
		return func(_ http.ResponseWriter, q req) error {
			for end := time.Now().Add(5 * time.Second); !a.op.TryLock(); time.Sleep(50 * time.Millisecond) { // รอบดูแลประจำนาทีถือไว้แค่ครู่เดียว
				if time.Now().After(end) {
					return errors.New("ระบบกำลังทำงานอื่นอยู่ ลองใหม่อีกครั้ง")
				}
			}
			defer a.op.Unlock()
			return h(q)
		}
	}

	a.careRoutes(m, post, locked)
	a.updateRoutes(m, post, locked)
	a.pluginRoutes(m, post, locked)
	a.terminalRoutes(m)
	a.backupRoutes(m)
	a.linkRoutes(m, post, locked)
	a.releaseRoutes(post, locked)
	a.upsRoutes(post, locked)
	a.heartbeatRoutes(post, locked)
	signedIn := func(w http.ResponseWriter, r *http.Request) (req, bool) { return a.readBody(w, r, false) }
	a.netRoutes(m, locked, signedIn)
	a.totpRoutes(m, signedIn, post)
	if hosted == nil {
		a.wifiRoutes(m, signedIn)
	}
	post("setup", true, func(w http.ResponseWriter, q req) error {
		a.op.Lock()
		defer a.op.Unlock()
		a.mu.RLock()
		ready := a.fatal == "" && a.cfg.AdminHash == nil
		a.mu.RUnlock()
		if !ready {
			return errors.New("ตั้งค่าไปแล้ว หรือระบบยังไม่พร้อม")
		}
		if err := a.update(false, func(c *Config) error { return c.setAdmin(q.Password) }); err != nil {
			return err
		}
		a.newSession(w, q.r)
		return nil
	})
	post("login", true, func(w http.ResponseWriter, q req) error {
		if err := a.signIn(q.Password, q.Code); err != nil {
			return err
		}
		go a.learnKey(q.Password)
		a.newSession(w, q.r)
		return nil
	})
	post("logout", false, func(w http.ResponseWriter, _ req) error {
		a.dropSessions()
		return nil
	})
	post("admin", false, func(w http.ResponseWriter, q req) error {
		if !a.checkAdmin(q.Old) {
			return errors.New("รหัสผ่านเดิมไม่ถูกต้อง")
		}
		err := locked(func(q req) error {
			return a.update(false, func(c *Config) error { return c.setAdmin(q.Password) })
		})(w, q)
		if err == nil {
			a.dropSessions()
			a.newSession(w, q.r)
		}
		return err
	})
	post("pool", false, locked(func(q req) error {
		if _, _, mounted := a.pool.get(); mounted {
			return errors.New("มีพูลใช้งานอยู่แล้ว")
		}
		names, err := checkTargets(a.disks(), q.Disks, q.Confirm)
		if err != nil {
			return err
		}
		uuid, err := format(names, q.Raid)
		if err != nil {
			return err
		}
		return a.usePool(uuid)
	}))
	post("pool/import", false, locked(func(q req) error {
		if _, _, mounted := a.pool.get(); mounted {
			return errors.New("มีพูลใช้งานอยู่แล้ว")
		}
		if m, _ := members(a.disks(), q.UUID); len(m) == 0 {
			return errors.New("ไม่พบพูลนี้")
		}
		return a.usePool(q.UUID)
	}))
	post("pool/file", false, locked(func(q req) error {
		if hosted == nil {
			return errors.New("ใช้ได้เฉพาะ TinyNAS ที่ติดตั้งบน Linux")
		}
		return a.useFile(q.Path, q.Size)
	}))
	post("pool/replace", false, locked(func(q req) error {
		names, err := checkTargets(a.disks(), q.Disks, q.Confirm)
		if err != nil {
			return err
		}
		if len(names) != 1 {
			return errors.New("เลือกดิสก์ใหม่หนึ่งลูก")
		}
		return a.pool.replace(names[0])
	}))
	post("pool/raid", false, locked(func(q req) error {
		disks, names := a.disks(), []string(nil)
		if len(q.Disks) > 0 {
			var err error
			if names, err = checkTargets(disks, q.Disks, q.Confirm); err != nil {
				return err
			}
		}
		return a.pool.reshape(q.Raid, names, disks)
	}))
	// เลิกใช้พูลโดยไม่ลบข้อมูล เริ่มใหม่ทั้งระบบเพื่อให้แน่ใจว่าไม่มีใครเปิดไฟล์ค้างอยู่
	post("pool/forget", false, locked(func(req) error {
		if a.config().Pool == "" || a.config().File != "" {
			return errors.New("ไม่มีดิสก์ให้เลิกใช้")
		}
		c := a.config()
		c.Pool = ""
		if err := a.save(c); err != nil {
			return err
		}
		time.AfterFunc(500*time.Millisecond, func() { a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART) })
		return nil
	}))
	post("share", false, locked(func(q req) error {
		if _, state, mounted := a.pool.get(); !mounted || state == "degraded" {
			return errors.New("พูลยังไม่พร้อมให้เพิ่มหรือแก้แชร์")
		}
		if s, ok := a.pool.space(q.Name); ok && q.Limit > 0 && q.Limit < s.Used {
			return fmt.Errorf("แชร์นี้ใช้ไปแล้ว %.1f GB ตั้งน้อยกว่านี้ไม่ได้", float64(s.Used)/1e9)
		}
		narrower := false
		return a.update2(&narrower, func(c *Config) (err error) {
			narrower, err = c.putShare(Share{Name: q.Name, Users: q.Users, Readers: q.Readers, Limit: q.Limit})
			return err
		})
	}))
	post("share/delete", false, locked(func(q req) error {
		return a.update(true, func(c *Config) error { return c.deleteShare(q.Name) })
	}))
	post("user", false, locked(func(q req) error {
		existed := slices.ContainsFunc(a.config().Users, func(u User) bool { return u.Name == q.Name })
		return a.update(existed, func(c *Config) error { return c.putUser(q.Name, q.Password) })
	}))
	post("user/delete", false, locked(func(q req) error {
		return a.update(true, func(c *Config) error { return c.deleteUser(q.Name) })
	}))
	post("user/vpn", false, locked(func(q req) error {
		return a.update(!q.Enabled, func(c *Config) error { return c.setUserVPN(q.Name, q.Enabled) })
	}))
	post("vpn", false, locked(func(q req) error {
		if usesHostVPN() {
			return errors.New("NAS ใช้ Tailscale ของ Linux เครื่องนี้ เปิดปิดได้ด้วยคำสั่ง sudo tailscale up และ sudo tailscale down")
		}
		if err := checkServer(q.Server); err != nil {
			return err
		}
		if cur := a.config().VPN; !q.Enabled {
			q.Server = cur.Server
		} else if cur.Enabled {
			return errors.New("VPN เปิดอยู่แล้ว")
		}
		if err := a.update(false, func(c *Config) error { c.VPN.Enabled, c.VPN.Server = q.Enabled, q.Server; return nil }); err != nil {
			return err
		}
		if q.Enabled {
			return a.vpn.start(q.Server)
		}
		a.vpn.stop()
		return nil
	}))
	post("vpn/logout", false, locked(func(q req) error {
		if usesHostVPN() {
			return errors.New("NAS ใช้ Tailscale ของ Linux เครื่องนี้ ออกจากบัญชีได้ด้วยคำสั่ง sudo tailscale logout")
		}
		if err := a.vpn.logout(); err != nil { // ออฟไลน์อยู่ก็ต้องลบกุญแจในเครื่องได้
			logf("logout: %v", err)
		}
		if err := a.update(false, func(c *Config) error { c.VPN = VPNConfig{}; return nil }); err != nil {
			return err
		}
		a.vpn.stop()
		return errors.Join(a.vpn.save(vpnSaved, []byte("{}")), a.vpn.save(certsSaved, []byte("{}")))
	}))
	post("vpn/https", false, locked(func(q req) error {
		if !a.config().VPN.Enabled && !usesHostVPN() {
			return errors.New("เปิด VPN ก่อน")
		}
		return a.update(false, func(c *Config) error { c.VPN.HTTPS = q.Enabled; return nil })
	}))
	post("app/remove", false, locked(func(q req) error {
		if a.app.removeDevice(func(d PushDevice) bool { return d.ID == q.Name }) == 0 {
			return errors.New("ไม่พบเครื่องนี้")
		}
		return nil
	}))
	post("power", false, func(_ http.ResponseWriter, q req) error {
		how := syscall.LINUX_REBOOT_CMD_POWER_OFF
		if q.Action == "reboot" {
			how = syscall.LINUX_REBOOT_CMD_RESTART
		} else if q.Action != "off" {
			return errors.New("คำสั่งไม่ถูกต้อง")
		} else if hosted != nil {
			return errors.New("ปิดเครื่องได้จาก Linux ในเครื่องนั้น")
		}
		time.AfterFunc(500*time.Millisecond, func() { a.shutdown(how) })
		return nil
	})

	return a.guard(m)
}

func (a *App) readBody(w http.ResponseWriter, r *http.Request, public bool) (q req, ok bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "ต้องเป็น JSON", http.StatusUnsupportedMediaType)
		return q, false
	}
	if !public && !a.authed(r) {
		http.Error(w, `{"error":"กรุณาเข้าสู่ระบบ"}`, http.StatusUnauthorized)
		return q, false
	}
	q, ok = decodeJSON[req](w, r)
	q.r = r
	return q, ok
}

func decodeJSON[T any](w http.ResponseWriter, r *http.Request) (q T, ok bool) {
	return decodeLimit[T](w, r, 64<<10)
}

func decodeLimit[T any](w http.ResponseWriter, r *http.Request, limit int64) (q T, ok bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") { // กันเว็บอื่นส่งฟอร์มข้ามมา
		http.Error(w, "ต้องเป็น JSON", http.StatusUnsupportedMediaType)
		return q, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(&q); err != nil {
		reply(w, nil, errors.New("ข้อมูลไม่ถูกต้อง"))
		return q, false
	}
	return q, true
}

func servePage(w http.ResponseWriter, page []byte, csp string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'"+csp)
	w.Write(page)
}

func (a *App) guard(m http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostOK(r.Host, a.vpn.status().Name) {
			http.Error(w, "host ไม่ถูกต้อง", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if hostBlocked(r.URL.Path) {
			reply(w, nil, errors.New("เรื่องนี้ตั้งจาก Linux ในเครื่อง ไม่ใช่จาก TinyNAS"))
			return
		}
		if a.authed(r) {
			a.confirmNet(r)
		}
		m.ServeHTTP(w, r)
	})
}

// update2 เหมือน update แต่ drop รู้ผลหลังแก้ค่าแล้ว
func (a *App) update2(drop *bool, edit func(*Config) error) error {
	c := a.config()
	if err := edit(&c); err != nil {
		return err
	}
	return a.update(*drop, func(n *Config) error { *n = c; return nil })
}

func (a *App) usePool(uuid string) error {
	if err := a.pool.open(uuid, 5*time.Second); err != nil {
		return err
	}
	return a.update(true, func(c *Config) error { c.Pool = uuid; return nil })
}

func (a *App) disks() []Disk {
	a.mu.RLock()
	boot := a.bootDisk
	a.mu.RUnlock()
	uuid, _, _ := a.pool.get()
	return listDisks(boot, uuid)
}

func (c *Config) putUser(name, pw string) error {
	if err := errors.Join(checkUserName(name), checkPassword(pw)); err != nil {
		return err
	}
	u := User{Name: name, NTHash: ntHash(pw)}
	if i := slices.IndexFunc(c.Users, func(x User) bool { return x.Name == name }); i >= 0 {
		u.VPN = c.Users[i].VPN // เปลี่ยนรหัสต้องไม่เปลี่ยนสิทธิ์
		c.Users[i] = u
	} else {
		c.Users = append(c.Users, u)
	}
	return nil
}

func (c *Config) setUserVPN(name string, on bool) error {
	i := slices.IndexFunc(c.Users, func(x User) bool { return x.Name == name })
	if i < 0 {
		return errors.New("ไม่พบผู้ใช้นี้")
	}
	c.Users[i].VPN = on
	return nil
}

// deleteUser ไม่ยอมให้รายชื่อของแชร์ว่างทั้งหมด เพราะแปลว่าเปิดให้ทุกคน
func (c *Config) deleteUser(name string) error {
	n := len(c.Users)
	c.Users = slices.DeleteFunc(c.Users, func(u User) bool { return u.Name == name })
	if len(c.Users) == n {
		return errors.New("ไม่พบผู้ใช้นี้")
	}
	for i, s := range c.Shares {
		if s.open() {
			continue
		}
		gone := func(u string) bool { return u == name }
		s.Users, s.Readers = slices.DeleteFunc(slices.Clone(s.Users), gone), slices.DeleteFunc(slices.Clone(s.Readers), gone)
		if s.open() {
			return fmt.Errorf("%s เป็นคนเดียวที่เข้าแชร์ “%s” ได้ แก้สิทธิ์หรือลบแชร์นั้นก่อน", name, s.Name)
		}
		c.Shares[i] = s
	}
	return nil
}

// putShare เพิ่มหรือแก้แชร์ คืน true ถ้าเป็นการแก้ของเดิม (ต้องตัดการเชื่อมต่อเก่า)
func (c *Config) putShare(s Share) (bool, error) {
	if err := checkShareName(s.Name); err != nil {
		return false, err
	}
	if s.Limit > 0 && s.Limit < minLimit {
		return false, errors.New("ขีดจำกัดน้อยเกินไป")
	}
	for _, u := range slices.Concat(s.Users, s.Readers) {
		if _, ok := c.user(u); !ok {
			return false, fmt.Errorf("ไม่พบผู้ใช้ %q", u)
		}
		if slices.Contains(s.Users, u) && slices.Contains(s.Readers, u) {
			return false, fmt.Errorf("%s มีได้สิทธิ์เดียวในแชร์นี้", u)
		}
	}
	for i, x := range c.Shares {
		if x.Name == s.Name {
			c.Shares[i] = s
			return true, nil
		}
		if strings.EqualFold(x.Name, s.Name) { // SMB ไม่แยกตัวพิมพ์เล็กใหญ่
			return false, fmt.Errorf("มีแชร์ชื่อ “%s” อยู่แล้ว", x.Name)
		}
	}
	c.Shares = append(c.Shares, s)
	return false, nil
}

func (c *Config) deleteShare(name string) error {
	n := len(c.Shares)
	c.Shares = slices.DeleteFunc(c.Shares, func(s Share) bool { return s.Name == name })
	if len(c.Shares) == n {
		return errors.New("ไม่พบแชร์นี้")
	}
	return nil
}

func (a *App) checkAdmin(pw string) bool {
	a.login.Lock()
	defer a.login.Unlock()
	if a.config().adminOK(pw) {
		return true
	}
	time.Sleep(500 * time.Millisecond)
	return false
}

const sessionLife = 12 * time.Hour

func (a *App) newSession(w http.ResponseWriter, r *http.Request) {
	tok := rand.Text()
	a.mu.Lock()
	for k, exp := range a.sessions {
		if time.Now().After(exp) {
			delete(a.sessions, k)
		}
	}
	a.sessions[tok] = time.Now().Add(sessionLife)
	a.mu.Unlock()
	setCookie(w, r, "s", tok, sessionLife)
}

func (a *App) dropSessions() {
	a.mu.Lock()
	clear(a.sessions)
	a.mu.Unlock()
	a.terminal.lock()
}

func (a *App) authed(r *http.Request) bool {
	c, err := r.Cookie(cookieName(r, "s"))
	if err != nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	exp, ok := a.sessions[c.Value]
	return ok && time.Now().Before(exp)
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}

type userView struct {
	Name string `json:"name"`
	VPN  bool   `json:"vpn"`
}

type shareView struct {
	Name    string   `json:"name"`
	Users   []string `json:"users"`
	Readers []string `json:"readers"`
	Limit   uint64   `json:"limit"`
	Used    uint64   `json:"used"`
	Busy    bool     `json:"busy"` // กำลังเตรียม ยังไม่บังคับขีดจำกัด
}

func (a *App) status() map[string]any {
	c := a.config()
	disks := a.disks()
	users := []userView{}
	for _, u := range c.Users {
		users = append(users, userView{u.Name, u.VPN})
	}
	shares := []shareView{}
	for _, s := range c.Shares {
		sp, ok := a.pool.space(s.Name)
		shares = append(shares, shareView{s.Name, append([]string{}, s.Users...), append([]string{}, s.Readers...), s.Limit, sp.Used, s.Limit > 0 && !ok})
	}
	found := map[string]string{} // พูล Btrfs อื่นที่นำมาใช้ต่อได้
	for _, d := range disks {
		if d.super != nil && d.Use == "" {
			found[d.super.FSID] = d.Holds
		}
	}
	health := map[string]DiskHealth{}
	for _, d := range disks {
		if h, ok := a.smart.get(d); ok {
			health[d.Name] = h
		}
	}
	snaps := map[string]any{"count": 0, "restore": a.snaps.status()}
	if _, _, mounted := a.pool.get(); mounted {
		if l := listSnapshots(); len(l) > 0 {
			snaps["count"], snaps["last"] = len(l), l[0].Unix()
		}
	}
	notify := map[string]any{"enabled": c.Notify.Enabled, "error": a.notifier.lastError()}
	if c.Notify.Enabled {
		u := c.Notify.server() + "/" + c.Notify.Topic
		notify["topic"], notify["server"], notify["url"], notify["qr"] = c.Notify.Topic, c.Notify.Server, u, qrPNG(u)
	}
	used, total := memory()
	up, _, _ := strings.Cut(sysStr("/proc/uptime"), ".")
	upSec, _ := strconv.Atoi(up)
	return map[string]any{"host": a.hostStatus(c), "version": version, "ips": append([]string{}, myIPs()...), "ips6": append([]string{}, myIP6s()...), "uptime": upSec, "mem_used": used, "mem_total": total,
		"pool": a.pool.status(), "disks": disks, "found": found, "users": users, "vpn": a.vpn.status(),
		"health": health, "scrub": a.scrub.status(), "snaps": snaps, "notify": notify, "shares": shares,
		"app": map[string]any{"https": a.httpsStatus(), "devices": a.app.view()}, "net": a.netStatus(), "links": a.linkStatus(c), "release": a.release.status(c), "ups": a.ups.status(c.UPS), "watch": a.heartbeat.view(c.Watch), "totp": map[string]any{"on": c.TOTP.on(), "codes": len(c.TOTP.Codes)}, "backup": len(c.Backup.Key) == 32, "update": a.updater.status(), "plugins": a.pluginViews()}
}

// memory นับแรมจริงทั้งหมดที่ระบบกิน รวมตัวเคอร์เนลเอง ซึ่ง MemTotal ไม่ได้รวมไว้
func memory() (used, total uint64) {
	for _, l := range strings.Split(sysStr("/proc/iomem"), "\n") {
		if r, ok := strings.CutSuffix(l, " : System RAM"); ok && l[0] != ' ' {
			var lo, hi uint64
			if n, _ := fmt.Sscanf(r, "%x-%x", &lo, &hi); n == 2 {
				total += hi - lo + 1
			}
		}
	}
	for _, l := range strings.Split(sysStr("/proc/meminfo"), "\n") {
		if strings.HasPrefix(l, "MemAvailable:") {
			kb, _ := strconv.ParseUint(strings.Fields(l)[1], 10, 64)
			used = total - min(total, kb*1024)
		}
	}
	return
}

func (a *App) serve(port int, h http.Handler) error {
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	l, err := listenWeb(port)
	if err != nil {
		return err
	}
	return s.Serve(l)
}
