package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tinynas-plugins/host"
)

// One app is one folder in apps/ with compose.yaml and .env. Data the app keeps in ./ is in the same folder

const (
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
	dirLabel     = "com.docker.compose.project.working_dir"
	portsLabel   = "tinynas.ports" // apps with network host use it to say which ports to open
)

var (
	appIDRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,30}$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,100}$`)
	imageRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,300}$`)
)

type apps struct {
	conf  host.Config
	dir   string // the same path from dockerd and from here
	tool  string // the compose program can be changed in tests
	d     *engineAPI
	mu    sync.Mutex
	jobs  map[string]*job
	files sync.Mutex
}

type job struct {
	Kind string `json:"kind"`
	Busy bool   `json:"busy"`
	Err  string `json:"error"`
	log  tail
}

// tail keeps the end of what compose prints
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.b = append(t.b, p...); len(t.b) > 64<<10 {
		t.b = slices.Clone(t.b[len(t.b)-32<<10:])
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.ToValidUTF8(string(t.b), "?")
}

func (t *tail) lastLine() string {
	l := strings.Split(strings.TrimSpace(t.String()), "\n")
	return strings.TrimSpace(l[len(l)-1])
}

// ---- compose ----

func (s *apps) env() []string {
	id := strconv.Itoa(s.conf.Docker.UID)
	return []string{"PATH=/app/bin", "HOME=/data/home", "TMPDIR=/tmp", "DOCKER_HOST=unix://" + sock, "COMPOSE_ANSI=never", "COMPOSE_PROGRESS=plain", "COMPOSE_MENU=false",
		"PUID=" + id, "PGID=" + id, "TZ=" + s.conf.Settings["tz"], "SHARES=" + s.conf.Docker.Shares}
}

func (s *apps) compose(ctx context.Context, id string, args ...string) *exec.Cmd {
	at := filepath.Join(s.dir, id)
	c := exec.CommandContext(ctx, s.tool, append([]string{"-p", id, "--project-directory", at, "-f", at + "/compose.yaml"}, args...)...)
	c.Env, c.Dir = s.env(), at
	return c
}

// plain cuts the prefix compose adds, so messages are easier to read
func plain(s string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.Contains(l, "level=warning") {
			out = append(out, l)
		}
	}
	s = strings.Join(out, "\n")
	if utf8.RuneCountInString(s) > 1500 {
		s = string([]rune(s)[:1500]) + "…"
	}
	return s
}

// project is the part of the converted compose file that has to be checked
type project struct {
	Services map[string]struct {
		Volumes []struct{ Type, Source, Target string }
	} `json:"services"`
}

// okPaths are things of the system that containers may normally ask for
var okPaths = []string{sock, "/var/run/docker.sock", "/dev", "/etc/localtime", "/etc/timezone", "/proc", "/sys"}

// checkFolders is only used in TinyNAS OS. There everything except the app's folder and the shares is in memory
func checkFolders(p project, appDir, sharesDir string, shares []string) error {
	under := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range p.Services {
			if !yield(k) {
				return
			}
		}
	}) {
		for _, v := range p.Services[name].Volumes {
			src := path.Clean(v.Source)
			if v.Type != "bind" || under(src, appDir) || slices.ContainsFunc(okPaths, func(o string) bool { return under(src, o) }) {
				continue
			}
			if rest, ok := strings.CutPrefix(src, sharesDir+"/"); ok {
				share, _, _ := strings.Cut(rest, "/")
				if !slices.Contains(shares, share) {
					return fmt.Errorf("The Docker plugin is not allowed to use the share “%s” yet. Choose this share in the plugin's settings first", share)
				}
				continue
			}
			return fmt.Errorf("%s uses the folder %s, which isn't in the NAS. Change it to ./name to keep it with the app, or ${SHARES}/share-name to use a share", name, v.Source)
		}
	}
	return nil
}

func (s *apps) shareNames() []string {
	out := []string{}
	for _, x := range s.conf.Shares {
		out = append(out, x.Name)
	}
	return out
}

