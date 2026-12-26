// Package host คือสิ่งที่ปลั๊กอินใช้คุยกับ TinyNAS ภาษาอื่นทำเองได้ ดู docs/PLUGINS.md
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
	Docker   *Docker           `json:"docker"` // nil ถ้าไม่ได้ขอสิทธิ์ docker หรือ TinyNAS เก่ากว่า 0.11
}

type Docker struct {
	Own    bool   `json:"own"`    // ปลั๊กอินต้องเปิด dockerd เอง ไม่อย่างนั้นใช้ของเครื่องที่ /run/docker.sock
	Data   string `json:"data"`   // ที่เก็บของปลั๊กอิน มองจาก dockerd
	Shares string `json:"shares"` // โฟลเดอร์รวมของแชร์ มองจาก dockerd
	UID    int    `json:"uid"`    // เจ้าของไฟล์ในแชร์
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
		log.Fatal("อ่านค่าไม่ได้: ", err)
	}
	return c
}

// Serve เปิดหน้าเว็บบน socket ที่ TinyNAS ส่งต่อมาให้ และปิดอย่างเรียบร้อยเมื่อถูกสั่งหยุด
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

// Status แสดงในหน้าผู้ดูแล ระดับ error จะส่งแจ้งเตือนไปมือถือด้วย
func Status(level, format string, a ...any) {
	StatusPorts(level, fmt.Sprintf(format, a...), nil)
}

// StatusPorts บอกด้วยว่าคอนเทนเนอร์เปิดพอร์ตไหนอยู่ เช่น "8096/tcp" ใช้ได้เฉพาะปลั๊กอินที่มีสิทธิ์ docker
func StatusPorts(level, text string, ports []string) {
	statusMu.Lock()
	defer statusMu.Unlock()
	p := os.Getenv("TINYNAS_STATUS")
	b, _ := json.Marshal(map[string]any{"level": level, "text": text, "ports": ports})
	if err := os.WriteFile(p+".new", b, 0600); err == nil {
		os.Rename(p+".new", p)
	}
}

// User คืนชื่อผู้ใช้ที่ TinyNAS ตรวจรหัสแล้ว และแชร์ที่คนนั้นมีสิทธิ์ ใช้กับ "auth": "user"
func User(r *http.Request) (name string, shares []string) {
	s, err := url.QueryUnescape(r.Header.Get("X-Tinynas-Shares"))
	if err != nil || json.Unmarshal([]byte(s), &shares) != nil {
		return "", nil
	}
	return r.Header.Get("X-Tinynas-User"), shares
}
