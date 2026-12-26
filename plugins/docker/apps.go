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

// แอปหนึ่งตัวคือหนึ่งโฟลเดอร์ใน apps/ ที่มี compose.yaml กับ .env ข้อมูลที่แอปเก็บใน ./ อยู่ในโฟลเดอร์เดียวกัน

const (
	projectLabel = "com.docker.compose.project"
	serviceLabel = "com.docker.compose.service"
	dirLabel     = "com.docker.compose.project.working_dir"
	portsLabel   = "tinynas.ports" // แอปแบบ network host ใช้บอกพอร์ตที่ให้เปิด
)

var (
	appIDRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,30}$`)
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,100}$`)
	imageRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,300}$`)
)

type apps struct {
	conf  host.Config
	dir   string // จาก dockerd และจากที่นี่เห็นเป็นที่อยู่เดียวกัน
	tool  string // โปรแกรม compose เปลี่ยนได้ตอนทดสอบ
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

// tail เก็บท้ายข้อความที่ compose พิมพ์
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

// plain ตัดหัวที่ compose ใส่มาให้ข้อความอ่านง่ายขึ้น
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

// project คือส่วนของ compose ที่แปลงแล้วที่ต้องตรวจ
type project struct {
	Services map[string]struct {
		Volumes []struct{ Type, Source, Target string }
	} `json:"services"`
}

// okPaths คือของในระบบที่คอนเทนเนอร์ขอใช้ได้ตามปกติ
var okPaths = []string{sock, "/var/run/docker.sock", "/dev", "/etc/localtime", "/etc/timezone", "/proc", "/sys"}

// checkFolders ใช้ใน TinyNAS OS เท่านั้น ที่นั่นนอกจากโฟลเดอร์ของแอปกับแชร์แล้วทุกอย่างอยู่ในแรม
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
					return fmt.Errorf("ปลั๊กอิน Docker ยังไม่ได้รับอนุญาตให้ใช้แชร์ “%s” เลือกแชร์นี้ในการตั้งค่าปลั๊กอินก่อน", share)
				}
				continue
			}
			return fmt.Errorf("%s ใช้โฟลเดอร์ %s ซึ่งไม่มีใน NAS เปลี่ยนเป็น ./ชื่อ เพื่อเก็บไว้กับแอป หรือ ${SHARES}/ชื่อแชร์ เพื่อใช้แชร์", name, v.Source)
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

// check ให้ compose อ่านไฟล์ที่เพิ่งเขียน แล้วตรวจโฟลเดอร์ที่ขอ
func (s *apps) check(ctx context.Context, id string) error {
	var out, bad bytes.Buffer
	c := s.compose(ctx, id, "config", "--format", "json")
	c.Stdout, c.Stderr = &out, &bad
	if err := c.Run(); err != nil {
		if m := plain(bad.String()); m != "" {
			return errors.New("ไฟล์ compose ใช้ไม่ได้: " + m)
		}
		return err
	}
	var p project
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		return err
	}
	if len(p.Services) == 0 {
		return errors.New("ไฟล์ compose ไม่มี services")
	}
	if s.conf.Docker.Own {
		return checkFolders(p, filepath.Join(s.dir, id), s.conf.Docker.Shares, s.shareNames())
	}
	return nil
}

// save เขียนไฟล์แล้วตรวจ ถ้าใช้ไม่ได้จะคืนของเดิม
func (s *apps) save(ctx context.Context, id, compose, env string, create bool) (err error) {
	if !appIDRe.MatchString(id) {
		return errors.New("ชื่อแอปใช้ได้แค่ a-z 0-9 - _ ไม่เกิน 31 ตัว")
	}
	if len(compose) > 256<<10 || len(env) > 64<<10 || strings.TrimSpace(compose) == "" {
		return errors.New("ไฟล์ compose ว่างหรือใหญ่เกินไป")
	}
	s.files.Lock()
	defer s.files.Unlock()
	at := filepath.Join(s.dir, id)
	if create {
		if _, err := os.Lstat(at); err == nil {
			return errors.New("มีแอปชื่อนี้แล้ว")
		}
		l, err := s.d.containers(ctx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(l, func(c container) bool { return c.Labels[projectLabel] == id }) {
			return errors.New("ใน Docker มีโปรเจกต์ชื่อนี้อยู่แล้ว ใช้ชื่ออื่น")
		}
		if err := os.MkdirAll(at, 0755); err != nil {
			return err
		}
	} else if _, err := os.Stat(at + "/compose.yaml"); err != nil {
		return errors.New("ไม่พบแอปนี้")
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

func writeFile(p string, b []byte) error { // .env มักมีรหัสผ่าน
	if err := os.WriteFile(p+".new", b, 0600); err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}

// ---- งานที่ใช้เวลา ----

func (s *apps) start(id, kind string, f func(ctx context.Context, log *tail) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[id]; j != nil && j.Busy {
		return errors.New("แอปนี้มีงานทำอยู่ รอให้เสร็จก่อน")
	}
	j := &job{Kind: kind, Busy: true}
	s.jobs[id] = j
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour) // อิมเมจใหญ่บนเน็ตช้า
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

// explain แปลข้อผิดพลาดที่เจอบ่อย
func explain(l string) string {
	for has, say := range map[string]string{
		"address already in use":      "พอร์ตนี้มีโปรแกรมอื่นใช้อยู่ เปลี่ยนเลขพอร์ตด้านหน้า",
		"port is already allocated":   "พอร์ตนี้มีคอนเทนเนอร์อื่นใช้อยู่ เปลี่ยนเลขพอร์ตด้านหน้า",
		"no such host":                "NAS ต่ออินเทอร์เน็ตไม่ได้ หรือชื่อเซิร์ฟเวอร์ของอิมเมจผิด",
		"pull access denied":          "ไม่พบอิมเมจนี้ หรือเป็นอิมเมจส่วนตัว",
		"manifest unknown":            "ไม่พบอิมเมจรุ่นนี้",
		"toomanyrequests":             "Docker Hub จำกัดจำนวนครั้ง รอสักพักแล้วลองใหม่",
		"no space left on device":     "พื้นที่ใน NAS เต็ม",
		"no matching manifest for":    "อิมเมจนี้ไม่มีแบบ x86-64",
		"read-only file system":       "แอปขอสร้างโฟลเดอร์นอก NAS ใช้ ./ชื่อ หรือ ${SHARES}/ชื่อแชร์",
		"Client.Timeout exceeded":     "ต่อเซิร์ฟเวอร์ของอิมเมจไม่ทันเวลา ลองใหม่อีกครั้ง",
		"error gathering device info": "NAS ไม่มีอุปกรณ์ที่แอปนี้ขอใช้",
	} {
		if strings.Contains(l, has) {
			return say + " (" + l + ")"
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
		return errors.New("ไม่พบแอปนี้")
	}
	if _, err := os.Stat(filepath.Join(s.dir, id)); err != nil {
		return errors.New("ไม่พบแอปนี้")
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
			return s.d.call(ctx, "POST", "/images/prune?"+filters("dangling", "true"), nil, nil) // รุ่นเก่าที่ไม่มีใครใช้แล้ว
		})
	case "remove":
		return s.start(id, do, func(ctx context.Context, log *tail) error { return s.remove(ctx, id) })
	}
	return errors.New("ไม่รู้จักคำสั่ง")
}

// remove ลบผ่าน API โดยตรง ไฟล์ compose ที่เสียแล้วจึงยังลบได้
func (s *apps) remove(ctx context.Context, id string) error {
	mine, at := filters("label", projectLabel+"="+id), filepath.Join(s.dir, id)
	var l []container
	if err := s.d.call(ctx, "GET", "/containers/json?all=1&"+mine, nil, &l); err != nil {
		return err
	}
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
	if err := errors.Join(s.d.call(ctx, "GET", "/networks?"+mine, nil, &nets), s.d.call(ctx, "GET", "/volumes?"+mine, nil, &vols)); err != nil {
		return err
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
	if os.RemoveAll(at); exists(at) { // มีไฟล์ที่คอนเทนเนอร์สร้างด้วย root
		return s.d.helper(ctx, s.dir, "rm", id)
	}
	return nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// ---- แบบฟอร์ม ----

type form struct {
	ID    string `json:"id"`
	Image string `json:"image"`
	Host  bool   `json:"host"`  // ใช้เครือข่ายของ NAS ตรง ๆ
	Owner bool   `json:"owner"` // รันเป็นเจ้าของไฟล์ในแชร์
	Ports []struct {
		Out   int    `json:"out"`
		In    int    `json:"in"`
		Proto string `json:"proto"`
	} `json:"ports"`
	Folders []struct {
		Share string `json:"share"` // ว่าง = เก็บไว้กับแอป
		Path  string `json:"path"`
		In    string `json:"in"`
		RO    bool   `json:"ro"`
	} `json:"folders"`
	Env []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"env"`
}

