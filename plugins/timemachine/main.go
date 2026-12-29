// The Time Machine plugin: prepares Samba's smbd, which runs without root on port 10445, and announces it to Macs at home.
// TinyNAS's normal SMB (ksmbd on port 445) doesn't have the extensions Time Machine needs yet, so it is separate here
package main

import (
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/md4"

	"tinynas-plugins/host"
)

const (
	port  = 10445
	share = "TimeMachine"
	user  = "nas"
	disk  = "/data/backups"
	conf  = "/run/smb.conf"
)

const smbConf = `[global]
 server role = standalone server
 server string = %s
 smb ports = %d
 passdb backend = smbpasswd:/run/private/smbpasswd
 private dir = /run/private
 state directory = /data/samba
 cache directory = /data/samba
 lock directory = /run/lock
 pid directory = /run/lock
 ncalrpc dir = /run/lock/ncalrpc
 log level = 0
 log file = /run/samba.log
 max log size = 200
 enable core files = no
 max smbd processes = 24
 disable netbios = yes
 disable spoolss = yes
 load printers = no
 server min protocol = SMB3_00
 server signing = mandatory
 map to guest = never
 guest account = %s
 restrict anonymous = 2
 unix extensions = no
 wide links = no
 deadtime = 60
 vfs objects = catia fruit streams_xattr
 ea support = yes
 store dos attributes = yes
 fruit:aapl = yes
 fruit:model = TimeCapsule8,119
 fruit:metadata = stream
 fruit:veto_appledouble = no
 fruit:nfs_aces = no
 fruit:wipe_intentionally_left_blank_rfork = yes
 fruit:delete_empty_adfiles = yes
[%s]
 path = %s
 valid users = %s
 read only = no
 fruit:time machine = yes
 fruit:time machine max size = %dG
`

func ntHash(pw string) string {
	h := md4.New()
	for _, r := range pw {
		if r >= 0x10000 {
			r -= 0x10000
			h.Write([]byte{byte(r >> 10), byte(0xd8 | r>>18), byte(r), byte(0xdc | r>>8&3)})
			continue
		}
		h.Write([]byte{byte(r), byte(r >> 8)})
	}
	return fmt.Sprintf("%X", h.Sum(nil))
}

func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`%\;#="`, r) {
			return -1
		}
		return r
	}, s)
	if s = strings.TrimSpace(s); s == "" {
		return "TinyNAS"
	}
	for len(s) > 60 { // a DNS name can be 63 bytes long
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

func usage() (n int64) {
	filepath.WalkDir(disk, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Sys().(*syscall.Stat_t).Blocks * 512
			}
		}
		return nil
	})
	return
}

func main() {
	c := host.Load()
	pw, name, size := c.Settings["password"], oneLine(c.Settings["name"]), c.Int("size")
	if len([]rune(pw)) < 8 {
		log.Fatal("The password must be at least 8 characters long")
	}
	if size < 50 || size > 100000 { // Samba takes 0 as no limit at all
		log.Fatal("The space limit must be from 50 to 100000 GB")
	}
	for _, d := range []string{disk, "/data/samba", "/run/private", "/run/lock", "/run/lock/ncalrpc"} {
		if err := os.MkdirAll(d, 0700); err != nil {
			log.Fatal(err)
		}
	}
	os.Chmod("/run/lock", 0755)
	os.Chmod("/run/lock/ncalrpc", 0755)
	line := fmt.Sprintf("%s:%d:%s:%s:[U          ]:LCT-%08X:\n", user, os.Getuid(), strings.Repeat("X", 32), ntHash(pw), time.Now().Unix())
	if err := os.WriteFile("/run/private/smbpasswd", []byte(line), 0600); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(conf, fmt.Appendf(nil, smbConf, name, port, user, share, disk, user, size), 0600); err != nil {
		log.Fatal(err)
	}
	smbd := exec.Command("/app/bin/smbd", "--foreground", "--debug-stdout", "--no-process-group", "--configfile="+conf)
	smbd.Stdout, smbd.Stderr = os.Stdout, os.Stderr
	smbd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	if err := smbd.Start(); err != nil {
		log.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- smbd.Wait() }()
	ad := newAnnouncer(name)
	go ad.run()
	go func() {
		for ; ; time.Sleep(10 * time.Minute) {
			host.Status("ok", "On the Mac, choose the disk %s from “%s”. Used %.1f of %d GB", share, name, float64(usage())/1e9, size)
		}
	}()
	select {
	case err := <-done:
		ad.bye()
		log.Fatal("smbd stopped: ", err)
	case <-host.Stop():
		ad.bye()
		smbd.Process.Signal(syscall.SIGTERM)
		<-done
	}
}
