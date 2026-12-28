// The Docker plugin: runs apps from images, with the dockerd that comes with the plugin (TinyNAS OS) or the machine's Docker (Linux)
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"tinynas-plugins/host"
)

//go:embed ui.html
var page []byte

//go:embed plugin.json
var manifest []byte

func main() {
	var tool func([]string) error
	args := os.Args[1:]
	if filepath.Base(os.Args[0]) == "iptables" {
		tool = fakeIptables
	} else if len(args) > 0 && args[0] == "helper" {
		tool, args = helper, args[1:]
	}
	if tool != nil {
		if err := tool(args); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		return
	}
	c := host.Load()
	host.Translations(manifest)
	if c.Docker == nil {
		host.Status("warn", "Needs TinyNAS 0.11 or later")
		log.Fatal("Needs TinyNAS 0.11 or later")
	}
	if c.Docker.Own && len(os.Args) == 1 {
		engine(c)
		return
	}
	if err := serve(c); err != nil {
		log.Fatal(err)
	}
}

// helper runs as root in a container and only sees /t
func helper(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "rm" && appIDRe.MatchString(args[1]):
		return os.RemoveAll("/t/" + args[1])
	case len(args) == 2 && args[0] == "chown":
		id, err := strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		return filepath.WalkDir("/t", func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Lchown(p, id, id)
		})
	}
	return errors.New("bad helper command")
}

// ---- status ----

type server struct {
	apps
	began time.Time

	pmu     sync.Mutex
	exposed map[string][]string // containers with network host declare their ports in the image
}

type service struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
	code   string
}

type appView struct {
	ID       string    `json:"id"`
	State    string    `json:"state"` // new, running, partial, stopped, trouble
	Services []service `json:"services"`
	Links    []int     `json:"links"`
	Job      *job      `json:"job"`
}

type state struct {
	Own     bool      `json:"own"`
	Ready   bool      `json:"ready"`
	Version string    `json:"version"`
	Shares  []string  `json:"shares"`
	Apps    []appView `json:"apps"`
	Others  []service `json:"others"`
}

func (s *server) hostPorts(ctx context.Context, c container) (out []string) {
	if c.State != "running" || c.HostConfig.NetworkMode != "host" {
		return nil
	}
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if p, ok := s.exposed[c.ID]; ok {
		return p
	}
	var i struct {
		Config struct{ ExposedPorts map[string]struct{} }
	}
	if s.d.call(ctx, "GET", "/containers/"+c.ID+"/json", nil, &i) != nil {
		return nil
	}
	out = extraPorts(c.Labels[portsLabel])
	for p := range i.Config.ExposedPorts {
		out = append(out, p)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(s.exposed) > 500 {
		clear(s.exposed)
	}
	s.exposed[c.ID] = out
	return
}

// open are the ports a container has open to other machines right now
func (s *server) open(ctx context.Context, c container) (out []string) {
	for _, p := range c.Ports {
		if p.PublicPort != 0 && !strings.HasPrefix(p.IP, "127.") && p.IP != "::1" {
			out = append(out, fmt.Sprintf("%d/%s", p.PublicPort, p.Type))
		}
	}
	return append(out, s.hostPorts(ctx, c)...)
}

// extraPorts reads portsLabel, such as "8123 5353/udp"
func extraPorts(v string) (out []string) {
	for _, p := range strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' }) {
		if !strings.Contains(p, "/") {
			p += "/tcp"
		}
		out = append(out, p)
	}
	return
}

func trouble(c container) bool {
	return c.State == "restarting" || c.State == "dead" || strings.Contains(c.Status, "(unhealthy)")
}

