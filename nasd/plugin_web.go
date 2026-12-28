package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Web pages of plugins: nasd opens the port, checks access, then passes requests on through a unix socket.
// Cookies are not separate per port. If a plugin answered directly it would get the admin's cookie too

const (
	userHeader   = "X-Tinynas-User"
	sharesHeader = "X-Tinynas-Shares"   // shares with edit rights, as URL-encoded JSON because share names can be in Thai
	readHeader   = "X-Tinynas-Readonly" // view-only shares, kept apart so old plugins that don't know this header don't see them, instead of allowing writes
)

var systemCookies = []string{"s", langCookie, userCookie, "__Host-s", "__Host-" + userCookie}

// dialPlugin connects to the socket the plugin made, after making sure it isn't a link to a system socket such as tailscaled's
func dialPlugin(ctx context.Context, sock string) (net.Conn, error) {
	fd, err := unix.Open(sock, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.New("not a socket")
	}
	return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(fd))
}

// waitPlugin waits for a plugin that just started, so someone who clicks right away gets the real page instead of "isn't ready"
func waitPlugin(ctx context.Context, sock string, limit time.Duration) (net.Conn, error) {
	for end := time.Now().Add(limit); ; {
		c, err := dialPlugin(ctx, sock)
		if err == nil || time.Now().After(end) || !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ECONNREFUSED) {
			return c, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ---- Basic sign-in for programs that aren't browsers ----

// goodLogins remembers passwords that were just checked. These programs send one with every request, and normal checks run one at a time to slow down guessing
type goodLogins struct {
	mu sync.Mutex
	m  map[[32]byte]string
}

func (g *goodLogins) key(r *http.Request, name, pw string) [32]byte {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return sha256.Sum256([]byte(ip + "\x00" + name + "\x00" + pw))
}

func (a *App) basicUser(r *http.Request) (User, error) {
	name, pw, ok := r.BasicAuth()
	if !ok {
		return User{}, errors.New("")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	g := &a.logins
	k := g.key(r, name, pw)
	g.mu.Lock()
	bind, known := g.m[k]
	g.mu.Unlock()
	u, exists := a.config().user(name)
	if !known || !exists || u.bind() != bind {
		var err error
		if u, err = a.checkUser(name, pw); err != nil {
			return User{}, err
		}
		g.mu.Lock()
		if g.m == nil || len(g.m) >= 256 {
			g.m = map[[32]byte]string{}
		}
		g.m[k] = u.bind()
		g.mu.Unlock()
	}
	if fromVPN(r) && !u.VPN {
		return User{}, errNoVPN
	}
	return u, nil
}

// ---- passing requests on ----

type steadyBody struct {
	io.ReadCloser
	c *http.ResponseController
}

func (s steadyBody) Read(b []byte) (int, error) {
	s.c.SetReadDeadline(time.Now().Add(stallLimit))
	n, err := s.ReadCloser.Read(b)
	if err != nil { // everything was received, don't let the deadline cut work still being written to disk
		s.c.SetReadDeadline(time.Time{})
	}
	return n, err
}

func (a *App) pluginHandler(p installed, sock string) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport: &http.Transport{DisableCompression: true, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return waitPlugin(ctx, sock, 10*time.Second) }},
		ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			o := pr.Out
			o.URL.Scheme, o.URL.Host = "http", "plugin"
			if !strings.HasPrefix(o.URL.Path, "/") {
				o.URL.Path, o.URL.RawPath = "/", ""
			}
			o.Host = pr.In.Host
			pr.SetXForwarded()
			o.Header.Del("Cookie")
			for _, c := range pr.In.Cookies() {
				if !slices.Contains(systemCookies, c.Name) {
					o.AddCookie(c)
				}
			}
			if p.Web.Auth != "none" {
				o.Header.Del("Authorization")
			}
		},
		ModifyResponse: func(r *http.Response) error {
			set := r.Header.Values("Set-Cookie")
			r.Header.Del("Set-Cookie")
			for _, c := range set {
				if n, _, _ := strings.Cut(c, "="); !slices.Contains(systemCookies, strings.TrimSpace(n)) {
					r.Header.Add("Set-Cookie", c)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			failIn(w, a.lang(r), "The plugin isn't ready yet. Wait a moment and try again", http.StatusBadGateway)
		},
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hostOK(r.Host, a.vpn.status().Name) {
			failIn(w, a.lang(r), "Invalid host", http.StatusForbidden)
			return
		}
		r.Header.Set(langHeader, a.lang(r)) // before the cookies are removed
		r.Header.Del(userHeader)
		r.Header.Del(sharesHeader)
		r.Header.Del(readHeader)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch p.Web.Auth {
		case "admin":
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			if !a.authed(r) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				host := r.Host
				if n, _, err := net.SplitHostPort(host); err == nil {
					host = n
				}
				if strings.Contains(host, ":") { // IPv6
					host = "[" + strings.Trim(host, "[]") + "]"
				}
				scheme := "http"
				if r.TLS != nil {
					scheme = "https"
				}
				// host has passed hostOK, so it only has the characters of a name or an IP
				lang := a.lang(r)
				fmt.Fprintf(w, `<!doctype html><html lang="%s"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>TinyNAS</title><p>%s<p><a href="%s://%s/admin">%s</a>`,
					lang, tr(lang, "Sign in as the admin first, then open this page again"), scheme, host, tr(lang, "Go to the admin page"))
				return
			}
		case "user":
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			u, ok := a.fileUser(r)
			if !ok {
				var err error
				if u, err = a.basicUser(r); err != nil {
					w.Header().Set("WWW-Authenticate", `Basic realm="TinyNAS", charset="UTF-8"`)
					failIn(w, a.lang(r), err.Error(), http.StatusUnauthorized)
					return
				}
			}
			write, read := []string{}, []string{}
			for _, s := range a.config().Shares {
				if !slices.Contains(p.st.Shares, s.Name) {
					continue
				}
				if s.canWrite(u.Name) {
					write = append(write, s.Name)
				} else if s.canRead(u.Name) {
					read = append(read, s.Name)
				}
			}
			list := func(names []string) string {
				b, _ := json.Marshal(names)
				return url.QueryEscape(string(b))
			}
			r.Header.Set(userHeader, u.Name)
			r.Header.Set(sharesHeader, list(write))
			r.Header.Set(readHeader, list(read))
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = steadyBody{r.Body, http.NewResponseController(w)}
		}
		rp.ServeHTTP(w, r)
	})
	// keeps other pages, including other plugins' websites on the same host name but another port, from giving commands as the signed-in user
	return http.NewCrossOriginProtection().Handler(h)
}

