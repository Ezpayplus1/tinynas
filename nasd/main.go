// TinyNAS: โปรแกรมเดียวที่เป็นทั้ง init (PID 1), ตัวจัดการดิสก์/เครือข่าย และหน้าเว็บ
package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"
)

var version = "dev" // build.sh ใส่ให้

func logf(f string, a ...any) { fmt.Fprintf(os.Stderr, "tinynas: "+f+"\n", a...) }

func output(limit time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func run(limit time.Duration, name string, args ...string) error {
	out, err := output(limit, name, args...)
	if err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(name), err, strings.TrimSpace(out))
	}
	return nil
}

func mountSystem() {
	const f = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC
	for _, m := range []struct {
		src, dst, typ string
		flags         uintptr
	}{
		{"proc", "/proc", "proc", f}, {"sysfs", "/sys", "sysfs", f},
		{"devtmpfs", "/dev", "devtmpfs", syscall.MS_NOSUID | syscall.MS_NOEXEC},
		{"tmpfs", "/run", "tmpfs", f},
	} {
		if err := syscall.Mount(m.src, m.dst, m.typ, m.flags, ""); err != nil {
			logf("mount %s: %v", m.dst, err)
		}
	}
	setupCgroups()
	os.WriteFile("/proc/sys/kernel/io_uring_disabled", []byte("2"), 0644) // ไม่มีใครใช้ และเป็นทางเจาะเคอร์เนลที่พบบ่อย
}

// watchPowerButton ปิดเครื่องอย่างปลอดภัยเมื่อกดปุ่มเปิดปิดที่ตัวเครื่อง
func watchPowerButton(off func()) {
	names, _ := filepath.Glob("/sys/class/input/event*/device/name")
	for _, n := range names {
		if !strings.Contains(sysStr(n), "Power Button") {
			continue
		}
		ev := filepath.Base(filepath.Dir(filepath.Dir(n)))
		go func() {
			fh, err := os.Open("/dev/input/" + ev)
			if err != nil {
				return
			}
			b := make([]byte, 24)
			for {
				if _, err := io.ReadFull(fh, b); err != nil {
					return
				}
				if binary.LittleEndian.Uint16(b[16:]) == 1 && binary.LittleEndian.Uint16(b[18:]) == 116 && b[20] == 1 {
					off()
				}
			}
		}()
	}
}

func main() {
	if os.Args[0] == sandboxArg0 { // ตรวจก่อน PID เพราะปลั๊กอินก็เป็น PID 1 ในกลุ่มของมันเอง
		sandboxMain()
	}
	if os.Args[0] == shellArg0 {
		shellMain()
	}
	if os.Getpid() != 1 {
		fmt.Println("TinyNAS", version, "ต้องรันเป็น PID 1 ของอิมเมจ")
		os.Exit(1)
	}
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(32 << 20)
	syscall.Umask(0027)
	os.Setenv("PATH", "/bin")
	mountSystem()

	a := newApp()
	cmdline := sysStr("/proc/cmdline")
	a.updater.init(cmdline)
	h, title := a.handler(), "TinyNAS"
	installer := isInstaller(cmdline)
	if installer {
		h, title = a.installHandler(), "TinyNAS installer"
		a.net.set(NetConfig{})
	}
	if a.updater.testing() {
		go a.watchTrial()
	}
	if err := installFirewall(nil); err != nil { // ไม่มีไฟร์วอลล์ = ไม่เปิดบริการ
		a.setFatal("เปิดไฟร์วอลล์ไม่ได้: " + err.Error())
		a.blocked = true
	}
	watchPowerButton(func() { a.shutdown(syscall.LINUX_REBOOT_CMD_POWER_OFF) })
	go func() { // คำสั่ง reboot และ poweroff ใน terminal ส่งสัญญาณมาที่ PID 1
		c := make(chan os.Signal, 1)
		signal.Notify(c, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2)
		if <-c == syscall.SIGTERM {
			a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART)
		}
		a.shutdown(syscall.LINUX_REBOOT_CMD_POWER_OFF)
	}()
	var last []string
	go a.net.watch(func() {
		if ips := myIPs(); !slices.Equal(ips, last) {
			last = ips
			for _, ip := range ips {
				fmt.Printf("\n  %s %s  ->  http://%s\n\n", title, version, ip)
			}
		}
	})
	go keepTime()
	if !a.blocked && !installer {
		go a.boot()
		go a.care()
		go a.keepCert()
		go func() {
			for {
				logf("https server stopped: %v", a.serveTLS(":443", h))
				time.Sleep(time.Second)
			}
		}()
	}
	for {
		logf("web server stopped: %v", a.serve(":80", h))
		time.Sleep(time.Second)
	}
}
