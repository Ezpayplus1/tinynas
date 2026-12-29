// The WebDAV plugin: lets photo backup apps and file managers use the shares. TinyNAS checks the password before requests get here
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/webdav"

	"tinynas-plugins/host"
)

//go:embed plugin.json
var manifest []byte

func handler(s shares) http.Handler {
	dav := &webdav.Handler{FileSystem: s, LockSystem: webdav.NewMemLS(), Logger: func(r *http.Request, err error) {
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrExist) && !errors.Is(err, webdav.ErrLocked) {
			log.Printf("%s: %v", r.Method, err)
		}
		if q := reqOf(r.Context()); q.settle != nil {
			if err := q.settle(err != nil); err != nil {
				log.Printf("%s: %v", r.Method, err)
			}
		}
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, allowed := host.User(r)
		if name == "" {
			http.Error(w, host.Tr(host.Lang(r), "No user"), http.StatusForbidden)
			return
		}
		q := &request{readonly: readOnly(r)}
		q.shares = slices.Concat(allowed, q.readonly)
		share, _, _ := strings.Cut(strings.Trim(path.Clean("/"+r.URL.Path), "/"), "/")
		switch r.Method {
		case "PUT", "DELETE", "MKCOL", "MOVE", "LOCK", "PROPPATCH": // the file layer refuses too, but the library would answer 404 or 405, which programs misunderstand
			if slices.Contains(q.readonly, share) {
				http.Error(w, host.Tr(host.Lang(r), "You can only view this share"), http.StatusForbidden)
				return
			}
		}
		switch r.Method {
		case "PROPFIND":
			// going through the whole disk in one request takes unlimited memory. Normal programs ask one level at a time anyway
			switch strings.ToLower(r.Header.Get("Depth")) {
			case "":
				r.Header.Set("Depth", "1")
			case "infinity":
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`<?xml version="1.0"?><D:error xmlns:D="DAV:"><D:propfind-finite-depth/></D:error>`))
				return
			}
		case "GET", "HEAD":
			if fi, err := s.Stat(context.WithValue(r.Context(), reqKey{}, q), r.URL.Path); err == nil && fi.IsDir() {
				http.Error(w, host.Tr(host.Lang(r), "This address is for programs that support WebDAV. To open files in a browser, use the TinyNAS page"), http.StatusOK)
				return
			}
			w.Header().Set("Content-Security-Policy", "sandbox") // HTML files in a share must not run scripts as the user
		case "PUT":
			if r.Header.Get("Content-Range") != "" { // if it were accepted like that, only one part of the file would remain
				http.Error(w, host.Tr(host.Lang(r), "Files can't be sent in parts"), http.StatusBadRequest)
				return
			}
			q.body = &checkedBody{ReadCloser: r.Body, done: r.Body == http.NoBody}
			r.Body = q.body
			if n, err := strconv.ParseInt(r.Header.Get("X-OC-Mtime"), 10, 64); err == nil && n > 0 {
				q.mtime = time.Unix(n, 0) // the photo's real date, sent by many photo backup apps
				w.Header().Set("X-OC-Mtime", "accepted")
			}
		}
		ctx := context.WithValue(r.Context(), reqKey{}, q)
		if u, err := url.Parse(r.Header.Get("Destination")); err == nil && (r.Method == "MOVE" || r.Method == "COPY") {
			if code := s.checkMove(ctx, r.Method == "MOVE", r.URL.Path, u.Path); code != 0 {
				http.Error(w, http.StatusText(code), code)
				return
			}
		}
		dav.ServeHTTP(w, r.WithContext(ctx))
	})
}

// readOnly are the shares that can only be viewed. TinyNAS before 0.10 doesn't send this header
func readOnly(r *http.Request) (names []string) {
	if s, err := url.QueryUnescape(r.Header.Get("X-Tinynas-Readonly")); err == nil {
		json.Unmarshal([]byte(s), &names)
	}
	return names
}

func main() {
	c := host.Load()
	host.Translations(manifest)
	s := shares{}
	for _, x := range c.Shares {
		root, err := os.OpenRoot(x.Path)
		if err != nil {
			log.Fatal(err)
		}
		s[x.Name] = root
	}
	host.Status("ok", "%d share(s) ready. Sign in with your NAS user name and password", len(s))
	if err := host.Serve(handler(s)); err != nil {
		log.Fatal(err)
	}
}
