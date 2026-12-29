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

// Plugins: extra programs the admin installs from .tnp files. Everything is in the pool, they use no memory when off and don't touch the USB drive.
// Keeping them apart is in plugin_run.go, their web pages in plugin_web.go.
// How to write one is in docs/PLUGINS.md

const (
	pluginDir      = dataDir + "/.plugins" // a separate subvolume, so restore points don't hold the plugins' databases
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
	Exec        []string        `json:"exec"` // the first is a path in the package
	MemoryMB    int             `json:"memory_mb"`
	Network     bool            `json:"network"` // may use the internet and the LAN
	Shares      string          `json:"shares"`  // "" = not asked, ro, rw
	Docker      bool            `json:"docker"`  // may control Docker, which equals root rights, see docker.go
	Web         *PluginWeb      `json:"web"`
	Ports       []PluginPort    `json:"ports"`
	Settings    []PluginSetting `json:"settings"`
	// Translations of any text above, of status messages and of the plugin's own pages: language, English text, translated text
	I18n map[string]map[string]string `json:"i18n,omitempty"`
}

// in returns the manifest in one language, for showing only
func (m Manifest) in(lang string) (Manifest, *phrases) {
	p := pluginPhrases(lang, m.I18n)
	m.I18n = nil
	m.Name, m.Description = p.tr(m.Name), p.tr(m.Description)
	if m.Web != nil {
		w := *m.Web
		w.Open = p.tr(w.Open)
		m.Web = &w
	}
	m.Settings = slices.Clone(m.Settings)
	for i := range m.Settings {
		s := &m.Settings[i]
		s.Label, s.Help, s.Options = p.tr(s.Label), p.tr(s.Help), slices.Clone(s.Options)
		for j := range s.Options {
			s.Options[j].Label = p.tr(s.Options[j].Label)
		}
	}
	return m, p
}

type PluginWeb struct {
	Port uint16 `json:"port"`
	Auth string `json:"auth"` // none, user, admin
	Open string `json:"open"` // text on the button, empty = only show the address
	// the admin may let outsiders open it, see funnel.go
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

// pluginState is what the admin chose, apart from the package so an update doesn't lose it
type pluginState struct {
	Enabled  bool              `json:"enabled"`
	VPN      bool              `json:"vpn"`
	Public   bool              `json:"public,omitempty"`
	Shares   []string          `json:"shares"`
	Settings map[string]string `json:"settings"`
	Approved []string          `json:"approved"` // rights the admin saw when turning it on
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
		return fmt.Errorf("Invalid plugin: "+f, a...)
	}
	text := func(s string, n int) bool {
		return utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && !strings.ContainsFunc(s, func(r rune) bool { return r < 32 && r != '\n' })
	}
	switch {
	case m.API != pluginAPI:
		return fmt.Errorf("This plugin needs a different TinyNAS version (api %d, this NAS supports %d)", m.API, pluginAPI)
	case !pluginIDRe.MatchString(m.ID):
		return bad("id")
	case !pluginVerRe.MatchString(m.Version):
		return bad("version")
	case m.Arch != "amd64":
		return bad("not for x86-64")
	case m.Name == "" || !text(m.Name, 40) || !text(m.Description, 500) || !text(m.License, 100):
		return bad("name, description or license")
	case len(m.Exec) == 0 || !pkgPathRe.MatchString(m.Exec[0]) || strings.Contains(strings.Join(m.Exec, ""), "\x00"):
		return bad("exec")
	case m.MemoryMB < 16 || m.MemoryMB > 8192:
		return bad("memory_mb must be between 16 and 8192")
	case m.Shares != "" && m.Shares != "ro" && m.Shares != "rw":
		return bad("shares")
	case len(m.Ports) > 8 || len(m.Settings) > 40:
		return bad("asks for too much")
	case len(m.Ports) > 0 && !m.Network:
		return bad("ports also needs network")
	}
	if m.Docker && (!m.Network || m.Web == nil || m.Web.Auth != "admin") {
		return bad("docker needs an admin web page and network")
	}
	if w := m.Web; w != nil && (w.Port < 1024 || w.Auth != "none" && w.Auth != "user" && w.Auth != "admin" || !text(w.Open, 40)) {
		return bad("web")
	}
	if m.Web != nil && m.Web.Public && !m.canPublic() {
		return bad("web.public only works when auth is none")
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
				return bad("settings %q has no options", s.Key)
			}
		case "share":
			if s.Mode != "ro" && s.Mode != "rw" {
				return bad("settings %q needs a mode", s.Key)
			}
		default:
			return bad("settings %q", s.Key)
		}
		if s.Default != "" {
			if _, err := s.clean(s.Default); err != nil {
				return bad("settings %q default value", s.Key)
			}
		}
	}
	return nil
}

