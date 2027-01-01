package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// Extras most machines don't need: kernel modules, Wi-Fi firmware and wpa_supplicant.
//
// They are one tar.xz on the USB drive, not in memory. Only the needed files are unpacked, when they are needed, so machines without Wi-Fi are not affected.
// It follows tailscaled.gz in the same file, because versions before 0.11 accept updates with two files only, and they already check the sha256 of the whole file
//
//	gzip(tailscaled) | tar.xz | where tar.xz starts (8 bytes) | extrasMagic

const extrasMagic = "TNASXTR1"

var extrasSHA string // of the tar.xz, set at build time

type extraModule struct {
	Deps  []string `json:"deps,omitempty"`  // everything to load before it, in order
	Alias []string `json:"alias,omitempty"` // supported devices
	After []string `json:"after,omitempty"` // helpers the module asks for later by itself
}

type Extras struct {
	mu      sync.Mutex
	loading sync.Mutex
	archive string
	ready   bool
	checked bool
	modules map[string]extraModule
	fw      map[string]string // name the driver asks for -> file
}

// openExtras returns the tar.xz part of the file
func openExtras(archive string) (*os.File, *io.SectionReader, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, nil, err
	}
	bad := func() (*os.File, *io.SectionReader, error) {
		f.Close()
		return nil, nil, errors.New("The extras are missing on the system drive")
	}
	st, err := f.Stat()
	var end [16]byte
	if err != nil || st.Size() < 16 {
		return bad()
	}
	if _, err := f.ReadAt(end[:], st.Size()-16); err != nil || string(end[8:]) != extrasMagic {
		return bad()
	}
	at := int64(binary.LittleEndian.Uint64(end[:8]))
	if at <= 0 || at > st.Size()-16 {
		return bad()
	}
	return f, io.NewSectionReader(f, at, st.Size()-16-at), nil
}

// extract gives the wanted files to got one by one and stops when it has them all. It returns the names not found
func (x *Extras) extract(want []string, got func(name string, r io.Reader) error) ([]string, error) {
	f, sec, err := openExtras(x.archive)
	if err != nil {
		return want, err
	}
	defer f.Close()
	if !x.checked {
		h := sha256.New()
		if _, err := io.Copy(h, sec); err != nil {
			return want, err
		}
		if hex.EncodeToString(h.Sum(nil)) != extrasSHA {
			return want, errors.New("The Wi-Fi files on the system drive are damaged or from another version. Install TinyNAS on it again")
		}
		x.checked = true
	}
	sec.Seek(0, io.SeekStart)
	cmd := exec.Command("/bin/busybox", "xzcat")
	cmd.Stdin = sec
	out, err := cmd.StdoutPipe()
	if err != nil {
		return want, err
	}
	if err := cmd.Start(); err != nil {
		return want, err
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	left := slices.Clone(want)
	for t := tar.NewReader(out); len(left) > 0; {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return left, err
		}
		i := slices.Index(left, h.Name)
		if i < 0 {
			continue
		}
		if err := got(h.Name, t); err != nil {
			return left, err
		}
		left = slices.Delete(left, i, i+1)
	}
	return left, nil
}

func (x *Extras) read(name string) ([]byte, error) {
	var b []byte
	left, err := x.extract([]string{name}, func(_ string, r io.Reader) (err error) { b, err = io.ReadAll(r); return })
	if err == nil && len(left) > 0 {
		err = fs.ErrNotExist
	}
	return b, err
}

func (x *Extras) open() error {
	if x.ready {
		return nil
	}
	b, err := x.read("index.json")
	if err != nil {
		return err
	}
	var i struct {
		Modules  map[string]extraModule `json:"modules"`
		Firmware map[string]string      `json:"firmware"`
	}
	if err := json.Unmarshal(b, &i); err != nil {
		return err
	}
	x.modules, x.fw, x.ready = i.Modules, i.Firmware, true
	return nil
}

func moduleLoaded(name string) bool {
	_, err := os.Stat("/sys/module/" + name)
	return err == nil
}

// order lists the modules that really have to be loaded, dependencies first
func (x *Extras) order(names []string, loaded func(string) bool) (out []string) {
	var later []string
	var add func(string)
	add = func(n string) {
		if slices.Contains(out, n) || loaded(n) {
			return
		}
		for _, d := range x.modules[n].Deps {
			add(d)
		}
		out = append(out, n)
		later = append(later, x.modules[n].After...)
	}
	for _, n := range names {
		add(n)
	}
	for len(later) > 0 { // helpers depend on the main module, so they come after it
		n := later[0]
		later = later[1:]
		add(n)
	}
	return
}

