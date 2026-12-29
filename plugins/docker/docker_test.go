package main

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tinynas-plugins/host"
)

func TestFormCompose(t *testing.T) {
	var f form
	json.Unmarshal([]byte(`{"id":"jelly","image":"jellyfin/jellyfin:latest","ports":[{"out":8096,"in":8096,"proto":"tcp"}],
	 "folders":[{"path":"config","in":"/config"},{"share":"หนัง ใหม่","path":"ไทย","in":"/media","ro":true}],"env":[{"key":"PASS","value":"a\"b: $HOME #x\n${PUID}"}]}`), &f)
	got, err := f.compose([]string{"หนัง ใหม่"})
	if err != nil {
		t.Fatal(err)
	}
	want := `services:
  jelly:
    image: "jellyfin/jellyfin:latest"
    restart: unless-stopped
    environment:
      TZ: "${TZ}"
      PUID: "${PUID}"
      PGID: "${PGID}"
      PASS: "a\"b: $$HOME #x\n$${PUID}"
    ports:
      - "8096:8096/tcp"
    volumes:
      - type: bind
        source: "./config"
        target: "/config"
        bind: {create_host_path: true}
      - type: bind
        source: "${SHARES}/หนัง ใหม่/ไทย"
        target: "/media"
        bind: {create_host_path: true}
        read_only: true
`
	if got != want {
		t.Errorf("got\n%s", got)
	}
	f.Host, f.Owner = true, true
	got, _ = f.compose([]string{"หนัง ใหม่"})
	if !strings.Contains(got, "network_mode: host") || strings.Contains(got, "    ports:") || !strings.Contains(got, `tinynas.ports: "8096/tcp"`) || !strings.Contains(got, `user: "${PUID}:${PGID}"`) {
		t.Errorf("network host gave\n%s", got)
	}
	for what, bad := range map[string]string{
		"app name":                       `{"id":"../x","image":"a"}`,
		"image":                          `{"id":"x","image":"a\nprivileged: true"}`,
		"port":                           `{"id":"x","image":"a","ports":[{"out":0,"in":80,"proto":"tcp"}]}`,
		"port type":                      `{"id":"x","image":"a","ports":[{"out":1,"in":80,"proto":"tcp\""}]}`,
		"out of the app folder":          `{"id":"x","image":"a","folders":[{"path":"../../etc","in":"/x"}]}`,
		"out of the share":               `{"id":"x","image":"a","folders":[{"share":"docs","path":"../photos","in":"/x"}]}`,
		"a share it wasn't given":        `{"id":"x","image":"a","folders":[{"share":"photos","in":"/x"}]}`,
		"app folder without a name":      `{"id":"x","image":"a","folders":[{"path":"","in":"/x"}]}`,
		"destination not absolute":       `{"id":"x","image":"a","folders":[{"path":"c","in":"x"}]}`,
		"over the root":                  `{"id":"x","image":"a","folders":[{"path":"c","in":"/x/.."}]}`,
		"variable name":                  `{"id":"x","image":"a","env":[{"key":"A: b","value":""}]}`,
		"a variable that is already set": `{"id":"x","image":"a","env":[{"key":"TZ","value":""}]}`,
	} {
		var f form
		if err := json.Unmarshal([]byte(bad), &f); err != nil {
			t.Fatal(what, err)
		}
		if got, err := f.compose([]string{"docs"}); err == nil {
			t.Errorf("%s: must be refused, got\n%s", what, got)
		}
	}
}

