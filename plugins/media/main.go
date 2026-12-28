// The DLNA plugin: prepares the settings, then hands over to dms (github.com/anacrolix/dms)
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
	host.Status("ok", "TVs at home will see the name %s", name)
	const p = "/app/bin/dms"
	// only home IPs, the same as TinyNAS's firewall
	args := []string{p, "-path", "/shares", "-friendlyName", name, "-http", ":1338", "-noTranscode", "-noProbe", "-ignoreHidden", "-ignoreUnreadable",
		"-fFprobeCachePath", "/data/ffprobe-cache", "-allowedIps", "10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16,127.0.0.0/8"}
	log.Fatal(syscall.Exec(p, args, os.Environ()))
}
