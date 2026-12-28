// Package host is what plugins use to talk to TinyNAS. Other languages can do it themselves, see docs/PLUGINS.md
package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type Share struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Mode string `json:"mode"`
}

type Config struct {
	Settings map[string]string `json:"settings"`
	Shares   []Share           `json:"shares"`
	Docker   *Docker           `json:"docker"` // nil if the docker right wasn't asked for or TinyNAS is older than 0.11
}

type Docker struct {
	Own    bool   `json:"own"`    // the plugin must start dockerd itself, otherwise use the machine's at /run/docker.sock
	Data   string `json:"data"`   // the plugin's storage as dockerd sees it
	Shares string `json:"shares"` // the folder with all shares as dockerd sees it
	UID    int    `json:"uid"`    // owner of the files in shares
}

func (c Config) Bool(key string) bool { return c.Settings[key] == "true" }

func (c Config) Int(key string) int {
	n, _ := strconv.Atoi(c.Settings[key])
	return n
}

func Load() (c Config) {
	log.SetFlags(0)
	b, err := os.ReadFile(os.Getenv("TINYNAS_CONFIG"))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		log.Fatal("can't read the settings: ", err)
	}
	return c
}

// Serve opens the web page on the socket TinyNAS connects to, and closes properly when told to stop
func Serve(h http.Handler) error {
	p := os.Getenv("TINYNAS_SOCKET")
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	l, err := net.Listen("unix", p)
	if err != nil {
		return err
	}
	s := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-Stop()
		s.Close()
	}()
	if err := s.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func Stop() <-chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT)
	return c
}

var statusMu sync.Mutex

// Status is shown in the admin page. The level error also sends a notification to phones
func Status(level, format string, a ...any) {
	StatusPorts(level, fmt.Sprintf(format, a...), nil)
}

// StatusPorts also tells which ports containers have open, such as "8096/tcp". Only for plugins with the docker right
func StatusPorts(level, text string, ports []string) {
	statusMu.Lock()
	defer statusMu.Unlock()
	p := os.Getenv("TINYNAS_STATUS")
	b, _ := json.Marshal(map[string]any{"level": level, "text": text, "ports": ports})
	if err := os.WriteFile(p+".new", b, 0600); err == nil {
		os.Rename(p+".new", p)
	}
}

// User returns the user name whose password TinyNAS checked, and the shares that person may use. For "auth": "user"
func User(r *http.Request) (name string, shares []string) {
	s, err := url.QueryUnescape(r.Header.Get("X-Tinynas-Shares"))
	if err != nil || json.Unmarshal([]byte(s), &shares) != nil {
		return "", nil
	}
	return r.Header.Get("X-Tinynas-User"), shares
}
