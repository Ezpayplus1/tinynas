package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"
	"time"

	"tinynas-plugins/host"
)

// restic does all the hard work: encryption, removing duplicates and talking to the destination. This part only calls it and reads the results

const hostTag = "tinynas"

type restic struct {
	bin    string
	dest   *url.URL
	env    []string
	shares []string // path in the plugin's box
	keep   [3]int
}

func newRestic(c host.Config) (r restic, err error) {
	u, err := url.Parse(strings.TrimSpace(c.Settings["url"]))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return r, errors.New("The destination must start with https:// or http:// and contain no password")
	}
	r.bin, r.dest = "/app/bin/restic", u
	r.env = append(os.Environ(), "RESTIC_PASSWORD="+c.Settings["password"], "RESTIC_CACHE_DIR=/data/cache", "RESTIC_PROGRESS_FPS=0.5")
	user, secret := c.Settings["user"], c.Settings["secret"]
	switch c.Settings["kind"] {
	case "s3":
		if strings.Trim(u.Path, "/") == "" {
			return r, errors.New("An S3 address must end with a bucket name")
		}
		if user == "" || secret == "" {
			return r, errors.New("Enter the Key ID and Secret key of the destination")
		}
		r.env = append(r.env, "RESTIC_REPOSITORY=s3:"+u.String(), "AWS_ACCESS_KEY_ID="+user, "AWS_SECRET_ACCESS_KEY="+secret)
	case "rest":
		if !strings.HasSuffix(u.Path, "/") {
			u.Path += "/"
		}
		r.env = append(r.env, "RESTIC_REPOSITORY=rest:"+u.String(), "RESTIC_REST_USERNAME="+user, "RESTIC_REST_PASSWORD="+secret)
	default:
		return r, errors.New("Choose the kind of destination")
	}
	for _, s := range c.Shares {
		r.shares = append(r.shares, s.Path)
	}
	r.keep = [3]int{c.Int("daily"), c.Int("weekly"), c.Int("monthly")}
	return r, nil
}

type exitError struct {
	code int
	text string
}

func (e exitError) Error() string {
	switch e.code {
	case 11:
		return "The destination is locked by another job"
	case 12:
		return "The encryption password doesn't match the one from the first backup"
	}
	if e.text == "" {
		return fmt.Sprintf("restic stopped with code %d", e.code)
	}
	return e.text
}

func exitCode(err error) int {
	var e exitError
	if errors.As(err, &e) {
		return e.code
	}
	return -1
}

// run calls restic and gives its output to line, line by line. Error messages end up in error
func (r restic) run(ctx context.Context, line func([]byte), args ...string) error {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Env = r.env
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) } // so it unlocks the destination before ending
	cmd.WaitDelay = 8 * time.Second
	var bad bytes.Buffer
	cmd.Stderr = &tail{b: &bad}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	br := bufio.NewReaderSize(out, 64<<10)
	for {
		b, err := br.ReadBytes('\n')
		if len(b) > 0 && line != nil {
			line(b)
		}
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	if ctx.Err() != nil {
		return errors.New("Stopped halfway")
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return exitError{ee.ExitCode(), lastMessage(bad.String())}
	}
	return err
}

type tail struct{ b *bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	if t.b.Len() > 16<<10 {
		t.b.Next(t.b.Len() - 8<<10)
	}
	return t.b.Write(p)
}

// lastMessage takes the message from restic's JSON if there is one, otherwise the last line
func lastMessage(s string) (out string) {
	for _, l := range strings.Split(s, "\n") {
		var m struct {
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(l), &m) == nil && m.Message+m.Error.Message != "" {
			out = m.Message + m.Error.Message
		} else if l = strings.TrimSpace(l); l != "" && l[0] != '{' {
			out = l
		}
	}
	if r := []rune(out); len(r) > 300 {
		out = string(r[:300])
	}
	return strings.TrimPrefix(out, "Fatal: ")
}

type summary struct {
	Type     string  `json:"message_type"`
	Percent  float64 `json:"percent_done"`
	New      int     `json:"files_new"`
	Changed  int     `json:"files_changed"`
	Added    uint64  `json:"data_added_packed"`
	Files    int     `json:"total_files_processed"`
	Bytes    uint64  `json:"total_bytes_processed"`
	Snapshot string  `json:"snapshot_id"`
}

var reachPause = 3 * time.Second

