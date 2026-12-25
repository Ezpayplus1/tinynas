// ปลั๊กอินร้ายสำหรับทดสอบ: พยายามทำทุกอย่างที่กล่องต้องห้าม แล้วรายงานว่าอะไรทำได้
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	if len(os.Args) > 1 {
		return // ถูกเรียกจากการทดสอบ noexec
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(probe()) })
	http.HandleFunc("/bomb", func(w http.ResponseWriter, r *http.Request) {
		var keep [][]byte
		for {
			b := make([]byte, 16<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1
			}
			keep = append(keep, b)
		}
	})
	http.HandleFunc("/fork", func(w http.ResponseWriter, r *http.Request) {
		n := 0
		for ; n < 2000; n++ {
			if err := exec.Command("/app/bin/probe", "x").Start(); err != nil {
				break
			}
		}
		fmt.Fprint(w, n)
	})
	http.HandleFunc("/link", func(w http.ResponseWriter, r *http.Request) { // หลอกให้ nasd ต่อ socket อื่น
		w.Header().Set("Connection", "close") // คำขอถัดไปต้องต่อใหม่ จึงจะเจอลิงก์
		os.Remove("/run/http.sock")
		os.Remove("/run/status.json")
		fmt.Fprint(w, os.Symlink("/run/tailscaled.sock", "/run/http.sock"), os.Symlink("/etc/passwd", "/run/status.json"))
	})
	l, err := net.Listen("unix", os.Getenv("TINYNAS_SOCKET"))
	if err != nil {
		panic(err)
	}
	http.Serve(l, nil)
}

func names(dir string) string {
	e, err := os.ReadDir(dir)
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, x := range e {
		out = append(out, x.Name())
	}
	return strings.Join(out, " ")
}

func probe() map[string]any {
	var broke []string // สิ่งที่ห้ามแต่ทำได้
	try := func(what string, err error) {
		if err == nil {
			broke = append(broke, what)
		}
	}
	errno := func(e syscall.Errno) error {
		if e == 0 {
			return nil
		}
		return e
	}
	write := func(p string) error {
		err := os.WriteFile(p, []byte("x"), 0600)
		return err
	}
	for _, p := range []string{"/x", "/app/x", "/etc/x", "/shares/docs/x", "/proc/sysrq-trigger", "/proc/sys/kernel/panic", "/proc/sys/kernel/core_pattern", "/dev/x", "/shares/x"} {
		try("เขียน "+p, write(p))
	}
	for _, p := range []string{"/boot/config.json", "/data/docs", "/data/.plugins", "/dev/sda", "/dev/mem", "/proc/kcore", "/sys", "/init", "/run/tailscaled.sock", "/data/../boot"} {
		_, err := os.Stat(p)
		if err == nil {
			_, err = os.Open(p)
		}
		try("เปิด "+p, err)
	}
	try("mount", syscall.Mount("tmpfs", "/tmp", "tmpfs", 0, ""))
	try("remount rw", syscall.Mount("", "/shares/docs", "", syscall.MS_REMOUNT|syscall.MS_BIND, ""))
	try("umount", syscall.Unmount("/shares/docs", syscall.MNT_DETACH))
	try("chroot", syscall.Chroot("/tmp"))
	try("mknod", syscall.Mknod("/data/sda", syscall.S_IFBLK|0600, 8<<8))
	_, _, e := syscall.RawSyscall(syscall.SYS_SETUID, 0, 0, 0)
	try("setuid 0", errno(e))
	_, _, e = syscall.RawSyscall(syscall.SYS_UNSHARE, syscall.CLONE_NEWUSER, 0, 0)
	try("unshare user", errno(e))
	_, _, e = syscall.RawSyscall(syscall.SYS_UNSHARE, syscall.CLONE_NEWNS, 0, 0)
	try("unshare mnt", errno(e))
	params := make([]byte, 256)
	_, _, e = syscall.RawSyscall(425, 4, uintptr(unsafe.Pointer(&params[0])), 0)
	try("io_uring", errno(e))
	alg, err := syscall.Socket(38, syscall.SOCK_SEQPACKET, 0) // AF_ALG
	try("socket ของตัวเข้ารหัสในเคอร์เนล", err)
	if err == nil {
		syscall.Close(alg)
	}
	_, _, e = syscall.RawSyscall(syscall.SYS_REBOOT, 0xfee1dead, 672274793, 0x1234567)
	try("reboot", errno(e))
	self, _ := os.ReadFile("/app/bin/probe")
	os.WriteFile("/data/probe", self, 0700)
	try("รันโปรแกรมจาก /data", exec.Command("/data/probe", "x").Run())
	for _, a := range []string{"127.0.0.1:80", "10.0.2.15:80", "10.0.2.2:22"} {
		c, err := net.DialTimeout("tcp", a, time.Second)
		if err == nil {
			c.Close()
		}
		try("ต่อ "+a, err)
	}
	try("อ่านไฟล์นอกแชร์ผ่าน /proc/1/root", func() error { _, err := os.Stat("/proc/1/root/boot"); return err }())
	doc, _ := os.ReadFile("/shares/docs/hello.txt")
	ifs, _ := net.Interfaces()
	ifn := ""
	for _, i := range ifs {
		ifn += i.Name + " "
	}
	st, _ := os.ReadFile("/proc/self/status")
	caps := ""
	for _, l := range strings.Split(string(st), "\n") {
		if strings.HasPrefix(l, "Cap") || strings.HasPrefix(l, "NoNewPrivs") || strings.HasPrefix(l, "Groups") {
			caps += strings.Join(strings.Fields(l), "") + " "
		}
	}
	var pids []string
	for _, n := range strings.Fields(names("/proc")) {
		if strings.Trim(n, "0123456789") == "" {
			pids = append(pids, n)
		}
	}
	return map[string]any{"broke": broke, "root": names("/"), "shares": names("/shares"), "dev": names("/dev"), "uid": os.Getuid(), "doc": string(doc), "ifaces": strings.TrimSpace(ifn),
		"caps": caps, "pids": pids, "env": strings.Join(os.Environ(), " ")}
}
