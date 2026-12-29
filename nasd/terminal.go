package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"
)

// The terminal in the admin page.
//
// There is one per machine, and opening the page always asks for the admin password again. Closing the page leaves the running job going, and opening it returns to the same place.
// Without a running job or typing for termIdle it closes by itself.
//
// The shell has all rights like root but uses the NAS uid, so files made in shares belong to the SMB user and can be edited and deleted there

const (
	shellArg0  = "tinynas-shell"
	termCgroup = cgroupRoot + "/terminal"
	termIdle   = 15 * time.Minute
	termKeep   = 128 << 10 // the latest text, sent again when coming back
	termWindow = 512 << 10 // only this much is sent ahead before the browser has shown it, so Ctrl+C works at once
	termStall  = 30 * time.Second
)

// reasons told to the page when closing the connection
const (
	termEnded  = "ended"  // the shell ended
	termUnused = "idle"   // closed after no use
	termMoved  = "moved"  // opened in another window
	termBehind = "behind" // the page can't keep up, it may connect again
	termLogin  = "login"  // the sign-in expired
)

//go:embed web/terminal.html
var terminalHTML []byte

//go:embed web/xterm.js.gz
var xtermJS []byte

type termConn interface {
	Write(ctx context.Context, t websocket.MessageType, p []byte) error
	Close(code websocket.StatusCode, reason string) error
	CloseNow() error
}

type termSession struct {
	ticket string
	pty    *os.File
	done   chan struct{} // closed when every process in it has ended
	busy   func() bool   // something besides the shell is running
	stop   func()

	out   sync.Mutex // order of sent text: held while one chunk is sent
	mu    sync.Mutex
	cond  *sync.Cond
	buf   []byte
	conn  termConn
	ahead int // sent, but the browser hasn't said it is shown
	why   string
	used  time.Time
}

type Terminal struct {
	mu  sync.Mutex
	cur *termSession
	off bool // shutting down
}

func newTermSession(pty *os.File, busy func() bool, stop func()) *termSession {
	s := &termSession{ticket: rand.Text(), pty: pty, done: make(chan struct{}), busy: busy, stop: stop, used: time.Now(), why: termEnded}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// keepTail keeps only the end of the text, cut at the start of a line so it doesn't begin inside a character or a color code
func keepTail(buf, b []byte, limit int) []byte {
	buf = append(buf, b...)
	if len(buf) <= limit {
		return buf
	}
	cut := len(buf) - limit*3/4
	for i := cut; i < len(buf); i++ {
		if buf[i] == '\n' {
			cut = i + 1
			break
		}
	}
	return append(make([]byte, 0, limit), buf[cut:]...)
}

// pump sends the shell's text to the page. If nobody has the page open it keeps the end, so jobs don't hang
func (s *termSession) pump() {
	b := make([]byte, 16<<10)
	for {
		n, err := s.pty.Read(b)
		if n > 0 {
			s.out.Lock()
			s.mu.Lock()
			s.buf = keepTail(s.buf, b[:n], termKeep)
			c := s.waitWindow(n)
			s.mu.Unlock()
			if c != nil {
				s.send(c, b[:n])
			}
			s.out.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// waitWindow waits until the page has shown the old text. If it is too slow the connection is cut and it connects again. Call it holding mu
func (s *termSession) waitWindow(n int) termConn {
	c := s.conn
	if c != nil && s.ahead > termWindow {
		t := time.AfterFunc(termStall, func() { s.detach(c, termBehind) })
		for s.conn == c && s.ahead > termWindow {
			s.cond.Wait()
		}
		t.Stop()
	}
	if s.conn != c { // the new page already got this chunk from buf
		return nil
	}
	s.ahead += n
	return c
}

func (s *termSession) send(c termConn, b []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), termStall)
	defer cancel()
	if c.Write(ctx, websocket.MessageBinary, b) != nil {
		s.detach(c, termBehind)
	}
}

func (s *termSession) detach(c termConn, why string) {
	s.mu.Lock()
	mine := s.conn == c
	if mine {
		s.conn, s.ahead = nil, 0
		s.cond.Broadcast()
	}
	s.mu.Unlock()
	if mine {
		go func() { c.Close(websocket.StatusNormalClosure, why); c.CloseNow() }()
	}
}

// attach shows the latest text to a new page and goes on from there, with nothing lost or repeated
func (s *termSession) attach(c termConn) {
	s.kick(termMoved) // before waiting for out, because the old page may hang while sending
	s.out.Lock()
	defer s.out.Unlock()
	s.kick(termMoved)
	s.mu.Lock()
	s.conn, s.ahead, s.used = c, len(s.buf), time.Now()
	b := append([]byte("\x1bc"), s.buf...)
	s.mu.Unlock()
	s.send(c, b)
}

func (s *termSession) kick(why string) {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		s.detach(c, why)
	}
}

func (s *termSession) shown(n int) {
	s.mu.Lock()
	s.ahead = max(0, s.ahead-max(0, n))
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *termSession) resize(cols, rows int) {
	if cols < 2 || rows < 1 || cols > 1000 || rows > 1000 {
		return
	}
	if rc, err := s.pty.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) {
			unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
		})
	}
}

