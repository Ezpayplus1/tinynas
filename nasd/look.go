package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// The name of the NAS, and the part of the pages that lets everyone choose their own look

const defaultName = "TinyNAS"

// lookJS keeps colors, sections and themes in each person's browser. The NAS doesn't know about them
//
//go:embed web/look.js
var lookJS []byte

func init() { indexHTML, filesHTML = withLook(indexHTML), withLook(filesHTML) }

func withLook(page []byte) []byte { return bytes.Replace(page, []byte("/*look.js*/"), lookJS, 1) }

// dress puts the name into a page
func (c Config) dress(page []byte) []byte {
	name := c.name()
	js, _ := json.Marshal(name) // also escapes <
	return []byte(strings.NewReplacer("<title>TinyNAS<", "<title>"+html.EscapeString(name)+"<", `-title" content="TinyNAS"`, `-title" content="`+html.EscapeString(name)+`"`,
		"/*name*/", "NAS="+string(js)+",").Replace(string(page)))
}

// ---- the name ----

func (c Config) name() string {
	if c.Name == "" {
		return defaultName
	}
	return c.Name
}

func (c *Config) setName(s string) error {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 30 || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsGraphic(r) && r != '\u200d' }) {
		return errors.New("The name can be at most 30 characters, in one line")
	}
	if c.Name = s; s == defaultName {
		c.Name = ""
	}
	return nil
}

var (
	lanNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,13}[a-z0-9])?$`) // SMB allows 15
	nasName   atomic.Pointer[string]                                       // the name now, for places that don't see the settings
)

// lanName is the name for the home network. Names that can't be used there, such as Thai ones, leave it as it was
func lanName(name string) string {
	n := strings.Join(strings.Fields(strings.ToLower(name)), "-")
	if !lanNameRe.MatchString(n) || !strings.ContainsFunc(n, unicode.IsLetter) || n == "localhost" {
		return "tinynas"
	}
	return n
}

func lanNameNow() string {
	if n := nasName.Load(); n != nil {
		return lanName(*n)
	}
	return lanName("")
}

// signed puts the NAS's name before the title of a notification, for people with more than one
func signed(title string) string {
	n := nasName.Load()
	if n == nil || *n == "" {
		return title
	}
	if title == defaultName {
		return *n
	}
	return *n + ": " + title
}

func (a *App) hostOK(h string) bool {
	return hostOK(h, a.vpn.status().Name, lanName(a.config().Name))
}

func (a *App) lookRoutes(post func(string, bool, func(http.ResponseWriter, req) error), locked func(func(req) error) func(http.ResponseWriter, req) error) {
	post("name", false, locked(func(q req) error {
		return a.update(false, func(c *Config) error { return c.setName(q.Name) })
	}))
}
