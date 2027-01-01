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
	op        sync.Mutex // one job that changes settings at a time
	mu        sync.RWMutex
	cfg       Config
	bootDisk  string
	fatal     string // not empty = can't be used yet, and the first setup must not open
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
	login     sync.Mutex // one password check at a time, to slow down guessing
	sessions  map[string]time.Time
	app       WebApp
	https     HTTPS
	funnel    Funnel
	transfers transfers
	files     sync.RWMutex // held for writing = nobody may touch files through the web page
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
	a := &App{fatal: "Starting up…", sessions: map[string]time.Time{}, save: saveToBoot}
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
		return errors.New("Restarting")
	}
	return withBootWritable(func() error { return saveConfig(bootDir, c) })
}

func saveBootFile(name string, b []byte) error {
	if sealed.Load() {
		return nil
	}
	return withBootWritable(func() error { return replaceFile(filepath.Join(bootDir, name), b) })
}

// withBootWritable makes the USB drive writable only for the short moment of saving
func withBootWritable(write func() error) error {
	bootMu.Lock()
	defer bootMu.Unlock()
	if hosted != nil { // a normal folder on the machine
		if err := write(); err != nil {
			return fmt.Errorf("Can't save to %s: %w", hostConfig, err)
		}
		if d, err := os.Open(bootDir); err == nil {
			d.Sync()
			d.Close()
		}
		return nil
	}
	if err := syscall.Mount("", bootDir, "", syscall.MS_REMOUNT|bootFlags, ""); err != nil {
		return fmt.Errorf("Can't write to the system drive: %w", err)
	}
	err := write()
	syscall.Sync()
	syscall.Mount("", bootDir, "", syscall.MS_REMOUNT|bootFlags|syscall.MS_RDONLY, "")
	if err != nil {
		return fmt.Errorf("Can't save to the system drive: %w", err)
	}
	return nil
}