// check lets compose read the file just written, then checks the folders it asks for
func (s *apps) check(ctx context.Context, id string) error {
	var out, bad bytes.Buffer
	c := s.compose(ctx, id, "config", "--format", "json")
	c.Stdout, c.Stderr = &out, &bad
	if err := c.Run(); err != nil {
		if m := plain(bad.String()); m != "" {
			return errors.New("The compose file can't be used: " + m)
		}
		return err
	}
	var p project
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		return err
	}
	if len(p.Services) == 0 {
		return errors.New("The compose file has no services")
	}
	if s.conf.Docker.Own {
		return checkFolders(p, filepath.Join(s.dir, id), s.conf.Docker.Shares, s.shareNames())
	}
	return nil
}

// save writes the files and checks them. If they can't be used the old ones come back
func (s *apps) save(ctx context.Context, id, compose, env string, create bool) (err error) {
	if !appIDRe.MatchString(id) {
		return errors.New("App names can only use a-z 0-9 - _ and up to 31 characters")
	}
	if len(compose) > 256<<10 || len(env) > 64<<10 || strings.TrimSpace(compose) == "" {
		return errors.New("The compose file is empty or too large")
	}
	s.files.Lock()
	defer s.files.Unlock()
	at := filepath.Join(s.dir, id)
	if create {
		if _, err := os.Lstat(at); err == nil {
			return errors.New("An app with this name already exists")
		}
		l, err := s.d.containers(ctx)
		if err != nil {
			return err
		}
		var vols struct{ Volumes []struct{ Name string } } // a project that is down only leaves these. Deleting the app would delete them
		if err := s.d.call(ctx, "GET", "/volumes?"+filters("label", projectLabel+"="+id), nil, &vols); err != nil {
			return err
		}
		if len(vols.Volumes) > 0 || slices.ContainsFunc(l, func(c container) bool { return c.Labels[projectLabel] == id }) {
			return errors.New("Docker already has a project with this name. Use another name")
		}
		if err := os.MkdirAll(at, 0755); err != nil {
			return err
		}
	} else if _, err := os.Stat(at + "/compose.yaml"); err != nil {
		return errors.New("This app can't be found")
	}
	files := map[string]string{at + "/compose.yaml": strings.ReplaceAll(compose, "\r\n", "\n"), at + "/.env": strings.ReplaceAll(env, "\r\n", "\n")}
	old := map[string][]byte{}
	for p := range files {
		old[p], _ = os.ReadFile(p)
	}
	defer func() {
		if err == nil {
			return
		}
		if create {
			os.RemoveAll(at)
			return
		}
		for p, b := range old {
			writeFile(p, b)
		}
	}()
	for p, b := range files {
		if err := writeFile(p, []byte(b)); err != nil {
			return err
		}
	}
	return s.check(ctx, id)
}

func writeFile(p string, b []byte) error { // .env often holds passwords
	if err := os.WriteFile(p+".new", b, 0600); err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}

// ---- jobs that take time ----

func (s *apps) start(id, kind string, f func(ctx context.Context, log *tail) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[id]; j != nil && j.Busy {
		return errors.New("This app is busy. Wait for it to finish first")
	}
	j := &job{Kind: kind, Busy: true}
	s.jobs[id] = j
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour) // big images on a slow connection
		defer cancel()
		err := f(ctx, &j.log)
		s.mu.Lock()
		defer s.mu.Unlock()
		if j.Busy = false; err != nil {
			j.Err = err.Error()
		} else if kind == "remove" {
			delete(s.jobs, id)
		}
	}()
	return nil
}

func (s *apps) run(ctx context.Context, log *tail, id string, args ...string) error {
	c := s.compose(ctx, id, args...)
	c.Stdout, c.Stderr = log, log
	if err := c.Run(); err != nil {
		if l := log.lastLine(); l != "" {
			return errors.New(explain(l))
		}
		return err
	}
	return nil
}