func (s *termSession) touch() {
	s.mu.Lock()
	s.used = time.Now()
	s.mu.Unlock()
}

func (s *termSession) idle(limit time.Duration) bool {
	s.mu.Lock()
	used := s.used
	s.mu.Unlock()
	return time.Since(used) > limit && !s.busy()
}

func (s *termSession) watch() {
	for {
		select {
		case <-s.done:
			return
		case <-time.After(20 * time.Second):
			if s.idle(termIdle) {
				s.mu.Lock()
				s.why = termUnused
				s.mu.Unlock()
				s.stop()
			}
		}
	}
}

// ---- opening and closing ----

func openPTY() (pty, tty *os.File, err error) {
	if _, err := os.Stat("/dev/pts/ptmx"); err != nil {
		os.Mkdir("/dev/pts", 0755)
		if err := unix.Mount("devpts", "/dev/pts", "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "mode=0600,ptmxmode=0600"); err != nil {
			return nil, nil, err
		}
	}
	pty, err = os.OpenFile("/dev/pts/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	rc, err := pty.SyscallConn()
	if err == nil {
		var n int
		var e error
		err = rc.Control(func(fd uintptr) {
			if e = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); e == nil {
				n, e = unix.IoctlGetInt(int(fd), unix.TIOCGPTN)
			}
		})
		if err = errors.Join(err, e); err == nil {
			tty, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|unix.O_NOCTTY, 0)
		}
	}
	if err != nil {
		pty.Close()
		return nil, nil, err
	}
	return pty, tty, nil
}

func startShell() (*termSession, error) {
	os.WriteFile(termCgroup+"/cgroup.kill", []byte("1"), 0644)
	os.Remove(termCgroup)
	if err := os.MkdirAll(termCgroup, 0755); err != nil {
		return nil, err
	}
	_, total := memory()
	for f, v := range map[string]string{"memory.max": strconv.FormatUint(total/2, 10), "pids.max": "1024"} { // a command that eats memory falls alone and doesn't take the NAS with it
		if err := os.WriteFile(termCgroup+"/"+f, []byte(v), 0644); err != nil {
			return nil, err
		}
	}
	pty, tty, err := openPTY()
	if err != nil {
		return nil, err
	}
	defer tty.Close()
	cmd := exec.Command("/proc/self/exe")
	cmd.Args = []string{shellArg0}
	cmd.ExtraFiles = []*os.File{tty}
	cmd.Stderr = os.Stderr
	cmd.Env = []string{"PATH=/bin", "HOME=/", "TERM=xterm-256color", "LANG=C.UTF-8", "USER=nas", "PAGER=less", "GOGC=off", "GOMAXPROCS=1",
		`PS1=\[\e[32m\]nas\[\e[0m\]:\w# `}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if hosted != nil {
		cmd.SysProcAttr.Cloneflags = syscall.CLONE_NEWNS
		cmd.Args = append(cmd.Args, strconv.Itoa(nasID))
	}
	if err := cmd.Start(); err != nil {
		pty.Close()
		return nil, err
	}
	s := newTermSession(pty, func() bool { return sysStr(termCgroup, "pids.current") > "1" }, func() { cmd.Process.Signal(syscall.SIGTERM) })
	go s.pump()
	go s.watch()
	go func() {
		cmd.Wait()
		time.Sleep(100 * time.Millisecond) // let pump send the last line first
		pty.Close()
		os.Remove(termCgroup)
		close(s.done)
	}()
	return s, nil
}