// mountBoot mounts the system drive and returns its disk name, or nothing if it can't
func (a *App) mountBoot() string {
	var parts, disks []string
	for i := 0; ; i++ { // some USB drives take several seconds to appear
		if parts, disks = findBoot(); len(parts) == 1 {
			break
		}
		if len(parts) > 1 { // nothing tells which one the kernel came from, and a guess could use old settings
			a.setFatal("More than one TinyNAS system drive is connected: " + strings.Join(disks, ", ") + ". Shut down, unplug the one you don't use, then turn the machine on again")
		} else if i == 30 {
			a.setFatal("The system drive (partition named TINYNAS) can't be found. Plug it back in and wait a moment")
		}
		time.Sleep(500 * time.Millisecond)
	}
	part, disk := parts[0], disks[0]
	if n, err := freeLostClusters("/dev/" + part); err != nil {
		logf("system drive: %v", err)
	} else if n > 0 {
		logf("system drive: freed %d KB left by an interrupted update", n>>10)
	}
	if err := syscall.Mount("/dev/"+part, bootDir, "vfat", bootFlags|syscall.MS_RDONLY, "umask=0077"); err != nil {
		a.setFatal("Can't open the system drive: " + err.Error())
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
		where = "the system drive"
	} else {
		a.checkRollback()
	}
	c, err := loadConfig(bootDir)
	if err != nil {
		a.setFatal("The settings file in " + where + " is damaged. Delete config.json* from " + where + " and set up again. Data on the disks is still there (" + err.Error() + ")")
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
	nasName.Store(&c.Name)
	a.net.set(c.Net)
	a.mu.Lock()
	a.cfg, a.bootDisk, a.fatal = c, disk, ""
	a.mu.Unlock()
	a.op.Lock()
	defer a.op.Unlock()
	if c.VPN.Enabled || usesHostVPN() {
		go a.vpn.start(c.VPN.Server) // don't wait for the disks: people must be able to look over VPN even when a disk has a problem
	}
	if c.Pool == "" {
		return
	}
	if hosted != nil && c.File != "" {
		var err error
		for n := 0; n < 40; n++ { // the data disks may still be opening
			if _, err = a.pool.attach(c.File); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			logf("pool file: %v", err)
			a.pool.set("missing", "Can't open the file "+c.File+": "+err.Error())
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

// applyShares opens SMB only while the pool is open, otherwise files would be written to memory and lost
func (a *App) applyShares(c Config, drop bool) error {
	if hosted != nil { // close the door before taking rights away
		if err := hosted.setUsers(c); err != nil {
			return err
		}
	}
	if _, _, mounted := a.pool.get(); !mounted {
		return nil
	}
	err := a.makeShares(c) // even after a failure, SMB and the stopped plugins must come back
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

// update changes settings, saves them to the USB drive first, then uses them. The caller must hold a.op
func (a *App) update(drop bool, edit func(*Config) error) error {
	if err := a.saveOnly(edit); err != nil {
		return err
	}
	return a.applyShares(a.config(), drop)
}

// closePool unmounts the pool before the program ends. It doesn't release the lock: a care round still running must finish writing before the unmount, or not write at all,
// or it would write to the empty folder under the pool, which in Linux mode is the machine's disk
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
	a.op.Lock() // not unlocked: nothing may change after this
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
	Lang     string    `json:"lang"`
	Enabled  bool      `json:"enabled"`
	Server   string    `json:"server"`
	Snap     string    `json:"snap"`
	Share    string    `json:"share"`
	Path     string    `json:"path"`
	Label    string    `json:"label"`
	Code     string    `json:"code"`  // code of the second step
	Limit    uint64    `json:"limit"` // bytes
	Size     uint64    `json:"size"`  // GB
	Percent  int       `json:"percent"`
	Minutes  int       `json:"minutes"`
	Net      NetConfig `json:"net"`

	VPN      bool              `json:"vpn"`
	Public   bool              `json:"public"`
	Shares   []string          `json:"shares"`
	Settings map[string]string `json:"settings"`
}

// hostOK stops other websites from controlling this machine with DNS rebinding
func hostOK(h, vpnName string, lan ...string) bool {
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
	return (name == "tinynas" || slices.Contains(lan, name) || hosted != nil && (name == hostname() || name == "localhost")) && slices.Contains([]string{"", "local", "lan", "home", "home.arpa", "localdomain", "internal"}, suffix)
}

func (a *App) handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		if !a.toHTTPS(w, r) {
			a.servePage(w, "index", indexHTML, "; img-src data:")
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
			deny(w)
			return
		}
		reply(w, a.status(pageLang(w)), nil)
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
			for end := time.Now().Add(5 * time.Second); !a.op.TryLock(); time.Sleep(50 * time.Millisecond) { // the care round of every minute only holds it for a moment
				if time.Now().After(end) {
					return errors.New("The system is busy with something else. Try again")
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
	a.lookRoutes(post, locked)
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
			return errors.New("Already set up, or the system isn't ready yet")
		}
		if err := a.update(false, func(c *Config) error { c.Lang = a.lang(q.r); return c.setAdmin(q.Password) }); err != nil {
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
	post("lang", false, func(_ http.ResponseWriter, q req) error {
		if languages()[q.Lang] == nil {
			return errors.New("Invalid settings")
		}
		return a.update(false, func(c *Config) error { c.Lang = q.Lang; return nil })
	})
	post("logout", false, func(w http.ResponseWriter, _ req) error {
		a.dropSessions()
		return nil
	})
	post("admin", false, func(w http.ResponseWriter, q req) error {
		if !a.checkAdmin(q.Old) {
			return errors.New("Wrong old password")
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
			return errors.New("Storage is already in use")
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
			return errors.New("Storage is already in use")
		}
		if m, _ := members(a.disks(), q.UUID); len(m) == 0 {
			return errors.New("This storage can't be found")
		}
		return a.usePool(q.UUID)
	}))
	post("pool/file", false, locked(func(q req) error {
		if hosted == nil {
			return errors.New("Only works with TinyNAS installed on Linux")
		}
		return a.useFile(q.Path, q.Size)
	}))
	post("pool/replace", false, locked(func(q req) error {
		names, err := checkTargets(a.disks(), q.Disks, q.Confirm)
		if err != nil {
			return err
		}
		if len(names) != 1 {
			return errors.New("Choose one new disk")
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
	// stop using the pool without erasing it. The whole system restarts, to be sure nobody has a file open
	post("pool/forget", false, locked(func(req) error {
		if a.config().Pool == "" || a.config().File != "" {
			return errors.New("There are no disks to stop using")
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
			return errors.New("The storage isn't ready for adding or changing shares")
		}
		if s, ok := a.pool.space(q.Name); ok && q.Limit > 0 && q.Limit < s.Used {
			return fmt.Errorf("This share already uses %.1f GB. The limit can't be lower", float64(s.Used)/1e9)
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
			return errors.New("The NAS uses Tailscale on this Linux machine. Turn it on and off with sudo tailscale up and sudo tailscale down")
		}
		if err := checkServer(q.Server); err != nil {
			return err
		}
		if cur := a.config().VPN; !q.Enabled {
			q.Server = cur.Server
		} else if cur.Enabled {
			return errors.New("VPN is already on")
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
			return errors.New("The NAS uses Tailscale on this Linux machine. Sign out with sudo tailscale logout")
		}
		if err := a.vpn.logout(); err != nil { // even offline, the machine's key must be deleted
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
			return errors.New("Turn on VPN first")
		}
		return a.update(false, func(c *Config) error { c.VPN.HTTPS = q.Enabled; return nil })
	}))
	post("app/remove", false, locked(func(q req) error {
		if a.app.removeDevice(func(d PushDevice) bool { return d.ID == q.Name }) == 0 {
			return errors.New("This device can't be found")
		}
		return nil
	}))
	post("power", false, func(_ http.ResponseWriter, q req) error {
		how := syscall.LINUX_REBOOT_CMD_POWER_OFF
		if q.Action == "reboot" {
			how = syscall.LINUX_REBOOT_CMD_RESTART
		} else if q.Action != "off" {
			return errors.New("Invalid command")
		} else if hosted != nil {
			return errors.New("Shut the machine down from Linux itself")
		}
		time.AfterFunc(500*time.Millisecond, func() { a.shutdown(how) })
		return nil
	})

	return a.guard(m)
}

func (a *App) readBody(w http.ResponseWriter, r *http.Request, public bool) (q req, ok bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		fail(w, "Must be JSON", http.StatusUnsupportedMediaType)
		return q, false
	}
	if !public && !a.authed(r) {
		deny(w)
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
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") { // stops other websites from sending forms here
		fail(w, "Must be JSON", http.StatusUnsupportedMediaType)
		return q, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(&q); err != nil {
		reply(w, nil, errors.New("Invalid data"))
		return q, false
	}
	return q, true
}

func servePage(w http.ResponseWriter, name string, page []byte, csp string) {
	sendPage(w, webPage(name, page, pageLang(w)), csp)
}

// servePage of the running NAS has its name
func (a *App) servePage(w http.ResponseWriter, name string, page []byte, csp string) {
	sendPage(w, a.config().dress(webPage(name, page, pageLang(w))), csp)
}

func sendPage(w http.ResponseWriter, page []byte, csp string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; form-action 'none'"+csp)
	w.Write(page)
}

func (a *App) guard(m http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.hostOK(r.Host) {
			fail(w, "Invalid host", http.StatusForbidden)
			return
		}
		w.Header().Set(langHeader, a.lang(r))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if hostBlocked(r.URL.Path) {
			reply(w, nil, errors.New("This is set from Linux on the machine, not from TinyNAS"))
			return
		}
		if a.authed(r) {
			a.confirmNet(r)
		}
		m.ServeHTTP(w, r)
	})
}

// update2 is like update, but drop is only known after the settings changed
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
		u.VPN = c.Users[i].VPN // changing a password must not change rights
		c.Users[i] = u
	} else {
		c.Users = append(c.Users, u)
	}
	return nil
}

func (c *Config) setUserVPN(name string, on bool) error {
	i := slices.IndexFunc(c.Users, func(x User) bool { return x.Name == name })
	if i < 0 {
		return errors.New("This user can't be found")
	}
	c.Users[i].VPN = on
	return nil
}

// deleteUser doesn't let a share's lists become all empty, because that means open to everyone
func (c *Config) deleteUser(name string) error {
	n := len(c.Users)
	c.Users = slices.DeleteFunc(c.Users, func(u User) bool { return u.Name == name })
	if len(c.Users) == n {
		return errors.New("This user can't be found")
	}
	for i, s := range c.Shares {
		if s.open() {
			continue
		}
		gone := func(u string) bool { return u == name }
		s.Users, s.Readers = slices.DeleteFunc(slices.Clone(s.Users), gone), slices.DeleteFunc(slices.Clone(s.Readers), gone)
		if s.open() {
			return fmt.Errorf("%s is the only one who can open the share “%s”. Change its access or delete the share first", name, s.Name)
		}
		c.Shares[i] = s
	}
	return nil
}

// putShare adds or changes a share. True if it changed an existing one (old connections must be cut)
func (c *Config) putShare(s Share) (bool, error) {
	if err := checkShareName(s.Name); err != nil {
		return false, err
	}
	if s.Limit > 0 && s.Limit < minLimit {
		return false, errors.New("The limit is too small")
	}
	for _, u := range slices.Concat(s.Users, s.Readers) {
		if _, ok := c.user(u); !ok {
			return false, fmt.Errorf("User %q can't be found", u)
		}
		if slices.Contains(s.Users, u) && slices.Contains(s.Readers, u) {
			return false, fmt.Errorf("%s can have only one kind of access to this share", u)
		}
	}
	for i, x := range c.Shares {
		if x.Name == s.Name {
			c.Shares[i] = s
			return true, nil
		}
		if strings.EqualFold(x.Name, s.Name) { // SMB doesn't tell upper and lower case apart
			return false, fmt.Errorf("A share named “%s” already exists", x.Name)
		}
	}
	c.Shares = append(c.Shares, s)
	return false, nil
}

func (c *Config) deleteShare(name string) error {
	n := len(c.Shares)
	c.Shares = slices.DeleteFunc(c.Shares, func(s Share) bool { return s.Name == name })
	if len(c.Shares) == n {
		return errors.New("This share can't be found")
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
	b, err := json.Marshal(v)
	if err != nil {
		logf("reply: %v", err)
	}
	w.Write(translateJSON(pageLang(w), append(b, '\n')))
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
	Busy    bool     `json:"busy"` // preparing, the limit isn't enforced yet
}

func (a *App) status(lang string) map[string]any {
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
	found := map[string]string{} // another Btrfs pool that could be used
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
		"app": map[string]any{"https": a.httpsStatus(), "devices": a.app.view()}, "net": a.netStatus(), "links": a.linkStatus(c), "release": a.release.status(c, lang), "ups": a.ups.status(c.UPS), "watch": a.heartbeat.view(c.Watch), "totp": map[string]any{"on": c.TOTP.on(), "codes": len(c.TOTP.Codes)}, "backup": len(c.Backup.Key) == 32, "update": a.updater.status(), "plugins": a.pluginViews(lang), "lang": okLang(c.Lang), "lan": lanName(c.Name)}
}

// memory counts all real memory the system uses, including the kernel itself, which MemTotal leaves out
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