func (a *App) servePlugin(p installed, s sandboxSpec) (*http.Server, error) {
	l, err := listenWeb(int(p.Web.Port))
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: a.pluginHandler(p, filepath.Join(s.runDir(), "http.sock")),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10, ErrorLog: log.New(quietTLS{}, "", 0)}
	go srv.Serve(newEitherListener(l, &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: a.https.get}))
	return srv, nil
}

// ---- one port for both HTTP and HTTPS ----

// eitherListener looks at the first byte: 0x16 starts a TLS connection. Opening by the .ts.net name gives HTTPS without another port
type eitherListener struct {
	net.Listener
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	err   error
}

type peekedConn struct {
	net.Conn
	first []byte
}

func (c *peekedConn) Read(b []byte) (int, error) {
	if len(c.first) > 0 {
		n := copy(b, c.first)
		c.first = c.first[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

func newEitherListener(l net.Listener, cfg *tls.Config) *eitherListener {
	e := &eitherListener{Listener: l, conns: make(chan net.Conn), done: make(chan struct{})}
	go func() {
		slots := make(chan struct{}, 256) // silent connections must not pile up without limit
		for {
			c, err := l.Accept()
			if err != nil {
				if ne, ok := err.(net.Error); ok && ne.Timeout() {
					continue
				}
				e.stop(err)
				return
			}
			slots <- struct{}{}
			go func() {
				defer func() { <-slots }()
				b := make([]byte, 1)
				c.SetReadDeadline(time.Now().Add(10 * time.Second))
				if _, err := io.ReadFull(c, b); err != nil {
					c.Close()
					return
				}
				c.SetReadDeadline(time.Time{})
				var out net.Conn = &peekedConn{c, b}
				if b[0] == 0x16 {
					out = tls.Server(out, cfg)
				}
				select {
				case e.conns <- out:
				case <-e.done:
					c.Close()
				}
			}()
		}
	}()
	return e
}

func (e *eitherListener) stop(err error) {
	e.once.Do(func() { e.err = err; close(e.done) })
}

func (e *eitherListener) Accept() (net.Conn, error) {
	select {
	case c := <-e.conns:
		return c, nil
	case <-e.done:
		return nil, e.err
	}
}

func (e *eitherListener) Close() error {
	e.stop(net.ErrClosed)
	return e.Listener.Close()
}

// ---- admin API ----

func (a *App) pluginRoutes(m *http.ServeMux, post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	m.HandleFunc("POST /api/plugin/upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/octet-stream" {
			fail(w, "Wrong content type", http.StatusUnsupportedMediaType)
			return
		}
		if !a.authed(r) {
			deny(w)
			return
		}
		c, done, err := a.transfers.begin(w)
		if err != nil {
			reply(w, nil, err)
			return
		}
		id, err := a.receivePlugin(steadyReader{r.Body, func() { a.transfers.extend(c) }}, r.ContentLength)
		done()
		if err != nil {
			drain(w, r)
		}
		reply(w, map[string]string{"id": id}, err)
	})
	m.HandleFunc("GET /api/plugin/log", func(w http.ResponseWriter, r *http.Request) {
		if !a.authed(r) {
			deny(w)
			return
		}
		reply(w, map[string]string{"log": a.plugins.logOf(r.URL.Query().Get("id"))}, nil)
	})
	post("plugin/save", false, locked(a.savePlugin))
	post("plugin/remove", false, locked(func(q req) error { return a.removePlugin(q.Name) }))
}
