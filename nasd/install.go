package main

import (
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Installer mode: the ISO loads the kernel and the full image into memory, so the installation media isn't needed again
// and the USB drive it booted from can be overwritten. This mode opens no pool, no SMB and none of the NAS's other API

const installImage = "/install/tinynas.img.gz"

//go:embed web/install.html
var installHTML []byte

type Installer struct {
	mu     sync.Mutex
	State  string `json:"state"` // "", writing, checking, done, error
	Pct    int    `json:"pct"`
	Target string `json:"target,omitempty"`
	Error  string `json:"error,omitempty"`
}

type imageInfo struct {
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}

func (in *Installer) set(state string, pct int) {
	in.mu.Lock()
	in.State, in.Pct = state, pct
	in.mu.Unlock()
}

type installDisk struct {
	Disk
	Blocked string `json:"blocked,omitempty"`
}

// installDisks puts smaller ones first, because the system drive can't hold files afterwards
func installDisks(ds []Disk, need uint64) []installDisk {
	out := []installDisk{}
	for _, d := range ds {
		x := installDisk{Disk: d}
		if d.super != nil && d.super.Label == poolLabel {
			x.Blocked = "TinyNAS data disk. The installer won't touch it"
		} else if d.Size < need {
			x.Blocked = fmt.Sprintf("Too small. At least %d MB is needed", need/1e6+1)
		}
		out = append(out, x)
	}
	slices.SortStableFunc(out, func(a, b installDisk) int {
		if (a.Blocked == "") != (b.Blocked == "") {
			if a.Blocked == "" {
				return -1
			}
			return 1
		}
		if a.Size < b.Size {
			return -1
		} else if a.Size > b.Size {
			return 1
		}
		return 0
	})
	return out
}

func pickInstallTarget(ds []Disk, need uint64, want []Disk, confirm string) (string, error) {
	names, err := checkTargets(ds, want, confirm)
	if err != nil {
		return "", err
	}
	if len(names) != 1 {
		return "", errors.New("Choose just one drive")
	}
	for _, d := range installDisks(ds, need) {
		if d.Name == names[0] && d.Blocked != "" {
			return "", errors.New("Drive " + d.Name + ": " + d.Blocked)
		}
	}
	return names[0], nil
}

// writeImage writes the first sector last, so a drive that wasn't finished doesn't look bootable
func writeImage(src io.Reader, dst *os.File, im imageInfo, progress func(state string, pct int)) error {
	if _, err := dst.WriteAt(make([]byte, 512), 0); err != nil {
		return err
	}
	z, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	const chunk = 1 << 20
	buf, first := make([]byte, chunk), make([]byte, 512)
	sum := sha256.New()
	for off := int64(0); ; {
		n, err := io.ReadFull(z, buf)
		if n > 0 {
			if off+int64(n) > im.Size {
				return errors.New("The image in the installer is damaged")
			}
			sum.Write(buf[:n])
			b, at := buf[:n], off
			if off == 0 {
				copy(first, b)
				b, at = b[512:], 512
			}
			if _, err := dst.WriteAt(b, at); err != nil {
				return err
			}
			off += int64(n)
			progress("writing", int(100*off/im.Size))
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			if off != im.Size {
				return errors.New("The image in the installer is damaged")
			}
			break
		}
		if err != nil {
			return err
		}
	}
	if hex.EncodeToString(sum.Sum(nil)) != im.SHA {
		return errors.New("The image in the installer is damaged. Download the ISO again")
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	// read back from the real drive, not the cache, then write the first sector
	syscall.Syscall6(syscall.SYS_FADVISE64, dst.Fd(), 0, 0, 4, 0, 0)
	sum.Reset()
	sum.Write(first)
	r := io.NewSectionReader(dst, 512, im.Size-512)
	for done := int64(512); done < im.Size; {
		n, err := r.Read(buf)
		if n == 0 && err != nil {
			return err
		}
		sum.Write(buf[:n])
		done += int64(n)
		progress("checking", int(100*done/im.Size))
	}
	if hex.EncodeToString(sum.Sum(nil)) != im.SHA {
		return errors.New("What was read back doesn't match what was written. This drive may be worn out. Try another one")
	}
	if _, err := dst.WriteAt(first, 0); err != nil {
		return err
	}
	return dst.Sync()
}

func (in *Installer) run(name string, im imageInfo) {
	err := func() error {
		src, err := os.Open(installImage)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile("/dev/"+name, os.O_RDWR|syscall.O_EXCL, 0)
		if err != nil {
			return err
		}
		defer dst.Close()
		return writeImage(src, dst, im, in.set)
	}()
	in.mu.Lock()
	in.State = "done"
	if err != nil {
		in.State, in.Error = "error", err.Error()
	}
	in.mu.Unlock()
	logf("install on %s finished (ok=%v)", name, err == nil)
}

func (a *App) installHandler() http.Handler {
	var in Installer
	var im imageInfo
	b, err := os.ReadFile("/install/info.json")
	if err != nil || json.Unmarshal(b, &im) != nil || im.Size < 1<<20 {
		in.State, in.Error = "error", "The installer is incomplete. Download the ISO again"
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { servePage(w, "install", installHTML, "; img-src data:") })
	m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		in.mu.Lock()
		s := map[string]any{"fatal": "", "installer": version, "state": in.State, "pct": in.Pct, "target": in.Target, "error": in.Error}
		busy := in.State == "writing" || in.State == "checking"
		in.mu.Unlock()
		if !busy {
			s["disks"] = installDisks(listDisks("", ""), uint64(im.Size))
		}
		reply(w, s, nil)
	})
	post := func(path string, h func(q req) error) {
		m.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			if q, ok := a.readBody(w, r, true); ok {
				reply(w, map[string]bool{"ok": true}, h(q))
			}
		})
	}
	post("install", func(q req) error {
		in.mu.Lock()
		defer in.mu.Unlock()
		if in.State == "writing" || in.State == "checking" {
			return errors.New("An installation is already running")
		}
		if im.Size == 0 {
			return errors.New(in.Error)
		}
		name, err := pickInstallTarget(listDisks("", ""), uint64(im.Size), q.Disks, q.Confirm)
		if err != nil {
			return err
		}
		in.State, in.Pct, in.Target, in.Error = "writing", 0, name, ""
		go in.run(name, im)
		return nil
	})
	post("power", func(q req) error {
		in.mu.Lock()
		defer in.mu.Unlock()
		if in.State == "writing" || in.State == "checking" {
			return errors.New("Installing. Wait for it to finish first")
		}
		how := syscall.LINUX_REBOOT_CMD_POWER_OFF
		if q.Action == "reboot" {
			how = syscall.LINUX_REBOOT_CMD_RESTART
		}
		in.State = "writing" // no installing while shutting down
		time.AfterFunc(500*time.Millisecond, func() { a.shutdown(how) })
		return nil
	})
	return a.guard(m)
}

func isInstaller(cmdline string) bool {
	return slices.Contains(strings.Fields(cmdline), "tinynas.install")
}