// shellMain sits between nasd and the shell: it collects processes the shell leaves behind and closes everything when the shell ends
func shellMain() {
	const tty = 3
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
	os.WriteFile("/proc/self/oom_score_adj", []byte("800"), 0644) // when memory runs out, it goes before plugins and the NAS
	syscall.Umask(0007)                                           // the same as files made by SMB
	dir := dataDir
	if !mounted(dataDir) {
		dir = "/"
	}
	killer, err := os.OpenFile(termCgroup+"/cgroup.kill", os.O_WRONLY, 0)
	inside, err2 := os.OpenFile(termCgroup+"/cgroup.procs", os.O_WRONLY, 0)
	_, own, _ := strings.Cut(sysStr("/proc/self/cgroup"), "0::")
	outside, err3 := os.OpenFile("/sys/fs/cgroup"+own+"/cgroup.procs", os.O_WRONLY, 0)
	if err := errors.Join(err, err2, err3); err != nil {
		logf("terminal: %v", err)
		os.Exit(1)
	}
	last, _ := strconv.Atoi(sysStr("/proc/sys/kernel/cap_last_cap"))
	caps := make([]uintptr, last+1)
	for i := range caps {
		caps[i] = uintptr(i)
	}
	if len(os.Args) == 2 { // on an existing Linux
		nasID, _ = strconv.Atoi(os.Args[1])
		runtime.LockOSThread() // the filter belongs to the thread, so start the shell from the same one
		if err := errors.Join(confineShell(), filterSyscalls()); err != nil {
			logf("terminal: %v", err)
			os.Exit(1)
		}
		caps = shellCaps
	}
	// The shell must begin inside the group. UseCgroupFD needs clone3, which the filter blocks, so go in, start it there and come out
	if _, err := inside.WriteString("0"); err != nil {
		logf("terminal: %v", err)
		os.Exit(1)
	}
	pid, err := syscall.ForkExec("/bin/busybox", []string{"-sh"}, &syscall.ProcAttr{Dir: dir, Env: os.Environ(), Files: []uintptr{tty, tty, tty},
		Sys: &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0,
			Credential: &syscall.Credential{Uid: uint32(nasID), Gid: uint32(nasID)}, AmbientCaps: caps}})
	_, out := outside.WriteString("0")
	if err := errors.Join(err, out); err != nil {
		logf("terminal: %v", err)
		os.Exit(1)
	}
	syscall.Close(tty)
	kill := func() { killer.Write([]byte("1")) }
	go func() { <-term; kill() }()
	for {
		switch p, err := syscall.Wait4(-1, nil, 0, nil); {
		case err == syscall.EINTR:
		case err != nil: // no children left
			os.Exit(0)
		case p == pid:
			kill()
		}
	}
}

// mounted tells whether a Btrfs is mounted there (its root is always number 256)
func mounted(dir string) bool {
	var a, b unix.Stat_t
	return unix.Stat(dir, &a) == nil && unix.Stat("/", &b) == nil && a.Dev != b.Dev && a.Ino == 256
}

// open returns a ticket for connecting to the open terminal, or starts one. Old tickets stop working
func (t *Terminal) open() (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.off {
		return "", errors.New("Shutting down")
	}
	if t.cur != nil {
		t.cur.touch()
		t.cur.ticket = rand.Text()
		return t.cur.ticket, nil
	}
	s, err := startShell()
	if err != nil {
		logf("terminal: %v", err)
		return "", errors.New("Can't open the terminal: " + err.Error())
	}
	t.cur = s
	go func() {
		<-s.done
		t.mu.Lock()
		if t.cur == s {
			t.cur = nil
		}
		t.mu.Unlock()
		s.mu.Lock()
		why := s.why
		s.mu.Unlock()
		s.kick(why)
	}()
	return s.ticket, nil
}

func (t *Terminal) find(ticket string) *termSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cur == nil || subtle.ConstantTimeCompare([]byte(t.cur.ticket), []byte(ticket)) != 1 {
		return nil
	}
	return t.cur
}

// lock cuts off the open page. The password is needed to come back. Running jobs go on
func (t *Terminal) lock() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cur != nil {
		t.cur.ticket = rand.Text()
		t.cur.kick(termLogin)
	}
}

