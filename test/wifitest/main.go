// wifitest creates a fake Wi-Fi network in the VM before nasd starts: one card is a router connected to eth1, the other belongs to the NAS
// Only in the test image (build.sh testwifi)
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const dir = "/wifitest/"

func say(f string, a ...any) { // The test page reads it through the terminal
	if l, err := os.OpenFile("/run/wifitest.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
		fmt.Fprintf(l, f+"\n", a...)
		l.Close()
	}
}

func must(what string, err error) {
	if err != nil {
		say("%s: %v", what, err)
	}
}

type module struct{ Deps []string }

var mods map[string]module
var done []string

func load(name, args string) error {
	if slices.Contains(done, name) {
		return nil
	}
	done = append(done, name)
	for _, d := range mods[name].Deps {
		if err := load(d, ""); err != nil {
			return err
		}
	}
	b, err := os.ReadFile(dir + "mod/" + name + ".ko")
	if err == nil {
		err = unix.InitModule(b, args)
	}
	if err == unix.EEXIST {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func ifreq(fd int, req uintptr, name string, v uint32) error {
	var r [40]byte
	copy(r[:15], name)
	*(*uint32)(unsafe.Pointer(&r[16])) = v
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(unsafe.Pointer(&r))); e != 0 {
		return e
	}
	return nil
}

func main() {
	b, err := os.ReadFile(dir + "index.json")
	must("index", err)
	must("index", json.Unmarshal(b, &struct{ Modules *map[string]module }{&mods}))
	if len(os.Args) > 1 { // Loads every module we ship. Drivers without a device must load without crashing
		time.Sleep(20 * time.Second)
		var bad []string
		files, _ := filepath.Glob(dir + "mod/*.ko")
		for _, f := range files {
			if err := load(strings.TrimSuffix(filepath.Base(f), ".ko"), ""); err != nil {
				bad = append(bad, err.Error())
			}
		}
		say("loaded modules: %d failed: %d %s", len(files), len(bad), strings.Join(bad, ", "))
		return
	}
	must("radio", load("mac80211_hwsim", "radios=2"))
	must("bridge", load("bridge", ""))
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	must("socket", err)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat("/sys/class/net/eth1"); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	name := append([]byte("br0"), 0)
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCBRADDBR, uintptr(unsafe.Pointer(&name[0]))); e != 0 {
		say("br0: %v", e)
	}
	ifc, err := os.ReadFile("/sys/class/net/eth1/ifindex")
	must("eth1", err)
	var n uint32
	fmt.Sscan(string(ifc), &n)
	must("eth1 -> br0", ifreq(fd, unix.SIOCBRADDIF, "br0", n))
	must("eth1 up", ifreq(fd, unix.SIOCSIFFLAGS, "eth1", unix.IFF_UP))
	must("br0 up", ifreq(fd, unix.SIOCSIFFLAGS, "br0", unix.IFF_UP))
	os.MkdirAll("/run/hostapd", 0700)
	out, err := exec.Command("/bin/hostapd", "-B", dir+"hostapd.conf").CombinedOutput()
	say("hostapd: %v %s", err, strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", " | "))
	all := exec.Command("/proc/self/exe", "all")
	must("all", all.Start())
}