// explain puts common errors in plain words
func explain(l string) string {
	for has, say := range map[string]string{
		"address already in use":      "Another program is using this port. Change the first port number",
		"port is already allocated":   "Another container is using this port. Change the first port number",
		"no such host":                "The NAS can't reach the internet, or the image's server name is wrong",
		"pull access denied":          "This image can't be found, or it is private",
		"manifest unknown":            "This version of the image can't be found",
		"toomanyrequests":             "Docker Hub limits the number of downloads. Wait a while and try again",
		"no space left on device":     "The NAS is full",
		"no matching manifest for":    "This image has no x86-64 version",
		"read-only file system":       "The app wants to create a folder outside the NAS. Use ./name or ${SHARES}/share-name",
		"Client.Timeout exceeded":     "The image's server took too long to answer. Try again",
		"error gathering device info": "The NAS doesn't have the device this app asks for",
	} {
		if strings.Contains(l, has) {
			return say + "\n(" + l + ")"
		}
	}
	return l
}

func (s *apps) up(ctx context.Context, log *tail, id string) error {
	if err := s.check(ctx, id); err != nil {
		return err
	}
	return s.run(ctx, log, id, "up", "-d", "--remove-orphans")
}

func (s *apps) act(id, do string) error {
	if !appIDRe.MatchString(id) {
		return errors.New("This app can't be found")
	}
	if _, err := os.Stat(filepath.Join(s.dir, id)); err != nil {
		return errors.New("This app can't be found")
	}
	switch do {
	case "start":
		return s.start(id, do, func(ctx context.Context, log *tail) error { return s.up(ctx, log, id) })
	case "stop", "restart":
		return s.start(id, do, func(ctx context.Context, log *tail) error { return s.run(ctx, log, id, do) })
	case "update":
		return s.start(id, do, func(ctx context.Context, log *tail) error {
			if err := s.run(ctx, log, id, "pull", "--ignore-buildable"); err != nil {
				return err
			}
			if err := s.up(ctx, log, id); err != nil || !s.conf.Docker.Own {
				return err
			}
			return s.d.call(ctx, "POST", "/images/prune?"+filters("dangling", "true"), nil, nil) // old ones nobody uses any more
		})
	case "remove":
		return s.start(id, do, func(ctx context.Context, log *tail) error { return s.remove(ctx, id) })
	}
	return errors.New("Unknown command")
}