// close stops everything in the terminal and waits for it. final means it can't open again, because the disks are being unmounted
func (t *Terminal) close(final bool) {
	t.mu.Lock()
	s := t.cur
	t.off = t.off || final
	t.mu.Unlock()
	if s == nil {
		return
	}
	s.stop()
	select {
	case <-s.done:
	case <-time.After(5 * time.Second):
		logf("terminal: could not stop")
	}
}

// ---- HTTP ----

type termInput struct {
	Ticket string `json:"ticket"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
	Shown  int    `json:"shown"`
}

func (a *App) terminalRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /admin/terminal", func(w http.ResponseWriter, r *http.Request) {
		if a.toHTTPS(w, r) {
			return
		}
		if !a.authed(r) {
			http.Redirect(w, r, "/admin", http.StatusFound)
			return
		}
		// old Safari doesn't count WebSocket as 'self'. The host name was checked in guard
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self' ws://"+
			r.Host+" wss://"+r.Host+"; frame-ancestors 'none'; form-action 'none'; base-uri 'none'")
		warn := "Commands here have full rights on this machine. Nothing asks for confirmation, and a typing mistake can erase all data"
		if hosted != nil {
			warn = "Commands here can change and delete every file in the shares without asking, but can't touch the rest of this Linux machine"
		}
		w.Write(bytes.Replace(webPage("terminal", terminalHTML, pageLang(w)), []byte("{{warn}}"), []byte(tr(pageLang(w), warn)), 1))
	})
	m.HandleFunc("GET /admin/xterm.js", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			fail(w, "gzip is required", http.StatusNotAcceptable)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Content-Encoding", "gzip")
		h.Set("Cache-Control", "private, max-age=86400")
		w.Write(xtermJS)
	})
	m.HandleFunc("POST /api/terminal", func(w http.ResponseWriter, r *http.Request) {
		q, ok := a.readBody(w, r, false)
		if !ok {
			return
		}
		if !a.checkAdmin(q.Password) {
			reply(w, nil, errors.New("Wrong password"))
			return
		}
		ticket, err := a.terminal.open()
		if err == nil {
			logf("terminal opened from %s", r.RemoteAddr)
		}
		reply(w, map[string]string{"ticket": ticket}, err)
	})
	m.HandleFunc("POST /api/terminal/close", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := a.readBody(w, r, false); ok {
			a.terminal.close(false)
			reply(w, map[string]bool{"ok": true}, nil)
		}
	})
	m.HandleFunc("GET /api/terminal", a.terminalSocket)
}

// terminalSocket: text messages are control commands (JSON), binary ones are typed keys. The first message must have a ticket
func (a *App) terminalSocket(w http.ResponseWriter, r *http.Request) {
	if !a.authed(r) {
		fail(w, "Please sign in", http.StatusUnauthorized)
		return
	}
	c, err := websocket.Accept(w, r, nil) // refuses the Origin of other websites itself
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	first, stop := context.WithTimeout(ctx, 10*time.Second)
	_, b, err := c.Read(first)
	stop()
	var q termInput
	if err != nil || json.Unmarshal(b, &q) != nil {
		return
	}
	s := a.terminal.find(q.Ticket)
	if s == nil {
		c.Close(websocket.StatusNormalClosure, termEnded)
		return
	}
	s.resize(q.Cols, q.Rows)
	s.attach(c)
	defer s.detach(c, termEnded)
	if q.Rows > 1 && s.busy() { // change the size for a moment, so full-screen programs such as vi and top draw again
		s.resize(q.Cols, q.Rows-1)
		time.AfterFunc(100*time.Millisecond, func() { s.resize(q.Cols, q.Rows) })
	}

	go func() { // phones that dropped silently and expired sessions
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Second):
			}
			if !a.authed(r) {
				s.detach(c, termLogin)
				return
			}
			p, stop := context.WithTimeout(ctx, 20*time.Second)
			err := c.Ping(p)
			stop()
			if err != nil {
				c.CloseNow()
				return
			}
		}
	}()
	for {
		t, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		if t == websocket.MessageBinary {
			s.touch()
			if _, err := s.pty.Write(b); err != nil {
				return
			}
			continue
		}
		var q termInput
		if json.Unmarshal(b, &q) == nil {
			s.shown(q.Shown)
			s.resize(q.Cols, q.Rows)
		}
	}
}
