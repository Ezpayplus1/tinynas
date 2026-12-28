package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
)

// Backs up all settings of the machine into one file, encrypted with the admin password.
// The system also keeps a copy on the data disks, so a new USB drive gets everything back even if nothing was ever downloaded

const (
	sysDir      = dataDir + "/.tinynas" // a separate subvolume: it belongs to the system and is not part of restore points
	backupName  = "settings.tnb"
	backupMagic = "TNASSET1"
	backupMax   = 1 << 20
	lookDir     = "/run/look"
)

// BackupKey comes from the admin password. It is kept so new copies can be written without asking for the password
type BackupKey struct {
	Salt []byte `json:"salt"`
	Key  []byte `json:"key"`
}

func newBackupKey(pw string) BackupKey {
	salt := make([]byte, 16)
	rand.Read(salt)
	return BackupKey{salt, hashAdmin(pw, salt)}
}

type backupData struct {
	Version string            `json:"version"`
	Linux   bool              `json:"linux"` // made by a TinyNAS installed on Linux
	Files   map[string][]byte `json:"files"`
}

func backupCipher(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

func sealBackup(d backupData, k BackupKey) ([]byte, error) {
	plain, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	c, err := backupCipher(k.Key)
	if err != nil {
		return nil, err
	}
	head := append([]byte(backupMagic), k.Salt...)
	return c.Seal(bytes.Clone(head), nil, plain, head), nil
}

func openBackup(b []byte, pw string) (d backupData, err error) {
	n := len(backupMagic) + 16
	if len(b) < n || !bytes.HasPrefix(b, []byte(backupMagic)) {
		return d, errors.New("This is not a TinyNAS settings backup (.tnb)")
	}
	c, err := backupCipher(hashAdmin(pw, b[len(backupMagic):n]))
	if err != nil {
		return d, err
	}
	plain, err := c.Open(nil, nil, b[n:], b[:n])
	if err != nil {
		return d, errors.New("Wrong password, or the file is damaged. Use the admin password from the day of the backup")
	}
	var conf Config
	if json.Unmarshal(plain, &d) != nil || json.Unmarshal(d.Files[configName], &conf) != nil || len(conf.AdminHash) != 32 {
		return d, errors.New("The backup file is incomplete")
	}
	return d, nil
}

// collectBackup gathers the settings files. Open sign-ins are left out
func (a *App) collectBackup() (backupData, error) {
	d := backupData{Version: version, Linux: hosted != nil, Files: map[string][]byte{}}
	b, err := json.Marshal(a.config())
	if err != nil {
		return d, err
	}
	d.Files[configName] = b
	a.app.mu.Lock()
	st := a.app.st
	st.Sessions = nil
	b, err = json.Marshal(st)
	a.app.mu.Unlock()
	if err != nil {
		return d, err
	}
	d.Files[webAppSaved] = b
	for _, n := range []string{vpnSaved, certsSaved} {
		if b, err := os.ReadFile(filepath.Join(bootDir, n)); err == nil {
			d.Files[n] = b
		} else if !errors.Is(err, fs.ErrNotExist) {
			return d, err
		}
	}
	return d, nil
}

func (a *App) backup() ([]byte, error) {
	k := a.config().Backup
	if len(k.Key) != 32 {
		return nil, errors.New("Sign out and in again once, then try again")
	}
	d, err := a.collectBackup()
	if err != nil {
		return nil, err
	}
	return sealBackup(d, k)
}

// learnKey remembers the key from a password that was just checked, for machines whose password was set before 0.13.0
func (a *App) learnKey(pw string) {
	if len(a.config().Backup.Key) == 32 {
		return
	}
	k := newBackupKey(pw)
	a.op.Lock()
	defer a.op.Unlock()
	c := a.config()
	if len(c.Backup.Key) == 32 || !c.adminOK(pw) {
		return
	}
	c.Backup = k
	if err := a.save(c); err != nil {
		logf("%v", err)
		return
	}
	a.mu.Lock()
	a.cfg = c
	a.mu.Unlock()
}

// ensureSysDir makes the system's place in the pool. Call it only when the pool is writable
func ensureSysDir() error {
	if _, err := os.Lstat(sysDir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := run(time.Minute, "/bin/btrfs", "subvolume", "create", sysDir); err != nil {
		return err
	}
	return os.Chmod(sysDir, 0700)
}

type keptBackup struct {
	sum [32]byte
	at  time.Time
}

// keepBackup writes a copy to the data disks when something changed. Called from the care loop
func (a *App) keepBackup(last *keptBackup) error {
	k := a.config().Backup
	if len(k.Key) != 32 || sealed.Load() {
		return nil
	}
	d, err := a.collectBackup()
	if err != nil {
		return err
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(append(b, k.Key...))
	p := filepath.Join(sysDir, backupName)
	if _, err := os.Stat(p); err == nil && sum == last.sum {
		return nil
	}
	if b, err = sealBackup(d, k); err != nil {
		return err
	}
	if err := ensureSysDir(); err != nil {
		return err
	}
	if err := errors.Join(writeSync(p+".new", b), os.Rename(p+".new", p)); err != nil {
		return err
	}
	*last = keptBackup{sum, time.Now()}
	return nil
}

// ---- restore ----

// sealed: restored and about to restart. The old settings still in memory must not overwrite what was just restored
var sealed atomic.Bool

func (a *App) restoreBackup(d backupData) error {
	var c Config
	if err := json.Unmarshal(d.Files[configName], &c); err != nil {
		return err
	}
	if d.Linux != (hosted != nil) { // other kind of install: the network and the pool file belong to the old machine
		c.Net, c.Wifi, c.File = NetConfig{}, WifiConfig{}, ""
	}
	if c.File != "" {
		if _, err := os.Stat(hostRoot + c.File); err != nil {
			c.Pool, c.File = "", ""
		}
	}
	sealed.Store(true)
	err := withBootWritable(func() error {
		for _, n := range []string{webAppSaved, vpnSaved, certsSaved} {
			if b := d.Files[n]; len(b) > 0 {
				p := filepath.Join(bootDir, n)
				if err := errors.Join(writeSync(p+".new", b), os.Rename(p+".new", p)); err != nil {
					return err
				}
			}
		}
		return saveConfig(bootDir, c)
	})
	if err != nil {
		sealed.Store(false)
		return err
	}
	logf("settings restored, restarting")
	time.AfterFunc(500*time.Millisecond, func() { a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART) })
	return nil
}

type foundBackup struct {
	UUID  string `json:"uuid"`
	Time  int64  `json:"time"`
	Disks string `json:"disks"`
	data  []byte
}

// peekPool mounts a pool read-only for a moment. Nothing is written to the disks, not even a log replay
func peekPool(m map[uint64]Disk, want int) (f foundBackup, err error) {
	dev := ""
	for id, d := range m {
		if id == 0 {
			want++
		}
		dev = "/dev/" + d.Name
		if f.Disks != "" {
			f.Disks += " + "
		}
		f.Disks += d.Name
		btrfsScan(dev)
	}
	opts := "rescue=nologreplay"
	if len(m) < want {
		opts += ",degraded"
	}
	if err := os.MkdirAll(lookDir, 0700); err != nil {
		return f, err
	}
	if err := syscall.Mount(dev, lookDir, "btrfs", poolFlags|syscall.MS_RDONLY, opts); err != nil {
		return f, err
	}
	defer syscall.Unmount(lookDir, syscall.MNT_DETACH)
	p := filepath.Join(lookDir, filepath.Base(sysDir), backupName)
	fi, err := os.Lstat(p)
	if err != nil {
		return f, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > backupMax {
		return f, errors.New("not a backup")
	}
	f.Time = fi.ModTime().Unix()
	f.data, err = os.ReadFile(p)
	return f, err
}

func (a *App) findBackups() (out []foundBackup) {
	disks, seen := a.disks(), map[string]bool{}
	for _, d := range disks {
		if d.super == nil || d.Use != "" || seen[d.super.FSID] {
			continue
		}
		seen[d.super.FSID] = true
		m, want := members(disks, d.super.FSID)
		if f, err := peekPool(m, want); err == nil {
			f.UUID = d.super.FSID
			out = append(out, f)
		}
	}
	return
}

func (a *App) needsSetup() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.fatal == "" && a.cfg.AdminHash == nil
}

func (a *App) backupRoutes(m *http.ServeMux) {
	unauthorized := func(w http.ResponseWriter) {
		deny(w)
	}
	m.HandleFunc("GET /api/backup", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			unauthorized(w)
			return
		}
		b, err := a.backup()
		if err != nil {
			reply(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tinynas-settings-%s.tnb"`, time.Now().Format("2006-01-02")))
		w.Write(b)
	})
	// only at first setup: look for copies on the connected disks
	m.HandleFunc("GET /api/backup/found", func(w http.ResponseWriter, r *http.Request) {
		if !a.needsSetup() {
			unauthorized(w)
			return
		}
		a.op.Lock()
		defer a.op.Unlock()
		out := []foundBackup{}
		if a.needsSetup() {
			out = append(out, a.findBackups()...)
		}
		reply(w, out, nil)
	})
	m.HandleFunc("POST /api/backup/restore", func(w http.ResponseWriter, r *http.Request) {
		if !a.needsSetup() && !a.authed(r) {
			unauthorized(w)
			return
		}
		q, ok := decodeLimit[struct {
			File     []byte `json:"file"`
			UUID     string `json:"uuid"`
			Password string `json:"password"` // of the backup file
			Admin    string `json:"admin"`    // of this machine, if it is already set
		}](w, r, backupMax*2)
		if !ok {
			return
		}
		a.op.Lock()
		defer a.op.Unlock()
		reply(w, map[string]bool{"ok": true}, func() error {
			if sealed.Load() || a.closing.Load() {
				return errors.New("Restarting")
			}
			if !a.needsSetup() && !a.checkAdmin(q.Admin) {
				return errors.New("The admin password of this NAS is wrong")
			}
			if len(q.File) == 0 && a.needsSetup() {
				for _, f := range a.findBackups() {
					if f.UUID == q.UUID {
						q.File = f.data
					}
				}
				if len(q.File) == 0 {
					return errors.New("The copy is no longer on this disk")
				}
			}
			a.login.Lock() // guessing the file's password is as slow as guessing the admin password
			d, err := openBackup(q.File, q.Password)
			if err != nil {
				time.Sleep(500 * time.Millisecond)
			}
			a.login.Unlock()
			if err != nil {
				return err
			}
			return a.restoreBackup(d)
		}())
	})
}
