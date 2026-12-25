// ปลั๊กอินซิงก์: ตั้งค่า Syncthing ให้เข้ากับ TinyNAS แล้วส่งต่อให้มันทำงาน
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

// option แก้ค่าเดียวใน <options> ของ config.xml โดยไม่แตะสิ่งที่ผู้ใช้ตั้งในหน้า Syncthing
func option(xml, name, value string) string {
	re := regexp.MustCompile(`<` + name + `>[^<]*</` + name + `>`)
	next := "<" + name + ">" + value + "</" + name + ">"
	if re.MatchString(xml) {
		return re.ReplaceAllLiteralString(xml, next)
	}
	return strings.Replace(xml, "</options>", next+"</options>", 1)
}

// notice คือคำเตือนให้ตั้งรหัสของหน้า Syncthing ซึ่งไม่จำเป็น เพราะ TinyNAS ให้เฉพาะผู้ดูแลเข้าอยู่แล้ว
const notice = "<unackedNotificationID>authenticationUserAndPassword</unackedNotificationID>"

var folderRe = regexp.MustCompile(`(<defaults>\s*<folder [^>]*?path=")([^"]*)(")`)

// folderDefault ให้โฟลเดอร์ใหม่เริ่มในแชร์ ค่าเดิมของ Syncthing จะไปอยู่ในที่เก็บของปลั๊กอิน
// ซึ่งเปิดผ่าน SMB ไม่ได้และหายเมื่อลบปลั๊กอิน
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
		x = option(x, "urAccepted", "-1") // ไม่ส่งสถิติการใช้งาน เปิดเองได้ในหน้า Syncthing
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
	host.Status("ok", "โฟลเดอร์ที่ซิงก์ต้องอยู่ใน %s", strings.Join(paths, " หรือ "))
	os.Remove(os.Getenv("TINYNAS_SOCKET"))
	env := append(os.Environ(), "STGUIADDRESS=unix://"+os.Getenv("TINYNAS_SOCKET"), "STNOBROWSER=1", "STNOUPGRADE=1")
	log.Fatal(syscall.Exec(bin, []string{bin, "serve", "--home=/data", "--no-port-probing"}, env))
}
