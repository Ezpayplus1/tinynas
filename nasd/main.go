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

var testInit string // เฉพาะอิมเมจของชุดทดสอบ (build.sh testwifi)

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
	os.WriteFile("/proc/sys/net/ipv4/conf/all/ignore_routes_with_linkdown", []byte("1"), 0644) // ถอดสายแล้วออกทาง Wi-Fi ต่อได้ทันที
	os.WriteFile("/proc/sys/kernel/io_uring_disabled", []byte("2"), 0644)                      // ไม่มีใครใช้ และเป็นทางเจาะเคอร์เนลที่พบบ่อย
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
	if os.Args[0] == thumbArg0 {
		thumbMain()
	}
	if os.Args[0] == shellArg0 {
		shellMain()
	}
	if len(os.Args) == 2 && os.Args[1] == "host" {
		hostMain()
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "check" {
		hostCheck()
		return
	}
	if os.Getpid() != 1 {
		fmt.Println("TinyNAS", version, "ต้องรันเป็น PID 1 ของอิมเมจ หรือผ่านบริการ tinynas บน Linux")
		os.Exit(1)
	}
	if os.Args[0] == hostArg0 {
		hosted = readHost()
		nasID = hosted.ID
	}
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(32 << 20)
	syscall.Umask(0027)
	os.Setenv("PATH", "/bin")
	cmdline := ""
	if hosted != nil {
		if err := enterHost(hosted); err != nil {
			logf("starting: %v", err)
			os.Exit(1)
		}
		hosted.hostVPN = hostHasTailscale()
	} else {
		mountSystem()
		if testInit != "" {
			logf("test setup: %v", exec.Command(testInit).Run())
		}
		cmdline = sysStr("/proc/cmdline")
	}

	a := newApp()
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
	if err := installFirewall(fwSet{}); err != nil { // ไม่มีไฟร์วอลล์ = ไม่เปิดบริการ
		a.setFatal("เปิดไฟร์วอลล์ไม่ได้: " + err.Error())
		a.blocked = true
	}
	if hosted == nil {
		watchPowerButton(func() { a.shutdown(syscall.LINUX_REBOOT_CMD_POWER_OFF) })
	}
	go func() { // คำสั่ง reboot และ poweroff ใน terminal ส่งสัญญาณมาที่ PID 1
		c := make(chan os.Signal, 1)
		if hosted != nil { // poweroff ใน terminal ไม่ปิดเครื่องของคนอื่น คำสั่งหยุดมาจากตัวเปิดเท่านั้น
			signal.Notify(c, syscall.SIGTERM, hostStop)
		} else {
			signal.Notify(c, syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGUSR2)
		}
		if <-c == syscall.SIGTERM {
			a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART)
		}
		a.shutdown(syscall.LINUX_REBOOT_CMD_POWER_OFF)
	}()
	if hosted != nil { // IP กับเวลาเป็นเรื่องของเครื่อง
		logf("version %s on Linux %s, web port %d", version, unameRelease(), hosted.HTTP)
		go a.hostCare()
	} else {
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
	}
	retry := time.Second
	if hosted != nil {
		retry = 5 * time.Second
	}
	if !a.blocked && !installer {
		go a.boot()
		go a.care()
		go a.heartbeat.run(a)
		go a.release.run(a)
		if hosted == nil {
			go a.ups.run(a)
		}
		go a.keepCert()
		go a.keepPublic()
		go func() {
			for {
				logf("https server stopped: %v", a.serveTLS(httpsPort(), h))
				time.Sleep(retry)
			}
		}()
	}
	for {
		logf("web server stopped: %v", a.serve(httpPort(), h))
		time.Sleep(retry)
	}
}