// remove deletes directly through the API, so an app with a broken compose file can still be deleted
func (s *apps) remove(ctx context.Context, id string) error {
	mine, at := filters("label", projectLabel+"="+id), filepath.Join(s.dir, id)
	var l []container
	if err := s.d.call(ctx, "GET", "/containers/json?all=1&"+mine, nil, &l); err != nil {
		return err
	}
	all := len(l)
	l = slices.DeleteFunc(l, func(c container) bool { return c.Labels[dirLabel] != at })
	shared := len(l) < all // someone started another project with this name outside this page
	var wg sync.WaitGroup
	for _, c := range l {
		wg.Go(func() { s.d.call(ctx, "POST", "/containers/"+c.ID+"/stop?t=10", nil, nil) })
	}
	wg.Wait()
	for _, c := range l {
		if err := s.d.call(ctx, "DELETE", "/containers/"+c.ID+"?force=1&v=1", nil, nil); err != nil {
			return err
		}
	}
	var nets []struct{ Id string }
	var vols struct{ Volumes []struct{ Name string } }
	if !shared {
		if err := errors.Join(s.d.call(ctx, "GET", "/networks?"+mine, nil, &nets), s.d.call(ctx, "GET", "/volumes?"+mine, nil, &vols)); err != nil {
			return err
		}
	}
	for _, n := range nets {
		if err := s.d.call(ctx, "DELETE", "/networks/"+n.Id, nil, nil); err != nil {
			return err
		}
	}
	for _, v := range vols.Volumes {
		if err := s.d.call(ctx, "DELETE", "/volumes/"+url.PathEscape(v.Name), nil, nil); err != nil {
			return err
		}
	}
	s.files.Lock()
	defer s.files.Unlock()
	if os.RemoveAll(at); exists(at) { // there are files a container made as root
		return s.d.helper(ctx, s.dir, "rm", id)
	}
	return nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// ---- the form ----

type form struct {
	ID    string `json:"id"`
	Image string `json:"image"`
	Host  bool   `json:"host"`  // uses the NAS network directly
	Owner bool   `json:"owner"` // runs as the owner of the files in shares
	Ports []struct {
		Out   int    `json:"out"`
		In    int    `json:"in"`
		Proto string `json:"proto"`
	} `json:"ports"`
	Folders []struct {
		Share string `json:"share"` // empty = kept with the app
		Path  string `json:"path"`
		In    string `json:"in"`
		RO    bool   `json:"ro"`
	} `json:"folders"`
	Env []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"env"`
}

// quote always makes text a single YAML value, and keeps compose from replacing $ in what the user typed
func quote(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(strings.ReplaceAll(s, "$", "$$"))
	return strings.TrimSpace(b.String())
}

func (f form) compose(shares []string) (string, error) {
	if !appIDRe.MatchString(f.ID) {
		return "", errors.New("App names can only use a-z 0-9 - _ and up to 31 characters")
	}
	if !imageRe.MatchString(f.Image) {
		return "", errors.New("Invalid image name. Example: jellyfin/jellyfin:latest")
	}
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("services:\n  %s:\n    image: %s\n    restart: unless-stopped", f.ID, quote(f.Image))
	if f.Host {
		w("    network_mode: host")
	}
	if f.Owner {
		w(`    user: "${PUID}:${PGID}"`)
	}
	w("    environment:\n      TZ: \"${TZ}\"\n      PUID: \"${PUID}\"\n      PGID: \"${PGID}\"")
	for _, e := range f.Env {
		if !envKeyRe.MatchString(e.Key) || strings.ContainsAny(e.Value, "\x00") {
			return "", fmt.Errorf("The variable name “%s” can't be used", e.Key)
		}
		if slices.Contains([]string{"TZ", "PUID", "PGID"}, e.Key) {
			return "", fmt.Errorf("The variable %s is already set for you", e.Key)
		}
		w("      %s: %s", e.Key, quote(e.Value))
	}
	var ports, direct []string
	for _, p := range f.Ports {
		if f.Host {
			p.Out = p.In
		}
		if p.Out < 1 || p.Out > 65535 || p.In < 1 || p.In > 65535 || p.Proto != "tcp" && p.Proto != "udp" {
			return "", errors.New("Port numbers must be between 1 and 65535")
		}
		ports = append(ports, fmt.Sprintf("      - \"%d:%d/%s\"", p.Out, p.In, p.Proto))
		direct = append(direct, fmt.Sprintf("%d/%s", p.In, p.Proto))
	}
	if len(ports) > 0 && f.Host {
		w("    labels:\n      %s: %s", portsLabel, quote(strings.Join(direct, " ")))
	} else if len(ports) > 0 {
		w("    ports:\n%s", strings.Join(ports, "\n"))
	}
	if len(f.Folders) > 0 {
		w("    volumes:")
		for _, v := range f.Folders {
			if !path.IsAbs(v.In) || path.Clean(v.In) == "/" {
				return "", errors.New("The path in the app must start with /, such as /config")
			}
			sub := strings.Trim(v.Path, "/")
			if sub != "" && !filepath.IsLocal(sub) || strings.ContainsAny(v.Path+v.In, "\x00\n") {
				return "", fmt.Errorf("The folder name “%s” can't be used", v.Path)
			}
			src := quote("./" + sub)
			if v.Share != "" {
				if !slices.Contains(shares, v.Share) {
					return "", fmt.Errorf("The Docker plugin is not allowed to use the share “%s” yet", v.Share)
				}
				src = `"${SHARES}` + quote("/" + path.Join(v.Share, sub))[1:]
			} else if sub == "" {
				return "", errors.New("Enter a name for the folder kept with the app, such as config")
			}
			w("      - type: bind\n        source: %s\n        target: %s\n        bind: {create_host_path: true}", src, quote(path.Clean(v.In)))
			if v.RO {
				w("        read_only: true")
			}
		}
	}
	return b.String(), nil
}