func TestCheckFolders(t *testing.T) {
	try := func(src string) error {
		var p project
		b, _ := json.Marshal(map[string]any{"services": map[string]any{"a": map[string]any{"volumes": []map[string]string{{"type": "bind", "source": src, "target": "/x"}, {"type": "volume", "source": "db"}}}}})
		json.Unmarshal(b, &p)
		return checkFolders(p, "/data/apps/a", "/shares", []string{"docs"})
	}
	for _, ok := range []string{"/data/apps/a", "/data/apps/a/config", "/shares/docs", "/shares/docs/x", "/run/docker.sock", "/var/run/docker.sock", "/dev/dri", "/etc/localtime"} {
		if err := try(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"/opt/a", "/data/apps/ab", "/data/apps/b", "/data/docker", "/shares", "/shares/photos", "/shares/docs/../photos", "/etc", "/", "/deva"} {
		if try(bad) == nil {
			t.Errorf("%s: must be refused", bad)
		}
	}
}

func TestDemux(t *testing.T) {
	frame := func(kind byte, s string) string {
		return string([]byte{kind, 0, 0, 0, 0, 0, byte(len(s) >> 8), byte(len(s))}) + s
	}
	for in, want := range map[string]string{
		frame(1, "one\n") + frame(2, "two\n"): "one\ntwo\n",
		"tty without headers\n":               "tty without headers\n",
		"":                                    "",
		frame(1, "ข")[:10]:                    "?",
	} {
		if got := demux(strings.NewReader(in), 1000); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
	if got := demux(strings.NewReader(frame(1, strings.Repeat("ก", 100)+"end")), 24); !strings.HasSuffix(got, "end") {
		t.Errorf("must keep the end, got %q", got)
	}
}

func TestZoneFile(t *testing.T) {
	for _, z := range []string{"Asia/Bangkok", "UTC", "America/New_York", "Asia/Kolkata"} {
		l, _ := time.LoadLocation(z)
		now := time.Now()
		got, err := time.LoadLocationFromTZData("x", zoneFile(l, now))
		if err != nil {
			t.Fatal(z, err)
		}
		_, a := now.In(l).Zone()
		if _, b := now.In(got).Zone(); a != b {
			t.Errorf("%s: differs from UTC by %d, got %d", z, a, b)
		}
	}
}

func TestHelperImage(t *testing.T) {
	tag, r := helperImage([]byte("The program"))
	again, _ := helperImage([]byte("The program"))
	if tag != again || !strings.HasPrefix(tag, "tinynas-helper:") {
		t.Error(tag, again)
	}
	var names []string
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"layer.tar", "config.json", "manifest.json"}) {
		t.Error(names)
	}
}

