// ปลั๊กอินโฮสต์เว็บ: ส่งไฟล์จากแชร์เดียว อ่านอย่างเดียว ไม่มีเครือข่ายขาออก
package main

import (
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"strings"

	"tinynas-plugins/host"
)

const welcome = `<!doctype html><html lang="th"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>TinyNAS</title>
<body style="font:18px/1.6 system-ui,sans-serif;max-width:560px;margin:15vh auto;padding:0 20px"><h1>เว็บพร้อมแล้ว</h1><p>วางไฟล์ <code>index.html</code> ลงในแชร์ที่เลือกไว้ แล้วเปิดหน้านี้ใหม่`

type site struct {
	root *os.Root
	spa  bool
}

func (s site) send(w http.ResponseWriter, r *http.Request, name string, code int) bool {
	fi, err := s.root.Stat(name)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := s.root.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	if code != http.StatusOK { // หน้า 404 ของเว็บเอง
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		if r.Method != http.MethodHead {
			io.Copy(w, f)
		}
		return true
	}
	w.Header().Set("Cache-Control", "no-cache") // เก็บไว้ได้ แต่ต้องถามก่อนว่าเปลี่ยนหรือยัง
	http.ServeContent(w, r, path.Base(name), fi.ModTime(), f)
	return true
}

func (s site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "อ่านได้อย่างเดียว", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "."
	}
	hidden := strings.HasPrefix(name, ".") && name != "." || strings.Contains(name, "/.") // เช่น .git, .env
	if strings.HasPrefix(name, ".well-known/") && !strings.Contains(name, "/.") {
		hidden = false
	}
	fi, err := s.root.Stat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		hidden = true // รวมลิงก์ที่ชี้ออกนอกแชร์
	}
	if !hidden && err == nil {
		if fi.IsDir() {
			if !strings.HasSuffix(r.URL.Path, "/") {
				u := *r.URL
				u.Path, u.RawPath = "/"+name+"/", ""
				http.Redirect(w, r, u.RequestURI(), http.StatusFound)
				return
			}
			if s.send(w, r, path.Join(name, "index.html"), http.StatusOK) {
				return
			}
		} else if strings.HasSuffix(r.URL.Path, "/") {
			err = fs.ErrNotExist
		} else if s.send(w, r, name, http.StatusOK) {
			return
		}
	}
	if !hidden && s.spa && path.Ext(name) == "" && s.send(w, r, "index.html", http.StatusOK) {
		return
	}
	if name == "." {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, welcome)
		return
	}
	if !s.send(w, r, "404.html", http.StatusNotFound) {
		http.Error(w, "ไม่พบหน้านี้", http.StatusNotFound)
	}
}

func main() {
	c := host.Load()
	root, err := os.OpenRoot("/share/site")
	if err != nil {
		log.Fatal(err)
	}
	host.Status("ok", "เปิดเว็บจากแชร์ %s", c.Settings["site"])
	if err := host.Serve(site{root, c.Bool("spa")}); err != nil {
		log.Fatal(err)
	}
}
