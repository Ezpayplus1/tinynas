package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// engineAPI คุยกับ dockerd ทาง unix socket ใช้แค่ไม่กี่คำสั่ง จึงไม่ต้องพาไลบรารีของ Docker มาทั้งชุด
type engineAPI struct{ c *http.Client }

var errNoDocker = errors.New("ติดต่อ Docker ไม่ได้")

func newAPI(path string) *engineAPI {
	return &engineAPI{&http.Client{Transport: &http.Transport{DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}}}
}

func (d *engineAPI) open(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	kind := "application/json"
	switch b := body.(type) {
	case nil:
	case io.Reader:
		rd, kind = b, "application/x-tar"
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(j)
	}
	q, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, rd)
	if err != nil {
		return nil, err
	}
	if rd != nil {
		q.Header.Set("Content-Type", kind)
	}
	r, err := d.c.Do(q)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("Docker ใช้เวลานานเกินไป")
		}
		return nil, errNoDocker
	}
	if r.StatusCode >= 400 {
		defer r.Body.Close()
		var e struct {
			Message string `json:"message"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&e)
		if e.Message == "" {
			e.Message = r.Status
		}
		return nil, errors.New(e.Message)
	}
	return r, nil
}

func (d *engineAPI) call(ctx context.Context, method, path string, body, out any) error {
	r, err := d.open(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if out == nil {
		_, err = io.Copy(io.Discard, r.Body)
		return err
	}
	return json.NewDecoder(r.Body).Decode(out)
}

type container struct {
	ID     string `json:"Id"`
	Names  []string
	Image  string
	Labels map[string]string
	State  string
	Status string
	Ports  []struct {
		IP          string
		PrivatePort uint16
		PublicPort  uint16
		Type        string
	}
	HostConfig struct{ NetworkMode string }
}

func (c container) name() string {
	if len(c.Names) == 0 {
		return c.ID[:min(12, len(c.ID))]
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

func filters(kv ...string) string {
	b, _ := json.Marshal(map[string][]string{kv[0]: kv[1:]})
	return "filters=" + url.QueryEscape(string(b))
}

func (d *engineAPI) containers(ctx context.Context) (l []container, err error) {
	err = d.call(ctx, "GET", "/containers/json?all=1", nil, &l)
	return
}

// demux อ่านข้อความที่ Docker ส่งรวม stdout กับ stderr มา ถ้าคอนเทนเนอร์มี tty จะไม่มีหัวกำกับ
func demux(r io.Reader, limit int) string {
	raw, _ := io.ReadAll(io.LimitReader(r, 16<<20))
	var out []byte
	for b := raw; ; {
		if len(b) < 8 || b[0] > 2 || b[1]|b[2]|b[3] != 0 {
			if len(out) == 0 {
				out = b
			}
			break
		}
		n := min(int(binary.BigEndian.Uint32(b[4:8])), len(b)-8)
		out = append(out, b[8:8+n]...)
		b = b[8+n:]
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return strings.ToValidUTF8(string(out), "?")
}

func (d *engineAPI) logs(ctx context.Context, id string) (string, error) {
	r, err := d.open(ctx, "GET", "/containers/"+url.PathEscape(id)+"/logs?stdout=1&stderr=1&tail=400", nil)
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	return demux(r.Body, 256<<10), nil
}

func (d *engineAPI) exec(ctx context.Context, id, cmd string) (string, error) {
	var x struct{ Id string }
	if err := d.call(ctx, "POST", "/containers/"+url.PathEscape(id)+"/exec", map[string]any{"AttachStdout": true, "AttachStderr": true, "Cmd": []string{"sh", "-c", cmd}}, &x); err != nil {
		return "", err
	}
	r, err := d.open(ctx, "POST", "/exec/"+x.Id+"/start", map[string]any{"Detach": false, "Tty": false})
	if err != nil {
		return "", err
	}
	defer r.Body.Close()
	out := demux(r.Body, 256<<10)
	if ctx.Err() != nil {
		out += "\n(หยุดรอ เกินหนึ่งนาที คำสั่งอาจยังทำงานอยู่ในคอนเทนเนอร์)"
	}
	return out, nil
}

// ---- ผู้ช่วยที่เป็น root ----

// หน้าเว็บนี้ไม่ได้เป็น root แต่ไฟล์ที่คอนเทนเนอร์สร้างส่วนใหญ่เป็นของ root จึงลบหรือเปลี่ยนเจ้าของเองไม่ได้
// ทางออกที่ใช้ได้ทั้งใน TinyNAS OS และบน Linux คือให้ Docker เปิดโปรแกรมนี้เองในคอนเทนเนอร์ที่ไม่มีเครือข่ายและเห็นแค่โฟลเดอร์เดียว

func helperImage(exe []byte) (tag string, archive io.Reader) {
	var layer bytes.Buffer
	t := tar.NewWriter(&layer)
	t.WriteHeader(&tar.Header{Name: "helper", Mode: 0755, Size: int64(len(exe)), Typeflag: tar.TypeReg})
	t.Write(exe)
	t.Close()
	sum := sha256.Sum256(layer.Bytes())
	tag = fmt.Sprintf("tinynas-helper:%x", sum[:6])
	conf, _ := json.Marshal(map[string]any{"architecture": "amd64", "os": "linux", "created": "1970-01-01T00:00:00Z", "config": map[string]any{"Entrypoint": []string{"/helper"}},
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{fmt.Sprintf("sha256:%x", sum)}}})
	man, _ := json.Marshal([]map[string]any{{"Config": "config.json", "RepoTags": []string{tag}, "Layers": []string{"layer.tar"}}})
	var out bytes.Buffer
	t = tar.NewWriter(&out)
	for _, f := range []struct {
		n string
		b []byte
	}{{"layer.tar", layer.Bytes()}, {"config.json", conf}, {"manifest.json", man}} {
		t.WriteHeader(&tar.Header{Name: f.n, Mode: 0644, Size: int64(len(f.b)), Typeflag: tar.TypeReg})
		t.Write(f.b)
	}
	t.Close()
	return tag, &out
}

func (d *engineAPI) helper(ctx context.Context, dir string, args ...string) error {
	exe, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		return err
	}
	tag, archive := helperImage(exe)
	if err := d.call(ctx, "POST", "/images/load?quiet=1", archive, nil); err != nil {
		return err
	}
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	defer d.call(end, "DELETE", "/images/"+tag, nil, nil)
	var c struct{ Id string }
	if err := d.call(ctx, "POST", "/containers/create", map[string]any{"Image": tag, "Cmd": append([]string{"helper"}, args...),
		"HostConfig": map[string]any{"NetworkMode": "none", "SecurityOpt": []string{"label=disable"}, "Mounts": []map[string]any{{"Type": "bind", "Source": dir, "Target": "/t"}}}}, &c); err != nil {
		return err
	}
	defer d.call(end, "DELETE", "/containers/"+c.Id+"?force=1&v=1", nil, nil)
	if err := d.call(ctx, "POST", "/containers/"+c.Id+"/start", nil, nil); err != nil {
		return err
	}
	var w struct{ StatusCode int }
	if err := d.call(ctx, "POST", "/containers/"+c.Id+"/wait", nil, &w); err != nil {
		return err
	}
	if w.StatusCode != 0 {
		l, _ := d.logs(ctx, c.Id)
		return errors.New(strings.TrimSpace(l))
	}
	return nil
}