// fake is a fake dockerd and a fake compose
func fake(t *testing.T, own bool, list string) *server {
	dir := t.TempDir()
	l, err := net.Listen("unix", dir+"/d.sock")
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.ReplaceAll(list, "APPS", dir+"/apps"))
	})
	m.HandleFunc("GET /containers/h/json", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Config":{"ExposedPorts":{"8123/tcp":{},"5353/udp":{}}}}`)
	})
	m.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"Version":"29"}`) })
	m.HandleFunc("GET /volumes", func(w http.ResponseWriter, r *http.Request) {
		out := `{"Volumes":[]}`
		if strings.Contains(r.URL.Query().Get("filters"), "=down\"") {
			out = `{"Volumes":[{"Name":"down_db"}]}`
		}
		io.WriteString(w, out)
	})
	m.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) })
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f, _ := os.OpenFile(dir+"/changes", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		fmt.Fprintln(f, r.Method, r.URL.Path)
		f.Close()
	})
	srv := &http.Server{Handler: m}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	tool := dir + "/compose"
	os.WriteFile(tool, []byte("#!/bin/sh\nfor f; do case $f in */compose.yaml) p=$f;; esac; done\nread -r l < $p\ncase \"$l\" in bad*) echo 'line 1: broken' >&2; exit 1;; outside*) echo '{\"services\":{\"a\":{\"volumes\":[{\"type\":\"bind\",\"source\":\"/opt/x\"}]}}}';; *) echo '{\"services\":{\"a\":{}}}';; esac\n"), 0755)
	os.Mkdir(dir+"/apps", 0755)
	c := host.Config{Settings: map[string]string{"tz": "Asia/Bangkok"}, Docker: &host.Docker{Own: own, Shares: "/shares", UID: 1000}}
	return &server{apps: apps{conf: c, dir: dir + "/apps", tool: tool, d: newAPI(dir + "/d.sock"), jobs: map[string]*job{}}, exposed: map[string][]string{}}
}

func TestSaveKeepsWorkingFile(t *testing.T) {
	s, ctx := fake(t, true, `[{"Id":"1","Labels":{"com.docker.compose.project":"taken"}}]`), context.Background()
	read := func(id, f string) string { b, _ := os.ReadFile(filepath.Join(s.dir, id, f)); return string(b) }
	if err := s.save(ctx, "web", "good\r\n", "A=1", true); err != nil || read("web", "compose.yaml") != "good\n" {
		t.Fatal(err, read("web", "compose.yaml"))
	}
	for _, bad := range []string{"bad", "outside", "", strings.Repeat("x", 300<<10)} {
		if err := s.save(ctx, "web", bad, "A=2", false); err == nil {
			t.Errorf("must refuse %.10q", bad)
		}
		if read("web", "compose.yaml") != "good\n" || read("web", ".env") != "A=1" {
			t.Fatalf("the old files must all be there after saving %.10q", bad)
		}
		if s.save(ctx, "new", bad, "", true) == nil || exists(s.dir+"/new") {
			t.Errorf("a new app that can't be used must not leave a folder %.10q", bad)
		}
	}
	if s.save(ctx, "web", "good", "", true) == nil || s.save(ctx, "taken", "good", "", true) == nil || s.save(ctx, "down", "good", "", true) == nil || s.save(ctx, "none", "good", "", false) == nil || s.save(ctx, "../x", "good", "", true) == nil {
		t.Error("a name in use, a name Docker already has, and a missing app must be refused")
	}
	s.conf.Docker.Own = false
	if err := s.save(ctx, "web", "outside", "", false); err != nil {
		t.Errorf("on Linux folders of the machine may be used: %v", err)
	}
}

func TestStateAndPorts(t *testing.T) {
	s, ctx := fake(t, true, `[{"Id":"a","Names":["/web-a-1"],"State":"running","Labels":{"com.docker.compose.project":"web","com.docker.compose.service":"a","com.docker.compose.project.working_dir":"APPS/web"},
	  "Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8096,"Type":"tcp"},{"IP":"::","PrivatePort":80,"PublicPort":8096,"Type":"tcp"},{"IP":"127.0.0.1","PrivatePort":1,"PublicPort":9000,"Type":"tcp"},{"PrivatePort":5,"Type":"tcp"}]},
	 {"Id":"h","Names":["/other"],"State":"running","HostConfig":{"NetworkMode":"host"},"Labels":{"tinynas.ports":"9999, 53/udp"}},
	 {"Id":"x","Names":["/web-x-1"],"State":"restarting","Labels":{"com.docker.compose.project":"web","com.docker.compose.project.working_dir":"/home/me/web"}}]`), context.Background()
	os.Mkdir(s.dir+"/web", 0755)
	os.Mkdir(s.dir+"/idle", 0755)
	st := s.state(ctx)
	if !st.Ready || len(st.Apps) != 2 || st.Apps[0].State != "new" || st.Apps[1].State != "running" || !slices.Equal(st.Apps[1].Links, []int{8096}) || len(st.Others) != 2 {
		t.Errorf("got %+v", st)
	}
	level, text, ports := s.report(ctx)
	if want := []string{"53/udp", "5353/udp", "8096/tcp", "8123/tcp", "9999/tcp"}; !slices.Equal(ports, want) {
		t.Errorf("got %v", ports)
	}
	if level != "warn" || !strings.Contains(text, "web-x-1") {
		t.Error(level, text)
	}
}

func TestRemoveLeavesOtherProjects(t *testing.T) {
	const own = `{"Id":"mine","Labels":{"com.docker.compose.project":"down","com.docker.compose.project.working_dir":"APPS/down"}}`
	for list, want := range map[string]string{
		`[` + own + `]`: "POST /containers/mine/stop\nDELETE /containers/mine\nDELETE /volumes/down_db\n",
		`[` + own + `,{"Id":"theirs","Labels":{"com.docker.compose.project":"down","com.docker.compose.project.working_dir":"/home/me/down"}}]`: "POST /containers/mine/stop\nDELETE /containers/mine\n",
	} {
		s := fake(t, false, list)
		os.Mkdir(s.dir+"/down", 0755)
		if err := s.remove(context.Background(), "down"); err != nil || exists(s.dir+"/down") {
			t.Error(err)
		}
		if b, _ := os.ReadFile(filepath.Dir(s.dir) + "/changes"); string(b) != want {
			t.Errorf("did:\n%swant:\n%s", b, want)
		}
	}
}

func TestOtherSitesCannotCommand(t *testing.T) {
	h := fake(t, true, `[]`).handler()
	for origin, want := range map[string]int{"": 400, "http://nas:8200": 400, "http://nas:8081": 403, "http://evil.example": 403} { // 400 = it got through to the command itself
		r := httptest.NewRequest("POST", "http://nas:8200/api/act", strings.NewReader(`{"id":"x","do":"start"}`))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != want {
			t.Errorf("%q: got %d", origin, w.Code)
		}
	}
}
