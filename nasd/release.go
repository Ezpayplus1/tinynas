package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Signatures of released files, and looking for new versions.
// Only the person who makes releases has the private key (build/sign.go). The program only has the public key, built in from build/release.pub.
// Unsigned files can still be installed, but need the admin password. Files with a wrong signature are always refused

var (
	releaseKey  string // base64
	releaseBase = "https://github.com/Ezpayplus1/tinynas/releases/latest/download/"
)

const (
	catalogName  = "tinynas.json"
	catalogMax   = 256 << 10
	releaseEvery = 24 * time.Hour
)

// checkSig returns signed=false when there is no signature, or when this program was built without a key
func checkSig(msg, sig string) (signed bool, err error) {
	if sig == "" || releaseKey == "" {
		return false, nil
	}
	key, err := base64.StdEncoding.DecodeString(releaseKey)
	s, err2 := base64.StdEncoding.DecodeString(sig)
	if err != nil || err2 != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, []byte(msg), s) {
		return false, errors.New("The signature is not valid. This file may have been changed, so it was not installed")
	}
	return true, nil
}

func (s SlotInfo) signedText() string {
	t := "tinynas-update\n" + s.Name + "\n" + s.Arch + "\n" + s.Version + "\n"
	for _, n := range slices.Sorted(maps.Keys(s.Files)) {
		t += n + " " + s.Files[n] + "\n"
	}
	return t
}

func runSignedText(version, sum string) string {
	return "tinynas-run\n" + version + "\n" + sum + "\n"
}

// ---- list of the latest versions ----

type releaseFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type releasePlugin struct {
	ID      string                       `json:"id"`
	Name    string                       `json:"name"`
	Version string                       `json:"version"`
	About   string                       `json:"about"`
	I18n    map[string]map[string]string `json:"i18n,omitempty"`
	File    releaseFile                  `json:"file"`
}

type catalog struct {
	Version string          `json:"version"`
	Update  releaseFile     `json:"update"`
	Linux   releaseFile     `json:"linux"`
	Plugins []releasePlugin `json:"plugins"`
}

var fileNameRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,99}$`)

func (f releaseFile) ok() bool {
	b, err := hex.DecodeString(f.SHA256)
	return fileNameRe.MatchString(f.Name) && f.Size > 0 && err == nil && len(b) == 32
}

func parseCatalog(b []byte, sig string) (c catalog, err error) {
	signed, err := checkSig("tinynas-catalog\n"+string(b), strings.TrimSpace(sig))
	if err != nil || !signed {
		return c, errors.New("The update list has no valid signature")
	}
	if json.Unmarshal(b, &c) != nil || !versionRe.MatchString(c.Version) || !c.Update.ok() || !c.Linux.ok() ||
		slices.ContainsFunc(c.Plugins, func(p releasePlugin) bool { return !pluginIDRe.MatchString(p.ID) || !p.File.ok() }) {
		return c, errors.New("Can't read the update list")
	}
	return c, nil
}

// newer compares only the numbers before a dash, so 0.13.0-test equals 0.13.0
func newer(a, b string) bool {
	num := func(s string) (out []int) {
		s, _, _ = strings.Cut(s, "-")
		for f := range strings.SplitSeq(s, ".") {
			n, _ := strconv.Atoi(f)
			out = append(out, n)
		}
		return
	}
	return slices.Compare(num(a), num(b)) > 0
}

type Release struct {
	mu      sync.Mutex
	last    catalog
	checked time.Time
	err     string
	job     string // what is downloading: system or a plugin id
	got     int64
	size    int64
	cancel  context.CancelFunc
}

var releaseHTTP = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DisableKeepAlives: true, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second}}

func fetchRelease(ctx context.Context, name string) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, "GET", releaseBase+name, nil)
	if err != nil {
		return nil, err
	}
	r.Header.Set("User-Agent", "TinyNAS") // doesn't tell the version or who this machine is
	resp, err := releaseHTTP.Do(r)
	if err != nil {
		return nil, errors.New("Can't reach the update files online. Try again later")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, errors.New("There is no update list to check yet")
		}
		return nil, fmt.Errorf("The download server answered %d", resp.StatusCode)
	}
	return resp, nil
}

func (l *Release) check() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	get := func(name string) ([]byte, error) {
		resp, err := fetchRelease(ctx, name)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, catalogMax+1))
		if err != nil || len(b) > catalogMax {
			return nil, errors.New("Can't read the update list")
		}
		return b, nil
	}
	b, err := get(catalogName)
	var sig []byte
	if err == nil {
		sig, err = get(catalogName + ".sig")
	}
	var c catalog
	if err == nil {
		c, err = parseCatalog(b, string(sig))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = ""
	if err != nil {
		l.err = err.Error()
		return err
	}
	l.last, l.checked = c, time.Now()
	return nil
}

func (l *Release) run(a *App) {
	for wait := 3 * time.Minute; ; {
		time.Sleep(wait)
		if wait = time.Hour; a.closing.Load() || a.config().NoCheck {
			continue
		}
		l.mu.Lock()
		due := l.checked.IsZero() || time.Since(l.checked) >= releaseEvery
		l.mu.Unlock()
		if due {
			l.check()
		}
	}
}

func (l *Release) get() catalog {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

func (a *App) releaseAlerts() []Alert {
	if v := a.release.get().Version; v != "" && !a.config().NoCheck && newer(v, version) {
		return []Alert{{Key: "release/" + v, Title: "A new TinyNAS version is available", Text: "Version " + v + " is ready to install from the admin page"}}
	}
	return nil
}

// verifiedBody counts progress and the hash while the installer reads. verify reads the rest and compares with the signed list
type verifiedBody struct {
	r    io.Reader
	h    hash.Hash
	want string
	n    int64
	l    *Release
}

func (v *verifiedBody) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	v.h.Write(p[:n])
	v.n += int64(n)
	v.l.mu.Lock()
	v.l.got = v.n
	v.l.mu.Unlock()
	return n, err
}

func (v *verifiedBody) verify() error {
	if _, err := io.Copy(io.Discard, v); err != nil || hex.EncodeToString(v.h.Sum(nil)) != v.want {
		return errors.New("The downloaded file doesn't match what the publisher signed. Try again")
	}
	return nil
}

// verifyBody is used before a file goes to its real place. Files uploaded by people have no list to compare with
func verifyBody(r io.Reader) error {
	if v, ok := r.(interface{ verify() error }); ok {
		return v.verify()
	}
	return nil
}

// install downloads and feeds the normal receiver directly, so no temporary space is needed
func (l *Release) install(what string, f releaseFile, receive func(io.Reader, int64) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	l.mu.Lock()
	if l.job != "" {
		l.mu.Unlock()
		return errors.New("Another file is being downloaded. Wait for it to finish first")
	}
	l.job, l.got, l.size, l.cancel = what, 0, f.Size, cancel
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.job, l.cancel = "", nil
		l.mu.Unlock()
	}()
	resp, err := fetchRelease(ctx, f.Name)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	stall := time.AfterFunc(2*time.Minute, cancel) // a connection that went silent
	defer stall.Stop()
	v := &verifiedBody{r: &aliveReader{io.LimitReader(resp.Body, f.Size), stall}, h: sha256.New(), want: f.SHA256, l: l}
	err = receive(v, f.Size)
	if ctx.Err() != nil {
		return errors.New("The download was stopped. Nothing changed")
	}
	return err
}

type aliveReader struct {
	r io.Reader
	t *time.Timer
}

func (a *aliveReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.t.Reset(2 * time.Minute)
	}
	return n, err
}

func (l *Release) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancel != nil {
		l.cancel()
	}
}

func (l *Release) status(c Config, lang string) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := map[string]any{"auto": !c.NoCheck, "error": l.err, "job": l.job, "got": l.got, "size": l.size, "can": hosted == nil || hostUpdatable()}
	if l.last.Version != "" {
		m["latest"], m["newer"], m["checked"] = l.last.Version, newer(l.last.Version, version), l.checked.Unix()
		type item struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Version string `json:"version"`
			About   string `json:"about"`
			Size    int64  `json:"size"`
		}
		items := []item{}
		for _, p := range l.last.Plugins {
			say := pluginPhrases(lang, p.I18n)
			items = append(items, item{p.ID, say.tr(p.Name), p.Version, say.tr(p.About), p.File.Size})
		}
		slices.SortFunc(items, func(a, b item) int { return cmp.Compare(a.ID, b.ID) })
		m["plugins"] = items
	}
	return m
}

func (a *App) releaseRoutes(post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	post("release/check", false, func(http.ResponseWriter, req) error { return a.release.check() })
	post("release/auto", false, locked(func(q req) error {
		return a.saveOnly(func(c *Config) error { c.NoCheck = !q.Enabled; return nil })
	}))
	post("release/cancel", false, func(http.ResponseWriter, req) error { a.release.stop(); return nil })
	post("release/install", false, func(w http.ResponseWriter, q req) error {
		http.NewResponseController(w).SetWriteDeadline(time.Now().Add(2*time.Hour + time.Minute))
		if err := a.release.check(); err != nil { // the server only has the files of the newest release, a list from yesterday may point to files that are gone
			return err
		}
		c := a.release.get()
		if q.Name == "" {
			f := c.Update
			if hosted != nil {
				if f = c.Linux; !hostUpdatable() {
					return errors.New("Updates from the web page are turned off on this machine")
				}
			}
			if !newer(c.Version, version) {
				return errors.New("You already have the latest version")
			}
			return a.release.install("system", f, func(r io.Reader, n int64) error { _, err := a.receiveUpdate(r, n); return err })
		}
		i := slices.IndexFunc(c.Plugins, func(p releasePlugin) bool { return p.ID == q.Name })
		if i < 0 {
			return errors.New("This plugin can't be found")
		}
		return a.release.install(q.Name, c.Plugins[i].File, func(r io.Reader, n int64) error { _, err := a.receivePlugin(r, n); return err })
	})
}
