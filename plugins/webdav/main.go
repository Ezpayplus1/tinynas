// ปลั๊กอิน WebDAV: ให้แอปสำรองรูปและโปรแกรมจัดการไฟล์ใช้แชร์ได้ TinyNAS ตรวจรหัสให้ก่อนถึงตรงนี้
package main

import (
	"context"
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

func handler(s shares) http.Handler {
	dav := &webdav.Handler{FileSystem: s, LockSystem: webdav.NewMemLS(), Logger: func(r *http.Request, err error) {
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrExist) && !errors.Is(err, webdav.ErrLocked) {
			log.Printf("%s: %v", r.Method, err)
		}
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, allowed := host.User(r)
		if name == "" {
			http.Error(w, "ไม่มีผู้ใช้", http.StatusForbidden)
			return
		}
		q := &request{readonly: readOnly(r)}
		q.shares = slices.Concat(allowed, q.readonly)
		share, _, _ := strings.Cut(strings.Trim(path.Clean("/"+r.URL.Path), "/"), "/")
		switch r.Method {
		case "PUT", "DELETE", "MKCOL", "MOVE", "LOCK", "PROPPATCH": // ชั้นไฟล์ก็ปฏิเสธ แต่ไลบรารีจะตอบ 404 หรือ 405 ซึ่งโปรแกรมเข้าใจผิด
			if slices.Contains(q.readonly, share) {
				http.Error(w, "ดูแชร์นี้ได้อย่างเดียว", http.StatusForbidden)
				return
			}
		}
		switch r.Method {
		case "PROPFIND":
			// ไล่ทั้งดิสก์ในคำขอเดียวกินแรมไม่จำกัด โปรแกรมทั่วไปขอทีละชั้นอยู่แล้ว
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
				http.Error(w, "ที่อยู่นี้ใช้กับโปรแกรมที่รองรับ WebDAV ถ้าต้องการเปิดไฟล์ในเบราว์เซอร์ ให้เปิดหน้า TinyNAS", http.StatusOK)
				return
			}
			w.Header().Set("Content-Security-Policy", "sandbox") // ไฟล์ HTML ในแชร์ต้องไม่รันสคริปต์ในนามผู้ใช้
		case "PUT":
			if r.Header.Get("Content-Range") != "" { // ถ้ารับไปทั้งอย่างนั้น ไฟล์จะเหลือแค่ท่อนเดียว
				http.Error(w, "ส่งไฟล์เป็นท่อนไม่ได้", http.StatusBadRequest)
				return
			}
			q.body = &checkedBody{ReadCloser: r.Body, done: r.Body == http.NoBody}
			r.Body = q.body
			if n, err := strconv.ParseInt(r.Header.Get("X-OC-Mtime"), 10, 64); err == nil && n > 0 {
				q.mtime = time.Unix(n, 0) // วันที่จริงของรูป แอปสำรองรูปหลายตัวส่งมา
				w.Header().Set("X-OC-Mtime", "accepted")
			}
		}
		dav.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reqKey{}, q)))
	})
}

// readOnly คือแชร์ที่ดูได้อย่างเดียว TinyNAS ก่อน 0.10 ไม่ส่งเฮดเดอร์นี้
func readOnly(r *http.Request) (names []string) {
	if s, err := url.QueryUnescape(r.Header.Get("X-Tinynas-Readonly")); err == nil {
		json.Unmarshal([]byte(s), &names)
	}
	return names
}

func main() {
	c := host.Load()
	s := shares{}
	for _, x := range c.Shares {
		root, err := os.OpenRoot(x.Path)
		if err != nil {
			log.Fatal(err)
		}
		s[x.Name] = root
	}
	host.Status("ok", "พร้อมใช้ %d แชร์ เข้าด้วยชื่อผู้ใช้และรหัสของ NAS", len(s))
	if err := host.Serve(handler(s)); err != nil {
		log.Fatal(err)
	}
}
