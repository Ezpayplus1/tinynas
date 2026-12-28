package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestKeepTail(t *testing.T) {
	var b []byte
	for i := range 1000 {
		b = keepTail(b, []byte(strings.Repeat("ก", i%7)+"\n"), 400)
		if len(b) > 400 {
			t.Fatal("over the limit", len(b))
		}
	}
	if !strings.HasPrefix(string(b), "ก") && b[0] != '\n' || !bytes.HasSuffix(b, []byte("\n")) {
		t.Fatalf("must start at the beginning of a line: %q", b[:8])
	}
	if b := keepTail(nil, bytes.Repeat([]byte("x"), 1000), 400); len(b) != 300 { // must be able to cut even without a single new line
		t.Fatal(len(b))
	}
}

// fakeTerminal uses pipes instead of a shell: typed text comes out of in, command output goes into out
func fakeTerminal(t *testing.T, a *App) (s *termSession, out *os.File) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s = newTermSession(r, func() bool { return false }, func() {})
	a.terminal.cur = s
	go s.pump()
	t.Cleanup(func() { w.Close(); r.Close() })
	return s, w
}

func dialTerm(t *testing.T, srv *httptest.Server, cookie, origin, ticket string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := map[string][]string{"Cookie": {cookie}}
	if origin != "" {
		h["Origin"] = []string{origin}
	}
	c, _, err := websocket.Dial(ctx, srv.URL+"/api/terminal", &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { c.CloseNow() })
	c.SetReadLimit(1 << 20)
	b, _ := json.Marshal(termInput{Ticket: ticket, Cols: 80, Rows: 24})
	return c, c.Write(ctx, websocket.MessageText, b)
}

func readTerm(t *testing.T, c *websocket.Conn) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		var ce websocket.CloseError
		if errors.As(err, &ce) {
			return "", ce.Reason
		}
		t.Fatal(err)
	}
	return string(b), ""
}

func TestTerminalSocket(t *testing.T) {
	a := newApp()
	a.sessions["tok"] = time.Now().Add(time.Hour)
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	s, out := fakeTerminal(t, a)

	if _, err := dialTerm(t, srv, "s=wrong", "", s.ticket); err == nil {
		t.Fatal("connected without signing in")
	}
	if _, err := dialTerm(t, srv, "s=tok", "http://evil.example", s.ticket); err == nil {
		t.Fatal("another website could connect")
	}
	c, err := dialTerm(t, srv, "s=tok", srv.URL, "guess")
	if err != nil {
		t.Fatal(err)
	}
	if _, why := readTerm(t, c); why != termEnded {
		t.Fatal("connected with a wrong ticket", why)
	}

	out.WriteString("before\n")
	time.Sleep(50 * time.Millisecond)
	c1, err := dialTerm(t, srv, "s=tok", srv.URL, s.ticket)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := readTerm(t, c1); b != "\x1bcbefore\n" {
		t.Fatalf("%q", b)
	}
	out.WriteString("live\n")
	if b, _ := readTerm(t, c1); b != "live\n" {
		t.Fatalf("%q", b)
	}
	c2, err := dialTerm(t, srv, "s=tok", srv.URL, s.ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, why := readTerm(t, c1); why != termMoved {
		t.Fatal("the old page must be replaced", why)
	}
	if b, _ := readTerm(t, c2); b != "\x1bcbefore\nlive\n" {
		t.Fatalf("text missing or repeated %q", b)
	}

	old := s.ticket
	a.dropSessions()
	if _, why := readTerm(t, c2); why != termLogin || a.terminal.find(old) != nil {
		t.Fatal("still connected after signing out", why)
	}
}

func TestTerminalFlow(t *testing.T) {
	a := newApp()
	a.sessions["tok"] = time.Now().Add(time.Hour)
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	s, out := fakeTerminal(t, a)
	c, err := dialTerm(t, srv, "s=tok", "", s.ticket)
	if err != nil {
		t.Fatal(err)
	}
	readTerm(t, c)
	const total = 4 << 20
	wrote := make(chan bool)
	go func() {
		b := bytes.Repeat([]byte("0123456789abcde\n"), 1024)
		for range total / len(b) {
			out.Write(b)
		}
		close(wrote)
	}()
	got, shown := 0, 0
	for got <= termWindow {
		b, _ := readTerm(t, c)
		got += len(b)
	}
	select { // not reported as shown yet, so the command must be slowed down
	case <-wrote:
		t.Fatal("sends ahead without a limit")
	case <-time.After(200 * time.Millisecond):
	}
	for got < total {
		m, _ := json.Marshal(termInput{Shown: got - shown})
		shown = got
		if err := c.Write(context.Background(), websocket.MessageText, m); err != nil {
			t.Fatal(err)
		}
		b, _ := readTerm(t, c)
		got += len(b)
	}
	if got != total {
		t.Fatal(got)
	}
	c.CloseNow() // the page is closed, the command must not hang
	time.Sleep(50 * time.Millisecond)
	done := make(chan bool)
	go func() { out.Write(bytes.Repeat([]byte("x\n"), termWindow)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stuck when nobody has the page open")
	}
}

func TestTerminalIdle(t *testing.T) {
	busy := true
	s := newTermSession(nil, func() bool { return busy }, nil)
	s.used = time.Now().Add(-time.Hour)
	if s.idle(termIdle) {
		t.Fatal("a job is running, must not close")
	}
	busy = false
	if !s.idle(termIdle) {
		t.Fatal("must close after long without use")
	}
	s.touch()
	if s.idle(termIdle) {
		t.Fatal("just typed, must not close")
	}
}

func TestTerminalNeedsPassword(t *testing.T) {
	a := newApp()
	a.cfg.setAdmin("admin-pass-1")
	a.sessions["tok"] = time.Now().Add(time.Hour)
	for _, c := range []struct {
		cookie, body string
		want         int
	}{{"", `{"password":"admin-pass-1"}`, 401}, {"s=tok", `{"password":"wrong-pass"}`, 400}, {"s=tok", `{}`, 400}} {
		r := httptest.NewRequest("POST", "http://192.168.1.5/api/terminal", strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Cookie", c.cookie)
		w := httptest.NewRecorder()
		if a.handler().ServeHTTP(w, r); w.Code != c.want || a.terminal.cur != nil {
			t.Errorf("%+v got %d", c, w.Code)
		}
	}
}