// load loads a module and everything it needs first. Loaded ones are skipped
func (x *Extras) load(names ...string) error {
	x.loading.Lock()
	defer x.loading.Unlock()
	order, files, err := x.files(names)
	if err != nil {
		return err
	}
	var errs error
	for _, n := range order { // x.mu is not held: some drivers ask for firmware before InitModule returns
		if err := unix.InitModule(files[n], ""); err != nil && !errors.Is(err, unix.EEXIST) {
			errs = errors.Join(errs, fmt.Errorf("Loading %s: %w", n, err))
		}
		delete(files, n)
	}
	return errs
}

func (x *Extras) files(names []string) (order []string, files map[string][]byte, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if err := x.open(); err != nil {
		return nil, nil, err
	}
	if order = x.order(names, moduleLoaded); len(order) == 0 {
		return nil, nil, nil
	}
	want := make([]string, len(order))
	for i, n := range order {
		want[i] = "mod/" + n + ".ko"
	}
	files = map[string][]byte{}
	left, err := x.extract(want, func(n string, r io.Reader) (err error) {
		files[strings.TrimSuffix(path.Base(n), ".ko")], err = io.ReadAll(r)
		return
	})
	if err == nil && len(left) > 0 {
		err = fmt.Errorf("Missing module %s", strings.Join(left, " "))
	}
	return order, files, err
}

// matching finds modules that support a device. A module's alias is a shell pattern
func (x *Extras) matching(alias string) (out []string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.open() != nil {
		return nil
	}
	for n, m := range x.modules {
		if slices.ContainsFunc(m.Alias, func(p string) bool { ok, _ := path.Match(p, alias); return ok }) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return
}

// ---- devices and firmware ----

func parseUevent(b []byte) map[string]string {
	m := map[string]string{}
	for _, f := range bytes.Split(b, []byte{0}) {
		if k, v, ok := strings.Cut(string(f), "="); ok {
			m[k] = v
		}
	}
	return m
}

// firmware gives the kernel the file a driver asked for. If there is none it must say so at once, or the driver waits a minute
func (x *Extras) firmware(dir, name string) {
	set := func(v string) error { return os.WriteFile(dir+"/loading", []byte(v), 0) }
	x.mu.Lock()
	err := x.open()
	if err == nil && x.fw[name] == "" {
		err = fs.ErrNotExist
	}
	var b []byte
	if err == nil {
		b, err = x.read("fw/" + x.fw[name])
	}
	x.mu.Unlock()
	if err == nil {
		if err = set("1"); err == nil {
			if err = os.WriteFile(dir+"/data", b, 0); err == nil {
				err = set("0")
			}
		}
	}
	if err != nil {
		set("-1")
		if !errors.Is(err, fs.ErrNotExist) {
			logf("firmware %s: %v", name, err)
		}
	}
}

// watchDevices loads Wi-Fi drivers for devices that are present or plugged in later, and sends the firmware the drivers ask for
func (x *Extras) watchDevices() {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.NETLINK_KOBJECT_UEVENT)
	if err == nil {
		unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUFFORCE, 1<<20)
		err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1})
	}
	if err != nil {
		logf("devices: %v", err)
		return
	}
	tried := map[string]bool{}
	found := make(chan string, 256)
	go func() { // apart from the reader, because a driver asks for firmware as soon as it is loaded
		for alias := range found {
			for _, m := range x.matching(alias) {
				if tried[m] {
					continue
				}
				tried[m] = true
				logf("loading driver %s", m)
				if err := x.load(m); err != nil {
					logf("driver %s: %v", m, err)
				}
			}
		}
	}()
	go func() {
		for _, pat := range []string{"/sys/bus/pci/devices/*/modalias", "/sys/bus/usb/devices/*/modalias"} {
			files, _ := filepath.Glob(pat)
			for _, f := range files {
				if _, err := os.Stat(filepath.Dir(f) + "/driver"); err != nil { // existing ones use drivers built into the kernel
					found <- sysStr(f)
				}
			}
		}
	}()
	waiting, _ := filepath.Glob("/sys/class/firmware/*/loading")
	for _, f := range waiting {
		go x.firmware(filepath.Dir(f), strings.ReplaceAll(filepath.Base(filepath.Dir(f)), "!", "/"))
	}
	buf := make([]byte, 16<<10)
	for {
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if errors.Is(err, unix.ENOBUFS) || errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			logf("devices: %v", err)
			return
		}
		if a, ok := from.(*unix.SockaddrNetlink); !ok || a.Pid != 0 { // only messages from the kernel
			continue
		}
		ev := parseUevent(buf[:n])
		switch {
		case ev["ACTION"] != "add":
		case ev["FIRMWARE"] != "":
			go x.firmware("/sys"+ev["DEVPATH"], ev["FIRMWARE"])
		case ev["MODALIAS"] != "" && (ev["SUBSYSTEM"] == "usb" || ev["SUBSYSTEM"] == "pci"):
			select {
			case found <- ev["MODALIAS"]:
			default:
			}
		}
	}
}