// clean checks one value by its type. Empty means not set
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
		return "", fmt.Errorf("“%s” is not valid", s.Label)
	}
	return v, nil
}

// permissions are codes the web page turns into text, also used to see whether a new version asks for more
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

// openPorts are the ports the firewall must open for this plugin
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

// ---- storage in the pool ----

type installed struct {
	Manifest
	st  pluginState
	dir string
}

func loadPlugin(dir string) (p installed, err error) {
	p.dir = dir
	if _, err := os.Stat(dir + "/pkg"); errors.Is(err, fs.ErrNotExist) {
		os.Rename(dir+"/pkg.old", dir+"/pkg") // power cut while switching versions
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
		return p, errors.New("The id doesn't match the installed one")
	}
	if b, err := os.ReadFile(dir + "/state.json"); err == nil {
		err = json.Unmarshal(b, &p.st)
		if err != nil {
			return p, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return p, err
	}
	if newPerms(p) {
		p.st.Enabled = false // a new version asks for more, the admin must see that first
	}
	return p, nil
}

func (p installed) saveState() error {
	b, err := json.MarshalIndent(p.st, "", " ")
	if err != nil {
		return err
	}
	return replaceFile(p.dir+"/state.json", b)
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

// unpackPlugin unpacks a package into dst. The first file must be plugin.json
func unpackPlugin(r io.Reader, dst string) (m Manifest, err error) {
	z, err := gzip.NewReader(r)
	if err != nil {
		return m, errors.New("This is not a plugin file (.tnp)")
	}
	t := tar.NewReader(z)
	var total int64
	for n := 0; ; n++ {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, errors.New("The plugin file is damaged or incomplete")
		}
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeDir {
			if name != "." && !pkgPathRe.MatchString(name) {
				return m, fmt.Errorf("Invalid file name in the plugin: %q", h.Name)
			}
			continue
		}
		if h.Typeflag != tar.TypeReg || !pkgPathRe.MatchString(name) || n >= pluginMaxFiles {
			return m, fmt.Errorf("Invalid file in the plugin: %q", h.Name)
		}
		if total += h.Size; total > pluginMaxSize {
			return m, errors.New("The plugin is too large")
		}
		if m.ID == "" {
			if name != manifestName || h.Size > 64<<10 {
				return m, errors.New("This is not a plugin file (.tnp)")
			}
			b, err := io.ReadAll(t)
			if err != nil {
				return m, errors.New("The plugin file is damaged or incomplete")
			}
			if err := json.Unmarshal(b, &m); err != nil {
				return m, errors.New("Can't read plugin.json")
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
			return m, errors.New("The plugin file is damaged or incomplete")
		} else if err != nil {
			return m, friendly(err)
		}
	}
	if _, err := io.Copy(io.Discard, z); err != nil { // read to the end so the checksum is checked
		return m, errors.New("The plugin file is damaged or incomplete")
	}
	if m.ID == "" {
		return m, errors.New("This is not a plugin file (.tnp)")
	}
	if fi, err := os.Lstat(filepath.Join(dst, m.Exec[0])); err != nil || !fi.Mode().IsRegular() {
		return m, errors.New("Invalid plugin: missing file " + m.Exec[0])
	}
	// the system's umask takes away read rights from others, but plugins run as a normal user
	return m, filepath.WalkDir(dst, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(p, 0755)
	})
}

// clash finds ports that clash with the system or another plugin
func (m Manifest) clash(others []installed) error {
	used := map[string]string{fmt.Sprintf("6/%d", httpPort()): " the system", fmt.Sprintf("6/%d", httpsPort()): " the system", "6/445": " the system", "17/68": " the system", "17/41641": " the system"}
	add := func(name string, ports []fwPort) error {
		for _, p := range ports {
			k := fmt.Sprintf("%d/%d", p.Proto, p.Port)
			if who, dup := used[k]; dup {
				return fmt.Errorf("Port %d is already used by%s", p.Port, who)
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
			return fmt.Errorf("A plugin that uses Docker is already installed (%s). Only one can be used at a time", o.Name)
		}
		add(o.Name, o.openPorts(false))
	}
	return add(m.Name, m.openPorts(false))
}

// ---- running plugins ----

type Plugins struct {
	mu        sync.Mutex
	run       map[string]*pluginProc
	receiving bool
	declared  []fwPort // ports in the packages that are on
	opened    fwSet    // really open in the firewall
	stopped   bool
	public    publicSite
}

type pluginProc struct {
	key    string // settings it was started with. When they change it must start again
	name   string
	i18n   map[string]map[string]string
	spec   sandboxSpec
	cancel context.CancelFunc
	done   chan struct{}
	log    tailBuffer
	mu     sync.Mutex
	state  string // starting, running, error
	detail string
	fails  int

	vpn   bool     // these two belong to Plugins.mu
	ports []string // container ports the plugin reported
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

// plan turns the admin's choices into a start command, or returns why it can't start
// a missing share must stop the plugin, not look like an empty folder. Otherwise a sync or backup would think the files were deleted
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
			s.Binds = append(s.Binds, sandboxBind{p.dir + "/data", p.dockerInfo().Data, true}) // compose and dockerd must see the same path
		}
	}
	if p.Shares != "" {
		if len(p.st.Shares) == 0 && !p.Docker {
			return s, "No share chosen yet"
		}
		for _, n := range p.st.Shares {
			if !has(n) {
				return s, "The share “" + n + "” no longer exists. Choose another one in Settings"
			}
			s.Binds = append(s.Binds, sandboxBind{dataDir + "/" + n, "/shares/" + n, p.Shares == "rw"})
			shares = append(shares, shareInfo{n, "/shares/" + n, p.Shares})
		}
	}
	settings := map[string]string{}
	for _, f := range p.Settings {
		v := p.st.Settings[f.Key]
		if v == "" && f.Required {
			return s, "“" + f.Label + "” is not set yet"
		}
		if v != "" && f.Type == "share" {
			if !has(v) {
				return s, "The share “" + v + "” no longer exists. Choose another one in Settings"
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

// syncPlugins makes what runs match what is set. It can always be called again. The caller must hold a.op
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
	key := func(id string) string {
		b, _ := json.Marshal(struct {
			S sandboxSpec
			M Manifest
		}{specs[id], want[id].Manifest})
		return string(b)
	}
	if p, ok := want[public.id]; ok {
		public.h = a.pluginHandler(p, filepath.Join(specs[p.ID].runDir(), "http.sock"))
	}
	pl.mu.Lock()
	if pl.stopped || a.blocked {
		pl.mu.Unlock()
		return
	}
	pl.public = public // before waiting, so a site that was turned off closes at once
	pl.mu.Unlock()
	pl.drop(func(id string, p *pluginProc) bool {
		_, ok := want[id]
		return !ok || p.key != key(id)
	})
	pl.mu.Lock()
	defer pl.mu.Unlock()
	if pl.run == nil {
		pl.run = map[string]*pluginProc{}
	}
	for id, p := range pl.run {
		p.vpn = want[id].st.VPN
	}
	pl.declared = ports
	if err := pl.openPorts(); err != nil { // the old rules are still there, so new ports stay closed
		logf("plugin firewall: %v", err)
		return
	}
	for id, p := range want {
		if pl.run[id] != nil {
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		pr := &pluginProc{key: key(id), name: p.Name, i18n: p.I18n, spec: specs[id], cancel: cancel, done: make(chan struct{}), state: "starting", log: tailBuffer{max: 32 << 10}, vpn: p.st.VPN}
		pl.run[id] = pr
		if pr.spec.Docker != "" {
			go pr.followPorts(ctx, pl)
		}
		go pr.supervise(ctx, a, p)
	}
}

// drop stops some plugins and waits for them. The wait can take half a minute, so it doesn't hold pl.mu, which the status page and visitors
// of the public site need. The caller must hold a.op, so nothing starts them again meanwhile
func (pl *Plugins) drop(which func(id string, p *pluginProc) bool) {
	var gone []*pluginProc
	pl.mu.Lock()
	for id, p := range pl.run {
		if which(id, p) {
			p.cancel()
			gone = append(gone, p)
			delete(pl.run, id)
		}
	}
	pl.mu.Unlock()
	for _, p := range gone {
		<-p.done
	}
}

func (pl *Plugins) stop() {
	pl.mu.Lock()
	pl.stopped = true
	pl.mu.Unlock()
	pl.pause()
}

// pause stops all for a while, syncPlugins starts them again
func (pl *Plugins) pause() {
	pl.drop(func(string, *pluginProc) bool { return true })
}

// halt stops one before its files are changed or deleted. syncPlugins starts it again
func (pl *Plugins) halt(id string) {
	pl.drop(func(x string, _ *pluginProc) bool { return x == id })
}

func (p *pluginProc) supervise(ctx context.Context, a *App, in installed) {
	defer close(p.done)
	if in.Web != nil {
		srv, err := a.servePlugin(in, p.spec)
		for err != nil { // on an existing Linux another program may have the port first, and may let it go at any time
			why := "Can't open the port: " + err.Error()
			if errors.Is(err, syscall.EADDRINUSE) {
				why = fmt.Sprintf("Another program is using port %d. It will try again by itself", in.Web.Port)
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
		p.state, p.detail = "error", "It stopped by itself and is starting again: "+cutRunes(err.Error(), 300)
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
			return fmt.Errorf("Can't set up the container network: %w", err)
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
			cmd.Process.Kill() // it is PID 1 of its group, so the others in it are killed too
			err = <-exited
		}
	}
	if cgroupOOM(p.spec.cgroup()) {
		return fmt.Errorf("Used more than %d MB of memory", p.spec.memory()>>20)
	}
	var ee *exec.ExitError
	if l := p.log.lastLine(); l != "" && (err == nil || errors.As(err, &ee)) {
		return errors.New(l)
	}
	if err == nil {
		err = errors.New("Exited")
	}
	return err
}

// ---- status the plugin reports itself ----

type pluginReport struct {
	Level string   `json:"level"` // ok, warn, error
	Text  string   `json:"text"`
	Ports []string `json:"ports,omitempty"` // such as 8096/tcp, only for plugins with the docker right
}

// readReport reads a file the plugin can write, so it follows no symlinks, never hangs on a FIFO and limits the size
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
	Secrets  []string          `json:"secrets"` // passwords that are set. The real values are never sent out
	Perms    []string          `json:"perms"`
	NewPerms bool              `json:"new_perms"`
	NeedPass bool              `json:"need_pass"` // turning it on needs the admin password
	State    string            `json:"state"`     // off, waiting, starting, running, error
	Detail   string            `json:"detail"`
	Report   *pluginReport     `json:"report,omitempty"`
}

func newPerms(p installed) bool {
	return slices.ContainsFunc(p.permissions(), func(x string) bool { return !slices.Contains(p.st.Approved, x) })
}

func (a *App) pluginViews(lang string) []pluginView {
	out := []pluginView{}
	_, state, mounted := a.pool.get()
	if !mounted {
		return out
	}
	c := a.config()
	for _, p := range listPlugins(pluginDir) {
		shown, say := p.Manifest.in(lang)
		v := pluginView{Manifest: shown, Enabled: p.st.Enabled, VPN: p.st.VPN, Public: p.st.Public && p.canPublic(), UsesVPN: p.usesVPN(), Granted: append([]string{}, p.st.Shares...),
			Values: map[string]string{}, Secrets: []string{}, Perms: append([]string{}, p.permissions()...), NewPerms: p.st.Approved != nil && newPerms(p),
			NeedPass: p.Docker && !slices.Contains(p.st.Approved, "docker"), State: "off"}
		if v.Settings == nil {
			v.Settings = []PluginSetting{} // the page always loops over this list, and null would break the settings form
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
				v.Detail = "One disk is missing, so the NAS is read-only"
			}
			a.plugins.mu.Lock()
			pr := a.plugins.run[p.ID]
			a.plugins.mu.Unlock()
			if pr != nil {
				v.State, v.Detail, _ = pr.get()
				v.Detail = say.tr(v.Detail)
				if r := readReport(p.ID); v.State == "running" && r.Level != "" {
					r.Text = say.tr(r.Text)
					v.Report = &r
				}
			}
		}
		out = append(out, v)
	}
	return out
}

func (a *App) pluginAlerts() (out []Alert) {
	lang := a.lang(nil)
	a.plugins.mu.Lock()
	defer a.plugins.mu.Unlock()
	for id, p := range a.plugins.run {
		state, detail, fails := p.get()
		say := pluginPhrases(lang, p.i18n)
		name := say.tr(p.name)
		if r := readReport(id); state == "running" && r.Level == "error" {
			out = append(out, Alert{"plugin/" + id, "Plugin " + name, say.tr(r.Text), false})
		} else if state == "error" && fails >= 5 {
			out = append(out, Alert{"plugin/" + id, "Plugin " + name + " keeps stopping", say.tr(detail), false})
		}
	}
	slices.SortFunc(out, func(x, y Alert) int { return strings.Compare(x.Key, y.Key) })
	return
}

// ---- admin commands ----

func (a *App) poolWritable() error {
	if _, state, mounted := a.pool.get(); !mounted || state != "ok" {
		return errors.New("Storage isn't ready yet")
	}
	return nil
}

func (a *App) receivePlugin(r io.Reader, size int64) (id string, err error) {
	pl := &a.plugins
	pl.mu.Lock()
	if pl.receiving || pl.stopped {
		pl.mu.Unlock()
		return "", errors.New("A plugin is already being installed")
	}
	pl.receiving = true
	pl.mu.Unlock()
	defer func() { pl.mu.Lock(); pl.receiving = false; pl.mu.Unlock() }()
	if err := a.poolWritable(); err != nil {
		return "", err
	}
	if size <= 0 || size > pluginMaxSize {
		return "", errors.New("Wrong plugin file size")
	}
	if p := a.pool.status(); p.Total > 0 && p.Free < uint64(size)*5+256<<20 {
		return "", errors.New("Not enough space on the NAS")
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
	if p.st.Settings == nil { // first install
		p.st = pluginState{VPN: true, Settings: map[string]string{}}
	}
	p.fillDefaults()
	return m.ID, p.saveState()
}

// fillDefaults is for settings that were never saved, such as those a new version added. Ones left empty are saved as empty
func (p installed) fillDefaults() {
	for _, s := range p.Settings {
		if _, ok := p.st.Settings[s.Key]; !ok {
			p.st.Settings[s.Key] = s.Default
		}
	}
}

func (a *App) savePlugin(q req) error {
	if err := a.poolWritable(); err != nil {
		return err
	}
	if !pluginIDRe.MatchString(q.Name) {
		return errors.New("This plugin can't be found")
	}
	p, err := loadPlugin(filepath.Join(pluginDir, q.Name))
	if err != nil {
		return errors.New("This plugin can't be found")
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
			v = old[s.Key] // an empty password field keeps the old one
		}
		if v, err = s.clean(v); err != nil {
			return err
		}
		p.st.Settings[s.Key] = v
	}
	if p.st.Enabled && p.st.Public {
		for _, o := range listPlugins(pluginDir) { // there is only one public link
			if o.ID != p.ID && o.st.Enabled && o.st.Public && o.canPublic() {
				return errors.New("The plugin " + o.Name + " is already open to outsiders. Only one can be at a time")
			}
		}
	}
	if q.Enabled {
		if _, problem := p.plan(a.config()); problem != "" {
			return errors.New(problem)
		}
		if p.Docker && !slices.Contains(p.st.Approved, "docker") { // someone who picks up a device with this page open must not get root rights with it
			if !a.checkAdmin(q.Password) {
				return errors.New("Wrong admin password")
			}
		}
		p.st.Approved = append([]string{}, p.permissions()...) // never null, which means it was never turned on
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
		return errors.New("This plugin can't be found")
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