func (s *server) state(ctx context.Context) state {
	st := state{Own: s.conf.Docker.Own, Shares: s.shareNames(), Apps: []appView{}, Others: []service{}}
	jobs := map[string]*job{} // read before asking Docker. For jobs that are finished in here, their result is certainly in the container list
	s.mu.Lock()
	for id, j := range s.jobs {
		jobs[id] = &job{Kind: j.Kind, Busy: j.Busy, Err: j.Err}
	}
	s.mu.Unlock()
	var v struct{ Version string }
	l, err := s.d.containers(ctx)
	if err == nil {
		err = s.d.call(ctx, "GET", "/version", nil, &v)
	}
	st.Ready, st.Version = err == nil, v.Version
	mine := map[string][]container{}
	slices.SortFunc(l, func(a, b container) int { return strings.Compare(a.name(), b.name()) })
	for _, c := range l {
		id := c.Labels[projectLabel]
		if c.Labels[dirLabel] == filepath.Join(s.dir, id) && id != "" {
			mine[id] = append(mine[id], c)
		} else if !strings.HasPrefix(c.Image, "tinynas-helper:") {
			st.Others = append(st.Others, service{ID: c.ID, Name: c.name(), Image: c.Image, State: c.State, Status: c.Status})
		}
	}
	ents, _ := os.ReadDir(s.dir)
	for _, e := range ents {
		if !e.IsDir() || !appIDRe.MatchString(e.Name()) {
			continue
		}
		a := appView{ID: e.Name(), State: "new", Services: []service{}, Links: []int{}}
		up, bad := 0, false
		for _, c := range mine[a.ID] {
			a.Services = append(a.Services, service{ID: c.ID, Name: c.Labels[serviceLabel], Image: c.Image, State: c.State, Status: c.Status})
			if c.State == "running" {
				up++
			}
			bad = bad || trouble(c)
			for _, p := range s.open(ctx, c) {
				if n, ok := strings.CutSuffix(p, "/tcp"); ok {
					if n, _ := strconv.Atoi(n); !slices.Contains(a.Links, n) {
						a.Links = append(a.Links, n)
					}
				}
			}
		}
		slices.Sort(a.Links)
		switch n := len(a.Services); {
		case bad:
			a.State = "trouble"
		case n > 0 && up == n:
			a.State = "running"
		case up > 0:
			a.State = "partial"
		case n > 0:
			a.State = "stopped"
		}
		a.Job = jobs[a.ID]
		st.Apps = append(st.Apps, a)
	}
	return st
}

// watch reports ports so nasd can open the firewall, and the status for the admin page
func (s *server) watch() {
	last := ""
	for ; ; time.Sleep(3 * time.Second) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		level, text, ports := s.report(ctx)
		cancel()
		if now := level + text + strings.Join(ports, " "); now != last {
			host.StatusPorts(level, text, ports)
			last = now
		}
	}
}

func (s *server) report(ctx context.Context) (level, text string, ports []string) {
	l, err := s.d.containers(ctx)
	if err != nil && s.conf.Docker.Own {
		if time.Since(s.began) < 2*time.Minute {
			return "ok", "Docker is starting", nil
		}
		return "warn", "Docker doesn't answer. Try turning the plugin off and on", nil
	}
	if err != nil {
		return "warn", "This Linux machine has no Docker yet. Open the Docker page to see how to install it", nil
	}
	up, bad := 0, []string{}
	for _, c := range l {
		if c.State == "running" {
			up++
			ports = append(ports, s.open(ctx, c)...)
		}
		if trouble(c) {
			bad = append(bad, c.name())
		}
	}
	slices.Sort(ports)
	ports = slices.Compact(ports)
	if len(bad) > 0 {
		return "warn", "Problems with: " + strings.Join(bad, ", ") + ". Open the Docker page and look at the log", ports
	}
	return "ok", fmt.Sprintf("%d container(s) running", up), ports
}

// ---- web page ----

type req struct {
	form
	Compose string `json:"compose"`
	EnvFile string `json:"env_file"`
	Create  bool   `json:"create"`
	Manual  bool   `json:"manual"` // a pasted compose file, not from the form
	Do      string `json:"do"`
	Cmd     string `json:"cmd"`
	Share   string `json:"share"`
}

func (s *server) container(ctx context.Context, id string) (container, error) {
	l, err := s.d.containers(ctx)
	if err != nil {
		return container{}, err
	}
	i := slices.IndexFunc(l, func(c container) bool { return c.ID == id })
	if i < 0 {
		return container{}, errors.New("This container can't be found. It may have been created again")
	}
	return l[i], nil
}

func (s *server) saveApp(ctx context.Context, q req) error {
	if !q.Manual {
		var err error
		if q.Compose, err = q.form.compose(s.shareNames()); err != nil {
			return err
		}
	}
	if err := s.save(ctx, q.ID, q.Compose, q.EnvFile, q.Create); err != nil {
		return err
	}
	return s.act(q.ID, "start")
}

func (s *server) containerDo(ctx context.Context, q req) error {
	c, err := s.container(ctx, q.ID)
	if err != nil {
		return err
	}
	switch q.Do {
	case "start", "stop", "restart":
		return s.d.call(ctx, "POST", "/containers/"+c.ID+"/"+q.Do, nil, nil)
	case "remove":
		return s.d.call(ctx, "DELETE", "/containers/"+c.ID+"?force=1", nil, nil)
	}
	return errors.New("Unknown command")
}