// quote ทำให้ข้อความเป็นค่าเดียวใน YAML เสมอ และไม่ให้ compose แปล $ ในค่าที่ผู้ใช้พิมพ์
func quote(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(strings.ReplaceAll(s, "$", "$$"))
	return strings.TrimSpace(b.String())
}

func (f form) compose(shares []string) (string, error) {
	if !appIDRe.MatchString(f.ID) {
		return "", errors.New("ชื่อแอปใช้ได้แค่ a-z 0-9 - _ ไม่เกิน 31 ตัว")
	}
	if !imageRe.MatchString(f.Image) {
		return "", errors.New("ชื่ออิมเมจไม่ถูกต้อง ตัวอย่าง: jellyfin/jellyfin:latest")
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
			return "", fmt.Errorf("ชื่อตัวแปร “%s” ใช้ไม่ได้", e.Key)
		}
		if slices.Contains([]string{"TZ", "PUID", "PGID"}, e.Key) {
			return "", fmt.Errorf("ตัวแปร %s ใส่ให้อยู่แล้ว", e.Key)
		}
		w("      %s: %s", e.Key, quote(e.Value))
	}
	var ports, direct []string
	for _, p := range f.Ports {
		if f.Host {
			p.Out = p.In
		}
		if p.Out < 1 || p.Out > 65535 || p.In < 1 || p.In > 65535 || p.Proto != "tcp" && p.Proto != "udp" {
			return "", errors.New("เลขพอร์ตต้องอยู่ระหว่าง 1-65535")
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
				return "", errors.New("ที่อยู่ในแอปต้องขึ้นต้นด้วย / เช่น /config")
			}
			sub := strings.Trim(v.Path, "/")
			if sub != "" && !filepath.IsLocal(sub) || strings.ContainsAny(v.Path+v.In, "\x00\n") {
				return "", fmt.Errorf("ชื่อโฟลเดอร์ “%s” ใช้ไม่ได้", v.Path)
			}
			src := quote("./" + sub)
			if v.Share != "" {
				if !slices.Contains(shares, v.Share) {
					return "", fmt.Errorf("ปลั๊กอิน Docker ยังไม่ได้รับอนุญาตให้ใช้แชร์ “%s”", v.Share)
				}
				src = `"${SHARES}` + quote("/" + path.Join(v.Share, sub))[1:]
			} else if sub == "" {
				return "", errors.New("ใส่ชื่อโฟลเดอร์ที่เก็บไว้กับแอปด้วย เช่น config")
			}
			w("      - type: bind\n        source: %s\n        target: %s\n        bind: {create_host_path: true}", src, quote(path.Clean(v.In)))
			if v.RO {
				w("        read_only: true")
			}
		}
	}
	return b.String(), nil
}
