// The sync plugin: sets up Syncthing to fit TinyNAS, then lets it run
package main

import (
	"errors"
	"html"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"tinynas-plugins/host"
)

const (
	bin  = "/app/bin/syncthing"
	conf = "/data/config.xml"
)

// option changes one value in <options> of config.xml without touching what the user set in the Syncthing page
func option(xml, name, value string) string {
	re := regexp.MustCompile(`<` + name + `>[^<]*</` + name + `>`)
	next := "<" + name + ">" + value + "</" + name + ">"
	if re.MatchString(xml) {
		return re.ReplaceAllLiteralString(xml, next)
	}
	return strings.Replace(xml, "</options>", next+"</options>", 1)
}

// notice is Syncthing's advice to set a password for its page. It isn't needed, because TinyNAS only lets the admin in
const notice = "<unackedNotificationID>authenticationUserAndPassword</unackedNotificationID>"

var folderRe = regexp.MustCompile(`(<defaults>\s*<folder [^>]*?path=")([^"]*)(")`)

// folderDefault makes new folders start in a share. Syncthing's own default would put them in the plugin's storage,
// which can't be opened over SMB and is gone when the plugin is deleted
func folderDefault(x string, shares []host.Share) string {
	m := folderRe.FindStringSubmatchIndex(x)
	if m == nil || len(shares) == 0 {
		return x
	}
	for _, s := range shares {
		if p := html.UnescapeString(x[m[4]:m[5]]); p == s.Path || strings.HasPrefix(p, s.Path+"/") {
			return x
		}
	}
	return x[:m[4]] + html.EscapeString(shares[0].Path) + x[m[5]:]
}

func main() {
	c := host.Load()
	first := false
	if _, err := os.Stat(conf); errors.Is(err, fs.ErrNotExist) {
		first = true
		if out, err := exec.Command(bin, "generate", "--home=/data", "--no-port-probing").CombinedOutput(); err != nil {
			log.Fatalf("%s: %v", out, err)
		}
	}
	b, err := os.ReadFile(conf)
	if err != nil {
		log.Fatal(err)
	}
	x := string(b)
	x = option(x, "startBrowser", "false")
	x = option(x, "crashReportingEnabled", "false")
	x = strings.Replace(x, notice, "", 1)
	x = folderDefault(x, c.Shares)
	if first {
		x = option(x, "urAccepted", "-1") // no usage statistics. They can be turned on in the Syncthing page
	}
	public := strconv.FormatBool(!c.Bool("private"))
	for _, n := range []string{"globalAnnounceEnabled", "relaysEnabled", "natEnabled"} {
		x = option(x, n, public)
	}
	if err := os.WriteFile(conf+".new", []byte(x), 0600); err != nil {
		log.Fatal(err)
	}
	if err := os.Rename(conf+".new", conf); err != nil {
		log.Fatal(err)
	}
	var paths []string
	for _, s := range c.Shares {
		paths = append(paths, s.Path)
	}
	host.Status("ok", "Folders to sync must be inside %s", strings.Join(paths, ", "))
	os.Remove(os.Getenv("TINYNAS_SOCKET"))
	env := append(os.Environ(), "STGUIADDRESS=unix://"+os.Getenv("TINYNAS_SOCKET"), "STNOBROWSER=1", "STNOUPGRADE=1")
	log.Fatal(syscall.Exec(bin, []string{bin, "serve", "--home=/data", "--no-port-probing"}, env))
}