func (s *server) handler() http.Handler {
	m := http.NewServeMux()
	reply := func(w http.ResponseWriter, r *http.Request, v any, err error) { host.Reply(w, r, v, err) }
	get := func(p string, f func(ctx context.Context, q url.Values) (any, error)) {
		m.HandleFunc("GET /api/"+p, func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			v, err := f(ctx, r.URL.Query())
			reply(w, r, v, err)
		})
	}
	post := func(p string, f func(ctx context.Context, q req) (any, error)) {
		m.HandleFunc("POST /api/"+p, func(w http.ResponseWriter, r *http.Request) {
			var q req
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&q); err != nil {
				reply(w, r, nil, errors.New("Invalid request"))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
			defer cancel()
			v, err := f(ctx, q)
			if v == nil {
				v = map[string]bool{"ok": true}
			}
			reply(w, r, v, err)
		})
	}
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(host.Page(r, page))
	})
	get("state", func(ctx context.Context, _ url.Values) (any, error) { return s.state(ctx), nil })
	get("app", func(_ context.Context, q url.Values) (any, error) {
		id := q.Get("id")
		if !appIDRe.MatchString(id) {
			return nil, errors.New("This app can't be found")
		}
		c, err := os.ReadFile(filepath.Join(s.dir, id, "compose.yaml"))
		if err != nil {
			return nil, errors.New("This app can't be found")
		}
		e, _ := os.ReadFile(filepath.Join(s.dir, id, ".env"))
		return map[string]string{"compose": string(c), "env_file": string(e)}, nil
	})
	get("job", func(_ context.Context, q url.Values) (any, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if j := s.jobs[q.Get("id")]; j != nil {
			return map[string]any{"kind": j.Kind, "busy": j.Busy, "error": j.Err, "log": j.log.String()}, nil
		}
		return map[string]any{"busy": false, "error": "", "log": ""}, nil
	})
	get("logs", func(ctx context.Context, q url.Values) (any, error) {
		c, err := s.container(ctx, q.Get("id"))
		if err != nil {
			return nil, err
		}
		l, err := s.d.logs(ctx, c.ID)
		return map[string]string{"log": l}, err
	})
	post("app", func(ctx context.Context, q req) (any, error) { return nil, s.saveApp(ctx, q) })
	post("act", func(_ context.Context, q req) (any, error) { return nil, s.act(q.ID, q.Do) })
	post("container", func(ctx context.Context, q req) (any, error) { return nil, s.containerDo(ctx, q) })
	post("exec", func(ctx context.Context, q req) (any, error) {
		c, err := s.container(ctx, q.ID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(q.Cmd) == "" {
			return nil, errors.New("No command was typed")
		}
		out, late, err := s.d.exec(ctx, c.ID, q.Cmd)
		return map[string]any{"log": out, "late": late}, err
	})
	post("prune", func(ctx context.Context, _ req) (any, error) {
		if !s.conf.Docker.Own {
			return nil, errors.New("The images belong to this machine's Docker. Remove them with the command docker image prune")
		}
		var r struct{ SpaceReclaimed uint64 }
		err := s.d.call(ctx, "POST", "/images/prune?"+filters("dangling", "false"), nil, &r)
		return map[string]uint64{"freed": r.SpaceReclaimed}, err
	})
	post("own", func(ctx context.Context, q req) (any, error) {
		i := slices.IndexFunc(s.conf.Shares, func(x host.Share) bool { return x.Name == q.Share })
		if i < 0 {
			return nil, errors.New("This share can't be found")
		}
		return nil, s.start(" "+q.Share, "own", func(ctx context.Context, _ *tail) error {
			return s.d.helper(ctx, s.conf.Docker.Shares+"/"+q.Share, "chown", strconv.Itoa(s.conf.Docker.UID))
		})
	})
	// other pages on other ports of the same NAS, such as a hosted website, must not be able to control Docker
	return http.NewCrossOriginProtection().Handler(m)
}

func serve(c host.Config) error {
	dir := filepath.Join(c.Docker.Data, "apps")
	if err := errors.Join(os.MkdirAll(dir, 0755), os.MkdirAll("/data/home", 0700)); err != nil {
		return err
	}
	s := &server{apps: apps{conf: c, dir: dir, tool: "/app/bin/docker-compose", d: newAPI(sock), jobs: map[string]*job{}}, began: time.Now(), exposed: map[string][]string{}}
	go s.watch()
	return host.Serve(s.handler())
}
