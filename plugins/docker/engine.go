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

// In TinyNAS OS this program is PID 1 of the box: it prepares what dockerd needs, starts dockerd and the web page, and collects processes that ended

const (
	cgroup    = "/sys/fs/cgroup"
	sock      = "/run/docker.sock"
	stopLimit = 25 * time.Second // nasd waits 30 seconds
)

func daemonConfig(c host.Config) map[string]any {
	d := map[string]any{
		"data-root": "/data/docker", "exec-root": "/run/docker", "pidfile": "/run/docker.pid", "hosts": []string{"unix://" + sock}, "group": "nas",
		// nasd does NAT and controls the ports itself, so docker-proxy is the only way a port opens
		"iptables": false, "ip6tables": false, "ip-forward": false, "ip-masq": false, "userland-proxy": true, "userland-proxy-path": "/app/bin/docker-proxy",
		"log-driver": "local", "log-opts": map[string]string{"max-size": "5m", "max-file": "2"}, "log-level": "warn", "shutdown-timeout": 15,
	}
	if m := c.Settings["mirror"]; m != "" {
		d["registry-mirrors"] = []string{m}
	}
	return d
}

// zoneFile makes a file like /etc/localtime for containers that ask for it, with the fixed offset at startup
func zoneFile(l *time.Location, now time.Time) []byte {
	name, off := now.In(l).Zone()
	head := func(v byte) []byte { return append([]byte{'T', 'Z', 'i', 'f', v}, make([]byte, 15)...) }
	body := func(b []byte) []byte {
		for _, n := range []uint32{0, 0, 0, 0, 1, uint32(len(name) + 1)} { // number of each part. There is only one time zone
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

// leaf moves itself into a sub-branch. The kernel can only divide resources among children when the parent has no processes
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
		log.Fatalf("Unknown time zone “%s”", c.Settings["tz"])
	}
	if err := leaf(); err != nil {
		log.Fatal(err)
	}
	if err := errors.Join(os.Setenv("PATH", "/app/bin:/sbin"), os.Mkdir("/sbin", 0755), os.Symlink("/app/bin/docker", "/sbin/iptables")); err != nil { // see dns.go
		log.Fatal(err)
	}
	conf, _ := json.Marshal(daemonConfig(c))
	for p, b := range map[string][]byte{"/run/daemon.json": conf, "/etc/localtime": zoneFile(loc, time.Now()), "/etc/timezone": []byte(loc.String() + "\n")} {
		if err := os.WriteFile(p, b, 0644); err != nil {
			log.Fatal(err)
		}
	}
	// The root is in memory, so folders compose asks for in the wrong place must fail, instead of keeping data where it is lost at a reboot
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
		for { // collects everything that ended, including orphaned processes of containers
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
			syscall.Kill(dockerd, syscall.SIGTERM) // close the containers properly before ending
		case <-limit:
			log.Fatal("Docker didn't stop in time")
		case e := <-gone:
			if stop != nil {
				name := "Docker"
				if e.pid == ui {
					name = "The web page"
				}
				log.Fatalf("%s stopped by itself (%d). See the log for the cause", name, e.code)
			}
			if e.pid == dockerd {
				os.Exit(0)
			}
		}
	}
}