// reach checks that the destination answers before calling restic, because restic silently tries again for up to 15 minutes,
// and someone who typed a wrong address should know the first time
func (r restic) reach(ctx context.Context) (err error) {
	if r.dest == nil {
		return nil // local storage, only used in tests
	}
	host, port := r.dest.Hostname(), r.dest.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[r.dest.Scheme]
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return errors.New("Stopped halfway")
			case <-time.After(reachPause):
			}
		}
		var c net.Conn
		if r.dest.Scheme == "https" {
			c, err = (&tls.Dialer{NetDialer: &d}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		} else {
			c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		}
		if err == nil {
			c.Close()
			return nil
		}
	}
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &cert):
		return fmt.Errorf("The destination's certificate is not valid: %w", cert.Err)
	case errors.As(err, &dns) && dns.IsNotFound:
		return fmt.Errorf("The destination address %s can't be found. Check the spelling", host)
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("The destination %s refused the connection. Check the address and port", net.JoinHostPort(host, port))
	}
	return fmt.Errorf("Can't reach the destination %s. Check the internet connection and the address", host)
}

// ensure prepares the storage at the destination. It is only created when the destination clearly says there is none
func (r restic) ensure(ctx context.Context) error {
	if err := r.reach(ctx); err != nil {
		return err
	}
	err := r.run(ctx, nil, "cat", "config", "--no-lock")
	if exitCode(err) == 10 {
		return r.run(ctx, nil, "init")
	}
	return err
}

// backup returns partial when it worked but some files couldn't be read
func (r restic) backup(ctx context.Context, progress func(float64)) (sum summary, partial bool, err error) {
	if err := r.ensure(ctx); err != nil {
		return sum, false, err
	}
	r.run(ctx, nil, "unlock") // only removes locks left by a power cut
	args := append([]string{"backup", "--json", "--host", hostTag, "--exclude", ".tinynas-upload-*"}, r.shares...)
	err = r.run(ctx, func(b []byte) {
		var m summary
		if json.Unmarshal(b, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			progress(m.Percent)
		case "summary":
			sum = m
		}
	}, args...)
	if exitCode(err) == 3 && sum.Snapshot != "" {
		return sum, true, nil
	}
	return sum, false, err
}

// forget deletes old backups as set, and always keeps the last 3 even if everything is set to zero
func (r restic) forget(ctx context.Context, prune bool) error {
	args := []string{"forget", "--host", hostTag, "--group-by", "host", "--keep-last", "3"}
	for i, f := range []string{"--keep-daily", "--keep-weekly", "--keep-monthly"} {
		if r.keep[i] > 0 {
			args = append(args, f, fmt.Sprint(r.keep[i]))
		}
	}
	if prune {
		args = append(args, "--prune")
	}
	return r.run(ctx, nil, args...)
}

// check takes no lock, because locks can never be deleted at some append-only destinations. Only one job runs at a time anyway
func (r restic) check(ctx context.Context) error { return r.run(ctx, nil, "check", "--no-lock") }

type snapshot struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Paths []string  `json:"paths"`
}

func (r restic) snapshots(ctx context.Context) (out []snapshot, err error) {
	if err := r.reach(ctx); err != nil {
		return nil, err
	}
	out = []snapshot{}
	var b bytes.Buffer
	if err := r.run(ctx, func(l []byte) { b.Write(l) }, "snapshots", "--json", "--no-lock", "--host", hostTag); err != nil {
		return nil, err
	}
	return out, json.Unmarshal(b.Bytes(), &out)
}

type node struct {
	Struct string    `json:"struct_type"`
	Name   string    `json:"name"`
	Type   string    `json:"type"`
	Path   string    `json:"path"`
	Size   uint64    `json:"size"`
	Time   time.Time `json:"mtime"`
}

const listMax = 2000

func (r restic) ls(ctx context.Context, snap, dir string) (out []node, more bool, err error) {
	if err := r.reach(ctx); err != nil {
		return nil, false, err
	}
	out = []node{}
	err = r.run(ctx, func(b []byte) {
		var n node
		if json.Unmarshal(b, &n) != nil || n.Struct != "node" || path.Dir(n.Path) != dir {
			return
		}
		if len(out) == listMax {
			more = true
			return
		}
		out = append(out, n)
	}, "ls", "--json", "--no-lock", snap, dir)
	return
}

// restore puts files in dst, which must be a new folder, so nothing can be overwritten
func (r restic) restore(ctx context.Context, snap, p string, dir bool, dst string) error {
	if err := r.reach(ctx); err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0770); err != nil {
		return err
	}
	from, args := p, []string(nil)
	if !dir { // restic restores folders, so a single file needs a name filter
		from = path.Dir(p)
		args = []string{"--include", "/" + strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(path.Base(p))}
	}
	err := r.run(ctx, nil, append([]string{"restore", snap + ":" + from, "--target", dst, "--no-lock"}, args...)...)
	if err != nil {
		os.Remove(dst) // only deleted when empty. A partial restore is kept
	}
	return err
}
