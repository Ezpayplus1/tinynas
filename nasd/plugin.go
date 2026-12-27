package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// ปลั๊กอิน: โปรแกรมเสริมที่ผู้ดูแลติดตั้งจากไฟล์ .tnp ทุกอย่างอยู่ในพูล ไม่กินแรมและไม่แตะ USB
// การแยกโปรแกรมอยู่ใน plugin_run.go ส่วนหน้าเว็บของปลั๊กอินอยู่ใน plugin_web.go
// วิธีเขียนปลั๊กอินอยู่ใน docs/PLUGINS.md

const (
	pluginDir      = dataDir + "/.plugins" // เป็น subvolume แยก จุดกู้คืนจึงไม่เก็บฐานข้อมูลของปลั๊กอิน
	pluginRunDir   = "/run/plugins"
	pluginAPI      = 1
	pluginMaxSize  = 1 << 30
	pluginMaxFiles = 5000
	manifestName   = "plugin.json"
)

type Manifest struct {
	API         int             `json:"api"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Arch        string          `json:"arch"`
	Description string          `json:"description"`
	License     string          `json:"license"`
	Exec        []string        `json:"exec"` // ตัวแรกเป็นที่อยู่ในแพ็กเกจ
	MemoryMB    int             `json:"memory_mb"`
	Network     bool            `json:"network"` // ต่ออินเทอร์เน็ตและวงแลนได้
	Shares      string          `json:"shares"`  // "" = ไม่ขอ, ro, rw
	Docker      bool            `json:"docker"`  // สั่ง Docker ได้ เท่ากับสิทธิ์ root ดู docker.go
	Web         *PluginWeb      `json:"web"`
	Ports       []PluginPort    `json:"ports"`
	Settings    []PluginSetting `json:"settings"`
}

type PluginWeb struct {
	Port uint16 `json:"port"`
	Auth string `json:"auth"` // none, user, admin
	Open string `json:"open"` // ข้อความบนปุ่ม ว่าง = แสดงแค่ที่อยู่
	// ผู้ดูแลเลือกให้คนนอกเปิดดูได้ ดู funnel.go
	Public bool `json:"public"`
}

type PluginPort struct {
	Port  uint16 `json:"port"`
	Proto string `json:"proto"` // tcp, udp
	VPN   bool   `json:"vpn"`
}

type PluginSetting struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Help     string   `json:"help,omitempty"`
	Type     string   `json:"type"` // text, password, number, bool, select, time, share
	Mode     string   `json:"mode,omitempty"`
	Default  string   `json:"default,omitempty"`
	Options  []Option `json:"options,omitempty"`
	Required bool     `json:"required,omitempty"`
}

type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// pluginState คือสิ่งที่ผู้ดูแลเลือก แยกจากแพ็กเกจเพื่อให้อัปเดตแล้วค่าไม่หาย
type pluginState struct {
	Enabled  bool              `json:"enabled"`
	VPN      bool              `json:"vpn"`
	Public   bool              `json:"public,omitempty"`
	Shares   []string          `json:"shares"`
	Settings map[string]string `json:"settings"`
	Approved []string          `json:"approved"` // สิทธิ์ที่ผู้ดูแลเคยเห็นตอนเปิดใช้
}

var (
	pluginIDRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	settingRe   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	pluginVerRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,30}$`)
	timeRe      = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	pkgPathRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+@-]*(/[A-Za-z0-9_][A-Za-z0-9._+@-]*)*$`)
)

func (m Manifest) check() error {
	bad := func(f string, a ...any) error {
		return fmt.Errorf("ปลั๊กอินไม่ถูกต้อง: "+f, a...)
	}
	text := func(s string, n int) bool {
		return utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && !strings.ContainsFunc(s, func(r rune) bool { return r < 32 && r != '\n' })
	}
	switch {
	case m.API != pluginAPI:
		return fmt.Errorf("ปลั๊กอินนี้ต้องใช้ TinyNAS รุ่นอื่น (api %d เครื่องนี้รองรับ %d)", m.API, pluginAPI)
	case !pluginIDRe.MatchString(m.ID):
		return bad("id")
	case !pluginVerRe.MatchString(m.Version):
		return bad("version")
	case m.Arch != "amd64":
		return bad("ไม่ใช่ของ x86-64")
	case m.Name == "" || !text(m.Name, 40) || !text(m.Description, 500) || !text(m.License, 100):
		return bad("name, description หรือ license")
	case len(m.Exec) == 0 || !pkgPathRe.MatchString(m.Exec[0]) || strings.Contains(strings.Join(m.Exec, ""), "\x00"):
		return bad("exec")
	case m.MemoryMB < 16 || m.MemoryMB > 8192:
		return bad("memory_mb ต้องอยู่ระหว่าง 16-8192")
	case m.Shares != "" && m.Shares != "ro" && m.Shares != "rw":
		return bad("shares")
	case len(m.Ports) > 8 || len(m.Settings) > 40:
		return bad("ขอมากเกินไป")
	case len(m.Ports) > 0 && !m.Network:
		return bad("ports ต้องขอ network ด้วย")
	}
	if m.Docker && (!m.Network || m.Web == nil || m.Web.Auth != "admin") {
		return bad("docker ต้องมีหน้าเว็บสำหรับผู้ดูแลและ network")
	}
	if w := m.Web; w != nil && (w.Port < 1024 || w.Auth != "none" && w.Auth != "user" && w.Auth != "admin" || !text(w.Open, 40)) {
		return bad("web")
	}
	if m.Web != nil && m.Web.Public && !m.canPublic() {
		return bad("web.public ใช้ได้เมื่อ auth เป็น none")
	}
	for _, p := range m.Ports {
		if p.Port < 1024 || p.Proto != "tcp" && p.Proto != "udp" {
			return bad("ports")
		}
	}
	seen := map[string]bool{}
	for _, s := range m.Settings {
		if !settingRe.MatchString(s.Key) || seen[s.Key] || s.Label == "" || !text(s.Label, 80) || !text(s.Help, 500) || len(s.Options) > 50 {
			return bad("settings %q", s.Key)
		}
		seen[s.Key] = true
		switch s.Type {
		case "text", "password", "number", "bool", "time":
		case "select":
			if len(s.Options) == 0 {
				return bad("settings %q ไม่มีตัวเลือก", s.Key)
			}
		case "share":
			if s.Mode != "ro" && s.Mode != "rw" {
				return bad("settings %q ต้องมี mode", s.Key)
			}
		default:
			return bad("settings %q", s.Key)
		}
		if s.Default != "" {
			if _, err := s.clean(s.Default); err != nil {
				return bad("settings %q ค่าเริ่มต้น", s.Key)
			}
		}
	}
	return nil
}

// clean ตรวจค่าเดียวตามชนิด ค่าว่างแปลว่าไม่ได้ตั้ง
func (s PluginSetting) clean(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	ok := utf8.ValidString(v) && len(v) <= 1000 && !strings.ContainsFunc(v, func(r rune) bool { return r < 32 || r == 127 })
	switch s.Type {
	case "number":
		n, err := strconv.Atoi(v)
		ok = err == nil && n >= 0 && n <= 1e9
		v = strconv.Itoa(n)
	case "bool":
		ok = v == "true" || v == "false"
	case "time":
		ok = timeRe.MatchString(v)
	case "select":
		ok = slices.ContainsFunc(s.Options, func(o Option) bool { return o.Value == v })
	}
	if !ok {
		return "", fmt.Errorf("“%s” ไม่ถูกต้อง", s.Label)
	}
	return v, nil
}

// permissions เป็นรหัสที่หน้าเว็บแปลเป็นข้อความ และใช้เทียบว่ารุ่นใหม่ขอเพิ่มหรือไม่
func (m Manifest) permissions() (out []string) {
	if m.Docker {
		out = append(out, "docker")
	}
	if m.Shares != "" {
		out = append(out, "shares:"+m.Shares)
	}
	for _, s := range m.Settings {
		if s.Type == "share" {
			out = append(out, "share:"+s.Key+":"+s.Mode)
		}
	}
	if m.Network {
		out = append(out, "network")
	}
	if m.Web != nil {
		out = append(out, fmt.Sprintf("web:%d:%s", m.Web.Port, m.Web.Auth))
	}
	for _, p := range m.Ports {
		out = append(out, fmt.Sprintf("port:%s/%d:%t", p.Proto, p.Port, p.VPN))
	}
	return
}

func (m Manifest) usesVPN() bool {
	return m.Web != nil || slices.ContainsFunc(m.Ports, func(p PluginPort) bool { return p.VPN })
}

// openPorts คือพอร์ตที่ไฟร์วอลล์ต้องเปิดให้ปลั๊กอินนี้
func (m Manifest) openPorts(vpn bool) (out []fwPort) {
	if m.Web != nil {
		out = append(out, fwPort{6, m.Web.Port, vpn})
	}
	for _, p := range m.Ports {
		proto := byte(6)
		if p.Proto == "udp" {
			proto = 17
		}
		out = append(out, fwPort{proto, p.Port, vpn && p.VPN})
	}
	return
}

// ---- ที่เก็บในพูล ----

type installed struct {
	Manifest
	st  pluginState
	dir string
}

func loadPlugin(dir string) (p installed, err error) {
	p.dir = dir
	if _, err := os.Stat(dir + "/pkg"); errors.Is(err, fs.ErrNotExist) {
		os.Rename(dir+"/pkg.old", dir+"/pkg") // ไฟดับระหว่างสลับรุ่น
	}
	b, err := os.ReadFile(dir + "/pkg/" + manifestName)
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p.Manifest); err != nil {
		return p, err
	}
	if err := p.check(); err != nil {
		return p, err
	}
	if p.ID != filepath.Base(dir) {
		return p, errors.New("id ไม่ตรงกับที่ติดตั้ง")
	}
	if b, err := os.ReadFile(dir + "/state.json"); err == nil {
		err = json.Unmarshal(b, &p.st)
		if err != nil {
			return p, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return p, err
	}
	return p, nil
}

func (p installed) saveState() error {
	b, err := json.MarshalIndent(p.st, "", " ")
	if err != nil {
		return err
	}
	f := p.dir + "/state.json"
	if err := writeSync(f+".new", b); err != nil {
		return err
	}
	return os.Rename(f+".new", f)
}

func listPlugins(root string) (out []installed) {
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if !pluginIDRe.MatchString(e.Name()) || !e.IsDir() {
			continue
		}
		p, err := loadPlugin(filepath.Join(root, e.Name()))
		if err != nil {
			logf("plugin %s: %v", e.Name(), err)
			continue
		}
		out = append(out, p)
	}
	return
}

// unpackPlugin แตกแพ็กเกจลง dst ไฟล์แรกต้องเป็น plugin.json
func unpackPlugin(r io.Reader, dst string) (m Manifest, err error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return m, errors.New("ไม่ใช่ไฟล์ปลั๊กอิน (.tnp)")
	}
	t := tar.NewReader(z)
	var total int64
	for n := 0; ; n++ {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, errors.New("ไฟล์ปลั๊กอินเสียหรือมาไม่ครบ")
		}
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeDir {
			if name != "." && !pkgPathRe.MatchString(name) {
				return m, fmt.Errorf("ชื่อไฟล์ในปลั๊กอินใช้ไม่ได้: %q", h.Name)
			}
			continue
		}
		if h.Typeflag != tar.TypeReg || !pkgPathRe.MatchString(name) || n >= pluginMaxFiles {
			return m, fmt.Errorf("ไฟล์ในปลั๊กอินใช้ไม่ได้: %q", h.Name)
		}
		if total += h.Size; total > pluginMaxSize {
			return m, errors.New("ปลั๊กอินใหญ่เกินไป")
		}
		if m.ID == "" {
			if name != manifestName || h.Size > 64<<10 {
				return m, errors.New("ไม่ใช่ไฟล์ปลั๊กอิน (.tnp)")
			}
			b, err := io.ReadAll(t)
			if err != nil {
				return m, errors.New("ไฟล์ปลั๊กอินเสียหรือมาไม่ครบ")
			}
			if err := json.Unmarshal(b, &m); err != nil {
				return m, errors.New("plugin.json อ่านไม่ได้")
			}
			if err := m.check(); err != nil {
				return m, err
			}
			if err := os.WriteFile(filepath.Join(dst, name), b, 0644); err != nil {
				return m, friendly(err)
			}
			continue
		}
		p := filepath.Join(dst, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return m, friendly(err)
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
		if err != nil {
			return m, friendly(err)
		}
		_, err = io.Copy(f, t)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, gzip.ErrChecksum) {
			return m, errors.New("ไฟล์ปลั๊กอินเสียหรือมาไม่ครบ")
		} else if err != nil {
			return m, friendly(err)
		}
	}
	if _, err := io.Copy(io.Discard, z); err != nil { // อ่านจนจบเพื่อให้ตรวจ checksum
		return m, errors.New("ไฟล์ปลั๊กอินเสียหรือมาไม่ครบ")
	}
	if m.ID == "" {
		return m, errors.New("ไม่ใช่ไฟล์ปลั๊กอิน (.tnp)")
	}
	if fi, err := os.Lstat(filepath.Join(dst, m.Exec[0])); err != nil || !fi.Mode().IsRegular() {
		return m, errors.New("ปลั๊กอินไม่ถูกต้อง: ไม่มีไฟล์ " + m.Exec[0])
	}
	// umask ของระบบตัดสิทธิ์อ่านของคนอื่น แต่ปลั๊กอินรันด้วยผู้ใช้ธรรมดา
	return m, filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(p, 0755)
	})
}

// clash หาพอร์ตที่ชนกับระบบหรือปลั๊กอินอื่น
func (m Manifest) clash(others []installed) error {
	used := map[string]string{fmt.Sprintf("6/%d", httpPort()): "ระบบ", fmt.Sprintf("6/%d", httpsPort()): "ระบบ", "6/445": "ระบบ", "17/68": "ระบบ", "17/41641": "ระบบ"}
	add := func(name string, ports []fwPort) error {
		for _, p := range ports {
			k := fmt.Sprintf("%d/%d", p.Proto, p.Port)
			if who, dup := used[k]; dup {
				return fmt.Errorf("พอร์ต %d ถูกใช้โดย%s อยู่แล้ว", p.Port, who)
			}
			used[k] = " " + name
		}
		return nil
	}
	for _, o := range others {
		if o.ID == m.ID {
			continue
		}
		if o.Docker && m.Docker {
			return fmt.Errorf("มีปลั๊กอินที่ใช้ Docker อยู่แล้ว (%s) ใช้ได้ทีละตัว", o.Name)
		}
		add(o.Name, o.openPorts(false))
	}
	return add(m.Name, m.openPorts(false))
}

// ---- ผู้คุมปลั๊กอินที่ทำงานอยู่ ----

type Plugins struct {
	mu        sync.Mutex
	run       map[string]*pluginProc
	receiving bool
	declared  []fwPort // พอร์ตในแพ็กเกจของตัวที่เปิดอยู่
	opened    fwSet    // ที่ไฟร์วอลล์เปิดอยู่จริง
	stopped   bool
	public    publicSite
}

type pluginProc struct {
	key    string // ค่าที่ใช้เปิด เมื่อเปลี่ยนต้องเปิดใหม่
	name   string
	spec   sandboxSpec
	cancel context.CancelFunc
	done   chan struct{}
	log    tailBuffer
	mu     sync.Mutex
	state  string // starting, running, error
	detail string
	fails  int

	vpn   bool     // สองช่องนี้คุมด้วย Plugins.mu
	ports []string // พอร์ตของคอนเทนเนอร์ที่ปลั๊กอินรายงาน
}

func (p *pluginProc) set(state, detail string) {
	p.mu.Lock()
	p.state, p.detail = state, detail
	p.mu.Unlock()
}

func (p *pluginProc) get() (state, detail string, fails int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, p.detail, p.fails
}

// plan แปลงสิ่งที่ผู้ดูแลเลือกเป็นคำสั่งเปิด ถ้ายังเปิดไม่ได้จะคืนเหตุผล
// แชร์ที่หายไปต้องทำให้ปลั๊กอินหยุด ไม่ใช่เห็นเป็นโฟลเดอร์ว่าง ไม่เช่นนั้นตัวซิงก์หรือสำรองจะคิดว่าไฟล์ถูกลบ
func (p installed) plan(c Config) (s sandboxSpec, problem string) {
	type shareInfo struct {
		Name string `json:"name"`
		Path string `json:"path"`
		Mode string `json:"mode"`
	}
	has := func(n string) bool { return slices.ContainsFunc(c.Shares, func(x Share) bool { return x.Name == n }) }
	s = sandboxSpec{ID: p.ID, Dir: p.dir, Exec: p.Exec, Network: p.Network, MemoryMB: p.MemoryMB}
	shares := []shareInfo{}
	if p.Docker {
		if err := dockerAllowed(); err != nil {
			return s, err.Error()
		}
		if s.Docker = dockerMode(); s.Docker == dockerHost {
			s.Binds = append(s.Binds, sandboxBind{p.dir + "/data", p.dockerInfo().Data, true}) // compose กับ dockerd ต้องเห็นที่อยู่เดียวกัน
		}
	}
	if p.Shares != "" {
		if len(p.st.Shares) == 0 && !p.Docker {
			return s, "ยังไม่ได้เลือกแชร์"
		}
		for _, n := range p.st.Shares {
			if !has(n) {
				return s, "ไม่มีแชร์ “" + n + "” แล้ว เลือกแชร์ใหม่ในการตั้งค่า"
			}
			s.Binds = append(s.Binds, sandboxBind{dataDir + "/" + n, "/shares/" + n, p.Shares == "rw"})
			shares = append(shares, shareInfo{n, "/shares/" + n, p.Shares})
		}
	}
	settings := map[string]string{}
	for _, f := range p.Settings {
		v := p.st.Settings[f.Key]
		if v == "" && f.Required {
			return s, "ยังไม่ได้ตั้ง “" + f.Label + "”"
		}
		if v != "" && f.Type == "share" {
			if !has(v) {
				return s, "ไม่มีแชร์ “" + v + "” แล้ว เลือกแชร์ใหม่ในการตั้งค่า"
			}
			s.Binds = append(s.Binds, sandboxBind{dataDir + "/" + v, "/share/" + f.Key, f.Mode == "rw"})
		}
		settings[f.Key] = v
	}
	conf := map[string]any{"settings": settings, "shares": shares}
	if p.Docker {
		conf["docker"] = p.dockerInfo()
	}
	s.Config, _ = json.Marshal(conf)
	return s, ""
}

// syncPlugins ทำให้สิ่งที่รันอยู่ตรงกับที่ตั้งไว้ เรียกซ้ำได้เสมอ ผู้เรียกต้องถือ a.op
func (a *App) syncPlugins() {
	pl := &a.plugins
	c := a.config()
	_, state, mounted := a.pool.get()
	want := map[string]installed{}
	specs := map[string]sandboxSpec{}
	var ports []fwPort
	public := publicSite{known: mounted}
	if mounted {
		for _, p := range listPlugins(pluginDir) {
			if p.st.Enabled && p.st.Public && p.canPublic() {
				public.id = p.ID
			}
		}
	}
	if mounted && (state == "ok" || state == "rebuilding") {
		for _, p := range listPlugins(pluginDir) {
			if !p.st.Enabled {
				continue
			}
			if s, problem := p.plan(c); problem == "" {
				want[p.ID], specs[p.ID] = p, s
				ports = append(ports, p.openPorts(p.st.VPN)...)
			}
		}
	}
	pl.mu.Lock()
	defer pl.mu.Unlock()
	if pl.stopped || a.blocked {
		return
	}
	if pl.run == nil {
		pl.run = map[string]*pluginProc{}
	}
	key := func(id string) string {
		b, _ := json.Marshal(struct {
			S sandboxSpec
			M Manifest
		}{specs[id], want[id].Manifest})
		return string(b)
	}
	var gone []*pluginProc
	for id, p := range pl.run {
		if _, ok := want[id]; !ok || p.key != key(id) {
			p.cancel()
			gone = append(gone, p)
			delete(pl.run, id)
		}
	}
	for _, p := range gone {
		<-p.done
	}
	for id, p := range pl.run {
		p.vpn = want[id].st.VPN
	}
	pl.declared = ports
	if p, ok := want[public.id]; ok {
		public.h = a.pluginHandler(p, filepath.Join(specs[p.ID].runDir(), "http.sock"))
	}
	pl.public = public
	if err := pl.openPorts(); err != nil { // กฎเดิมยังอยู่ พอร์ตใหม่จึงยังปิด
		logf("plugin firewall: %v", err)
		return
	}
	for id, p := range want {
		if pl.run[id] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		pr := &pluginProc{key: key(id), name: p.Name, spec: specs[id], cancel: cancel, done: make(chan struct{}), state: "starting", log: tailBuffer{max: 32 << 10}, vpn: p.st.VPN}
		pl.run[id] = pr
		if pr.spec.Docker != "" {
			go pr.followPorts(ctx, pl)
		}
		go pr.supervise(ctx, a, p)
	}
}

func (pl *Plugins) stop() {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	pl.stopped = true
	for _, p := range pl.run {
		p.cancel()
	}
	for _, p := range pl.run {
		<-p.done
	}
	clear(pl.run)
}

// pause หยุดทุกตัวชั่วคราว syncPlugins จะเปิดกลับ
func (pl *Plugins) pause() {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	for _, p := range pl.run {
		p.cancel()
	}
	for _, p := range pl.run {
		<-p.done
	}
	clear(pl.run)
}

// halt หยุดตัวเดียวก่อนเปลี่ยนหรือลบไฟล์ของมัน syncPlugins จะเปิดใหม่เอง
func (pl *Plugins) halt(id string) {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	if p := pl.run[id]; p != nil {
		p.cancel()
		<-p.done
		delete(pl.run, id)
	}
}

func (p *pluginProc) supervise(ctx context.Context, a *App, in installed) {
	defer close(p.done)
	if in.Web != nil {
		srv, err := a.servePlugin(in, p.spec)
		for err != nil { // บน Linux ที่มีอยู่แล้ว โปรแกรมอื่นใช้พอร์ตนี้ก่อนได้ และเลิกใช้เมื่อไรก็ได้
			why := "เปิดพอร์ตไม่ได้: " + err.Error()
			if errors.Is(err, syscall.EADDRINUSE) {
				why = fmt.Sprintf("พอร์ต %d มีโปรแกรมอื่นใช้อยู่ จะลองใหม่เอง", in.Web.Port)
			}
			p.set("error", why)
			select {
			case <-ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
			srv, err = a.servePlugin(in, p.spec)
		}
		defer srv.Close()
	}
	for ctx.Err() == nil {
		began := time.Now()
		err := p.once(ctx, a)
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		if time.Since(began) > 10*time.Minute {
			p.fails = 0
		}
		p.fails++
		wait := min(time.Second<<min(p.fails, 9), 5*time.Minute)
		p.state, p.detail = "error", "หยุดทำงานเอง กำลังเปิดใหม่: "+cutRunes(err.Error(), 300)
		p.mu.Unlock()
		logf("plugin %s: %v", p.spec.ID, err)
		sleepCtx(ctx, wait)
	}
}

func (p *pluginProc) once(ctx context.Context, a *App) error {
	grace := 10 * time.Second
	if p.spec.Docker == dockerOwn {
		grace = dockerGrace
		if err := a.extras.load(dockerModules...); err != nil {
			return err
		}
		if err := dockerNet(); err != nil {
			closeDockerNet()
			return fmt.Errorf("ตั้งเครือข่ายของคอนเทนเนอร์ไม่ได้: %w", err)
		}
		defer closeDockerNet()
	}
	cmd, cleanup, err := p.spec.command()
	if err != nil {
		return err
	}
	defer cleanup()
	if p.spec.Docker == dockerHost {
		relay, stop := context.WithCancel(context.Background())
		defer stop()
		if err := relayDocker(relay, p.spec.runDir()+"/docker.sock", hostRoot+"/run/docker.sock", nasID); err != nil {
			return err
		}
	}
	cmd.Stdout, cmd.Stderr = &p.log, &p.log
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	p.set("running", "")
	select {
	case err = <-exited:
	case <-ctx.Done():
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err = <-exited:
		case <-time.After(grace):
			cmd.Process.Kill() // เป็น PID 1 ของกลุ่ม ตัวอื่นในนั้นจึงถูกฆ่าไปด้วย
			err = <-exited
		}
	}
	if cgroupOOM(p.spec.cgroup()) {
		return fmt.Errorf("ใช้แรมเกิน %d MB", p.spec.memory()>>20)
	}
	var ee *exec.ExitError
	if l := p.log.lastLine(); l != "" && (err == nil || errors.As(err, &ee)) {
		return errors.New(l)
	}
	if err == nil {
		err = errors.New("จบการทำงาน")
	}
	return err
}

// ---- สถานะที่ปลั๊กอินรายงานเอง ----

type pluginReport struct {
	Level string   `json:"level"` // ok, warn, error
	Text  string   `json:"text"`
	Ports []string `json:"ports,omitempty"` // เช่น 8096/tcp ใช้ได้เฉพาะปลั๊กอินที่มีสิทธิ์ docker
}

// readReport อ่านไฟล์ที่ปลั๊กอินเขียนได้ จึงห้ามตาม symlink ห้ามค้างกับ FIFO และจำกัดขนาด
func readReport(id string) (r pluginReport) {
	fd, err := unix.Open(filepath.Join(pluginRunDir, id, "run", "status.json"), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	f := os.NewFile(uintptr(fd), "status")
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return
	}
	b, _ := io.ReadAll(io.LimitReader(f, 16<<10))
	if json.Unmarshal(b, &r) != nil || r.Level != "ok" && r.Level != "warn" && r.Level != "error" {
		return pluginReport{}
	}
	r.Text = cutRunes(strings.ToValidUTF8(r.Text, ""), 300)
	return
}

type pluginView struct {
	Manifest
	Enabled  bool              `json:"enabled"`
	VPN      bool              `json:"vpn"`
	UsesVPN  bool              `json:"uses_vpn"`
	Granted  []string          `json:"granted"`
	Values   map[string]string `json:"values"`
	Public   bool              `json:"public"`
	Site     *PublicStatus     `json:"site,omitempty"`
	Secrets  []string          `json:"secrets"` // รหัสที่ตั้งไว้แล้ว ค่าจริงไม่ถูกส่งออก
	Perms    []string          `json:"perms"`
	NewPerms bool              `json:"new_perms"`
	NeedPass bool              `json:"need_pass"` // เปิดใช้ต้องใส่รหัสผู้ดูแล
	State    string            `json:"state"`     // off, waiting, starting, running, error
	Detail   string            `json:"detail"`
	Report   *pluginReport     `json:"report,omitempty"`
}

func newPerms(p installed) bool {
	return len(p.st.Approved) > 0 && slices.ContainsFunc(p.permissions(), func(x string) bool { return !slices.Contains(p.st.Approved, x) })
}

func (a *App) pluginViews() []pluginView {
	out := []pluginView{}
	_, state, mounted := a.pool.get()
	if !mounted {
		return out
	}
	c := a.config()
	for _, p := range listPlugins(pluginDir) {
		v := pluginView{Manifest: p.Manifest, Enabled: p.st.Enabled, VPN: p.st.VPN, Public: p.st.Public && p.canPublic(), UsesVPN: p.usesVPN(), Granted: append([]string{}, p.st.Shares...),
			Values: map[string]string{}, Secrets: []string{}, Perms: append([]string{}, p.permissions()...), NewPerms: newPerms(p),
			NeedPass: p.Docker && !slices.Contains(p.st.Approved, "docker"), State: "off"}
		if v.Settings == nil {
			v.Settings = []PluginSetting{} // หน้าเว็บวนรายการนี้เสมอ null ทำให้เปิดหน้าตั้งค่าไม่ได้
		}
		for _, s := range p.Settings {
			if s.Type != "password" {
				v.Values[s.Key] = p.st.Settings[s.Key]
			} else if p.st.Settings[s.Key] != "" {
				v.Secrets = append(v.Secrets, s.Key)
			}
		}
		if v.Enabled && v.Public {
			s := a.publicStatus()
			v.Site = &s
		}
		if p.st.Enabled {
			v.State = "waiting"
			if _, problem := p.plan(c); problem != "" {
				v.Detail = problem
			} else if state == "degraded" {
				v.Detail = "ดิสก์หายไปหนึ่งลูก NAS อ่านได้อย่างเดียว"
			}
			a.plugins.mu.Lock()
			pr := a.plugins.run[p.ID]
			a.plugins.mu.Unlock()
			if pr != nil {
				v.State, v.Detail, _ = pr.get()
				if r := readReport(p.ID); v.State == "running" && r.Level != "" {
					v.Report = &r
				}
			}
		}
		out = append(out, v)
	}
	return out
}

func (a *App) pluginAlerts() (out []Alert) {
	a.plugins.mu.Lock()
	defer a.plugins.mu.Unlock()
	for id, p := range a.plugins.run {
		state, detail, fails := p.get()
		if r := readReport(id); state == "running" && r.Level == "error" {
			out = append(out, Alert{"plugin/" + id, "ปลั๊กอิน " + p.name, r.Text, false})
		} else if state == "error" && fails >= 5 {
			out = append(out, Alert{"plugin/" + id, "ปลั๊กอิน " + p.name + " หยุดทำงานซ้ำ ๆ", detail, false})
		}
	}
	slices.SortFunc(out, func(x, y Alert) int { return strings.Compare(x.Key, y.Key) })
	return
}

// ---- คำสั่งของผู้ดูแล ----

func (a *App) poolWritable() error {
	if _, state, mounted := a.pool.get(); !mounted || state != "ok" {
		return errors.New("ที่เก็บข้อมูลยังไม่พร้อม")
	}
	return nil
}

func (a *App) receivePlugin(r io.Reader, size int64) (id string, err error) {
	pl := &a.plugins
	pl.mu.Lock()
	if pl.receiving || pl.stopped {
		pl.mu.Unlock()
		return "", errors.New("กำลังติดตั้งปลั๊กอินอยู่แล้ว")
	}
	pl.receiving = true
	pl.mu.Unlock()
	defer func() { pl.mu.Lock(); pl.receiving = false; pl.mu.Unlock() }()
	if err := a.poolWritable(); err != nil {
		return "", err
	}
	if size <= 0 || size > pluginMaxSize {
		return "", errors.New("ขนาดไฟล์ปลั๊กอินไม่ถูกต้อง")
	}
	if p := a.pool.status(); p.Total > 0 && p.Free < uint64(size)*5+256<<20 {
		return "", errors.New("พื้นที่ใน NAS ไม่พอ")
	}
	if _, err := os.Lstat(pluginDir); errors.Is(err, fs.ErrNotExist) {
		if err := run(time.Minute, "/bin/btrfs", "subvolume", "create", pluginDir); err != nil {
			return "", err
		}
		if err := os.Chmod(pluginDir, 0700); err != nil {
			return "", err
		}
	}
	in := pluginDir + "/.incoming"
	os.RemoveAll(in)
	if err := os.Mkdir(in, 0755); err != nil {
		return "", friendly(err)
	}
	defer os.RemoveAll(in)
	m, err := unpackPlugin(r, in)
	if err == nil {
		err = verifyBody(r)
	}
	if err != nil {
		return "", err
	}
	if d, err := os.Open(pluginDir); err == nil {
		unix.Syncfs(int(d.Fd()))
		d.Close()
	}
	a.op.Lock()
	defer a.op.Unlock()
	if err := m.clash(listPlugins(pluginDir)); err != nil {
		return "", err
	}
	pl.halt(m.ID)
	defer a.syncPlugins()
	dir := filepath.Join(pluginDir, m.ID)
	for d, uid := range map[string]int{dir: 0, dir + "/data": nasID} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return "", friendly(err)
		}
		if err := os.Chown(d, uid, uid); err != nil {
			return "", err
		}
	}
	os.RemoveAll(dir + "/pkg.old")
	if err := os.Rename(dir+"/pkg", dir+"/pkg.old"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(in, dir+"/pkg"); err != nil {
		os.Rename(dir+"/pkg.old", dir+"/pkg")
		return "", err
	}
	os.RemoveAll(dir + "/pkg.old")
	p, err := loadPlugin(dir)
	if err != nil {
		return "", err
	}
	if p.st.Settings == nil { // ติดตั้งครั้งแรก
		p.st = pluginState{VPN: true, Settings: map[string]string{}}
		for _, s := range p.Settings {
			p.st.Settings[s.Key] = s.Default
		}
	}
	if newPerms(p) {
		p.st.Enabled = false // รุ่นใหม่ขอสิทธิ์เพิ่ม ต้องให้ผู้ดูแลเห็นก่อน
	}
	return m.ID, p.saveState()
}

func (a *App) savePlugin(q req) error {
	if err := a.poolWritable(); err != nil {
		return err
	}
	if !pluginIDRe.MatchString(q.Name) {
		return errors.New("ไม่พบปลั๊กอินนี้")
	}
	p, err := loadPlugin(filepath.Join(pluginDir, q.Name))
	if err != nil {
		return errors.New("ไม่พบปลั๊กอินนี้")
	}
	old := p.st.Settings
	p.st = pluginState{Enabled: q.Enabled, VPN: q.VPN && p.usesVPN(), Public: q.Public && p.canPublic(), Settings: map[string]string{}, Approved: p.st.Approved}
	if p.Shares != "" {
		p.st.Shares = q.Shares
		slices.Sort(p.st.Shares)
		p.st.Shares = slices.Compact(p.st.Shares)
	}
	for _, s := range p.Settings {
		v, given := q.Settings[s.Key]
		if s.Type == "password" && v == "" || !given {
			v = old[s.Key] // ช่องรหัสที่เว้นว่างคือใช้ค่าเดิม
		}
		if v, err = s.clean(v); err != nil {
			return err
		}
		p.st.Settings[s.Key] = v
	}
	if p.st.Enabled && p.st.Public {
		for _, o := range listPlugins(pluginDir) { // มีลิงก์สาธารณะลิงก์เดียว
			if o.ID != p.ID && o.st.Enabled && o.st.Public && o.canPublic() {
				return errors.New("ปลั๊กอิน " + o.Name + " เปิดให้คนนอกเห็นอยู่แล้ว ใช้ได้ทีละตัว")
			}
		}
	}
	if q.Enabled {
		if _, problem := p.plan(a.config()); problem != "" {
			return errors.New(problem)
		}
		if p.Docker && !slices.Contains(p.st.Approved, "docker") { // คนที่หยิบเครื่องที่เปิดหน้านี้ค้างไว้ต้องไม่ได้สิทธิ์ root ไปด้วย
			if !a.checkAdmin(q.Password) {
				return errors.New("รหัสผู้ดูแลไม่ถูกต้อง")
			}
		}
		p.st.Approved = p.permissions()
	}
	if err := p.saveState(); err != nil {
		return friendly(err)
	}
	a.syncPlugins()
	return nil
}

func (a *App) removePlugin(id string) error {
	if err := a.poolWritable(); err != nil {
		return err
	}
	dir := filepath.Join(pluginDir, id)
	if _, err := os.Lstat(dir); !pluginIDRe.MatchString(id) || err != nil {
		return errors.New("ไม่พบปลั๊กอินนี้")
	}
	a.plugins.halt(id)
	defer a.syncPlugins()
	return os.RemoveAll(dir)
}

func (pl *Plugins) logOf(id string) string {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	if p := pl.run[id]; p != nil {
		return string(bytes.ToValidUTF8([]byte(p.log.String()), []byte("?")))
	}
	return ""
}
