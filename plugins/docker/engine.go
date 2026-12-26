package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"tinynas-plugins/host"
)

// ใน TinyNAS OS โปรแกรมนี้เป็น PID 1 ของกล่อง: เตรียมของที่ dockerd ต้องมี เปิด dockerd กับหน้าเว็บ แล้วเก็บโปรเซสที่จบแล้ว

const (
	cgroup    = "/sys/fs/cgroup"
	sock      = "/run/docker.sock"
	stopLimit = 25 * time.Second // nasd รอ 30 วินาที
)

func daemonConfig(c host.Config) map[string]any {
	d := map[string]any{
		"data-root": "/data/docker", "exec-root": "/run/docker", "pidfile": "/run/docker.pid", "hosts": []string{"unix://" + sock}, "group": "nas",
		// nasd ทำ NAT และคุมพอร์ตเอง docker-proxy จึงเป็นทางเดียวที่พอร์ตเปิดออกมา
		"iptables": false, "ip6tables": false, "ip-forward": false, "ip-masq": false, "userland-proxy": true, "userland-proxy-path": "/app/bin/docker-proxy",
		"log-driver": "local", "log-opts": map[string]string{"max-size": "5m", "max-file": "2"}, "log-level": "warn", "shutdown-timeout": 15,
	}
	if m := c.Settings["mirror"]; m != "" {
		d["registry-mirrors"] = []string{m}
	}
	return d
}

// zoneFile สร้างไฟล์แบบ /etc/localtime ให้คอนเทนเนอร์ที่ขอใช้ไฟล์นี้ เป็นเวลาคงที่ตามตอนเปิดเครื่อง
func zoneFile(l *time.Location, now time.Time) []byte {
	name, off := now.In(l).Zone()
	head := func(v byte) []byte { return append([]byte{'T', 'Z', 'i', 'f', v}, make([]byte, 15)...) }
	body := func(b []byte) []byte {
		for _, n := range []uint32{0, 0, 0, 0, 1, uint32(len(name) + 1)} { // จำนวนของแต่ละส่วน มีแค่เขตเวลาเดียว
			b = binary.BigEndian.AppendUint32(b, n)
		}
		b = append(binary.BigEndian.AppendUint32(b, uint32(int32(off))), 0, 0)
		return append(append(b, name...), 0)
	}
	sign, o := "-", off
	if off < 0 {
		sign, o = "+", -off
	}
	posix := fmt.Sprintf("\n<%s>%s%d:%02d\n", strings.Trim(name, "<>"), sign, o/3600, o%3600/60)
	return append(append(body(head('2')), body(head('2'))...), posix...)
}

// leaf ย้ายตัวเองลงกิ่งย่อย เคอร์เนลแบ่งทรัพยากรให้กิ่งลูกได้เมื่อกิ่งแม่ไม่มีโปรเซสเท่านั้น
func leaf() error {
	if err := os.MkdirAll(cgroup+"/init", 0755); err != nil {
		return err
	}
	if err := os.WriteFile(cgroup+"/init/cgroup.procs", []byte("0"), 0644); err != nil {
		return err
	}
	b, err := os.ReadFile(cgroup + "/cgroup.controllers")
	if err != nil {
		return err
	}
	var on string
	for _, c := range strings.Fields(string(b)) {
		on += " +" + c
	}
	return os.WriteFile(cgroup+"/cgroup.subtree_control", []byte(on), 0644)
}

func engine(c host.Config) {
	loc, err := time.LoadLocation(c.Settings["tz"])
	if err != nil {
		log.Fatalf("ไม่รู้จักเขตเวลา “%s”", c.Settings["tz"])
	}
	if err := leaf(); err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(os.Setenv("PATH", "/app/bin:/sbin"), os.Mkdir("/sbin", 0755), os.Symlink("/app/bin/docker", "/sbin/iptables")); err != nil { // ดู dns.go
		log.Fatal(err)
	}
	conf, _ := json.Marshal(daemonConfig(c))
	for p, b := range map[string][]byte{"/run/daemon.json": conf, "/etc/localtime": zoneFile(loc, time.Now()), "/etc/timezone": []byte(loc.String() + "\n")} {
		if err := os.WriteFile(p, b, 0644); err != nil {
			log.Fatal(err)
		}
	}
	// รากอยู่ในแรม โฟลเดอร์ที่ compose อ้างผิดที่จึงต้องสร้างไม่ได้ แทนที่จะเก็บข้อมูลไว้ในที่ที่หายเมื่อรีบูต
	if err := syscall.Mount("", "/", "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY|syscall.MS_NOSUID, ""); err != nil {
		log.Fatal(err)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	start := func(uid uint32, argv ...string) int {
		pid, err := syscall.ForkExec(argv[0], argv, &syscall.ProcAttr{Dir: "/", Env: os.Environ(), Files: []uintptr{0, 1, 2},
			Sys: &syscall.SysProcAttr{Setsid: true, Credential: &syscall.Credential{Uid: uid, Gid: uid}}})
		if err != nil {
			log.Fatal(argv[0], ": ", err)
		}
		return pid
	}
	dockerd := start(0, "/app/bin/dockerd", "--config-file=/run/daemon.json")
	ui := start(uint32(c.Docker.UID), "/app/bin/docker", "ui")

	type exit struct{ pid, code int }
	gone := make(chan exit)
	go func() {
		for { // รับทุกตัวที่จบ รวมถึงโปรเซสกำพร้าของคอนเทนเนอร์
			var st syscall.WaitStatus
			pid, err := syscall.Wait4(-1, &st, 0, nil)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				return
			}
			if pid == dockerd || pid == ui {
				gone <- exit{pid, st.ExitStatus()}
			}
		}
	}()
	var limit <-chan time.Time
	for {
		select {
		case <-stop:
			stop, limit = nil, time.After(stopLimit)
			syscall.Kill(ui, syscall.SIGTERM)
			syscall.Kill(dockerd, syscall.SIGTERM) // ปิดคอนเทนเนอร์ให้เรียบร้อยก่อนจบ
		case <-limit:
			log.Fatal("Docker ปิดไม่ทันเวลา")
		case e := <-gone:
			if stop != nil {
				name := "Docker"
				if e.pid == ui {
					name = "หน้าเว็บ"
				}
				log.Fatalf("%sหยุดทำงานเอง (%d) ดูสาเหตุในบันทึก", name, e.code)
			}
			if e.pid == dockerd {
				os.Exit(0)
			}
		}
	}
}
