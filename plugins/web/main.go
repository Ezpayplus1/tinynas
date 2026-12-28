// The web hosting plugin: serves files from one share, read-only, without any outgoing network
package main

import (
	_ "embed"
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

//go:embed plugin.json
var manifest []byte

const welcome = `<!doctype html><html lang="{{lang}}"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>TinyNAS</title>
<body style="font:18px/1.6 system-ui,sans-serif;max-width:560px;margin:15vh auto;padding:0 20px"><h1>{{t:The website is ready}}</h1><p>{{t:Put a file named index.html in the chosen share, then open this page again}}`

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
	if code != http.StatusOK { // the website's own 404 page
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		if r.Method != http.MethodHead {
			io.Copy(w, f)
		}
		return true
	}
	w.Header().Set("Cache-Control", "no-cache") // may be kept, but must ask first whether it changed
	http.ServeContent(w, r, path.Base(name), fi.ModTime(), f)
	return true
}

func (s site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, host.Tr(host.Lang(r), "Read-only"), http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "."
	}
	hidden := strings.HasPrefix(name, ".") && name != "." || strings.Contains(name, "/.") // such as .git, .env
	if strings.HasPrefix(name, ".well-known/") && !strings.Contains(name, "/.") {
		hidden = false
	}
	fi, err := s.root.Stat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		hidden = true // including links that point outside the share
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
		w.Write(host.Page(r, []byte(welcome)))
		return
	}
	if !s.send(w, r, "404.html", http.StatusNotFound) {
		http.Error(w, host.Tr(host.Lang(r), "Page not found"), http.StatusNotFound)
	}
}

func main() {
	c := host.Load()
	host.Translations(manifest)
	root, err := os.OpenRoot("/share/site")
	if err != nil {
		log.Fatal(err)
	}
	host.Status("ok", "Serving the website from the share %s", c.Settings["site"])
	if err := host.Serve(site{root, c.Bool("spa")}); err != nil {
		log.Fatal(err)
	}
}
