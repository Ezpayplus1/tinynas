// ปลั๊กอิน DLNA: เตรียมค่าแล้วส่งต่อให้ dms (github.com/anacrolix/dms)
package main

import (
	"log"
	"os"
	"syscall"

	"tinynas-plugins/host"
)

func main() {
	c := host.Load()
	name := c.Settings["name"]
	if name == "" {
		name = "TinyNAS"
	}
	host.Status("ok", "ทีวีในบ้านจะเห็นชื่อ %s", name)
	const p = "/app/bin/dms"
	// รับเฉพาะ IP ในบ้าน ซ้ำกับไฟร์วอลล์ของ TinyNAS
	args := []string{p, "-path", "/shares", "-friendlyName", name, "-http", ":1338", "-noTranscode", "-noProbe", "-ignoreHidden", "-ignoreUnreadable",
		"-fFprobeCachePath", "/data/ffprobe-cache", "-allowedIps", "10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16,127.0.0.0/8"}
	log.Fatal(syscall.Exec(p, args, os.Environ()))
}
