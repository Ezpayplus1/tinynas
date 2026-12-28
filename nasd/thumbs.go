package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "golang.org/x/image/webp"
	"golang.org/x/sys/unix"
)

// Previews on the files page: pictures are decoded in a separate process without any rights, with a memory limit, one at a time.
// Results are kept in sysDir so they aren't decoded again. Pictures that can't be decoded are kept as an empty file

const (
	thumbArg0   = "tinynas-thumb"
	thumbSize   = 160 // the same size as the thumbnail cameras put in the file
	thumbDir    = sysDir + "/thumbs"
	thumbMemory = 256 << 20
	thumbPixels = 64 << 20
	thumbTime   = 20 * time.Second
	thumbQueue  = 100
	thumbKeep   = 40000
	thumbEmpty  = "/run/empty"
)

var thumbTypes = []string{".jpg", ".jpeg", ".png", ".gif", ".webp"}

type Thumbs struct {
	one   sync.Mutex
	mu    sync.Mutex
	queue int
	tidy  time.Time
}

func thumbPath(share, rel string, fi fs.FileInfo) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d\x00%d", share, rel, fi.Size(), fi.ModTime().UnixNano()))
	s := hex.EncodeToString(h[:16])
	return filepath.Join(thumbDir, s[:2], s[2:]+".jpg")
}

var errNoThumb = errors.New("No preview")

func (a *App) thumb(w http.ResponseWriter, r *http.Request, root *os.Root, share, rel string) error {
	if !slices.Contains(thumbTypes, strings.ToLower(path.Ext(rel))) {
		return errNoThumb
	}
	fi, err := root.Stat(rel)
	if err != nil || !fi.Mode().IsRegular() {
		return errNoThumb
	}
	p := thumbPath(share, rel, fi)
	b, err := os.ReadFile(p)
	if err != nil {
		if b, err = a.makeThumb(w, r, root, rel, p); err != nil {
			return errNoThumb
		}
	}
	if len(b) == 0 {
		return errNoThumb
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=2592000") // the address already has the change time, so a changed file gets a new address
	w.Write(b)
	return nil
}

func (a *App) makeThumb(w http.ResponseWriter, r *http.Request, root *os.Root, rel, to string) ([]byte, error) {
	t := &a.thumbs
	t.mu.Lock()
	if t.queue >= thumbQueue {
		t.mu.Unlock()
		return nil, errors.New("busy")
	}
	t.queue++
	t.mu.Unlock()
	defer func() { t.mu.Lock(); t.queue--; t.mu.Unlock() }()
	_, done, err := a.transfers.begin(w)
	if err != nil {
		return nil, err
	}
	defer done()
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(2 * time.Minute))
	t.one.Lock()
	defer t.one.Unlock()
	if r.Context().Err() != nil || a.closing.Load() { // scrolled past it already
		return nil, context.Canceled
	}
	if b, err := os.ReadFile(to); err == nil {
		return b, nil
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := decodeThumb(f)
	if err != nil {
		return nil, err
	}
	if _, state, _ := a.pool.get(); state == "ok" {
		if err := errors.Join(ensureSysDir(), os.MkdirAll(filepath.Dir(to), 0700)); err == nil {
			if os.WriteFile(to+".new", b, 0600) == nil {
				os.Rename(to+".new", to)
			}
		}
	}
	return b, nil
}

// decodeThumb returns an empty picture when this file can't have a preview. An error is a problem of the system and may be tried again
func decodeThumb(f *os.File) ([]byte, error) {
	limit := uint64(thumbMemory)
	if _, total := memory(); total > 0 {
		limit = min(limit, total/4)
	}
	cg := cgroupRoot + "/thumb"
	os.Mkdir(cg, 0755)
	for k, v := range map[string]string{"memory.max": strconv.FormatUint(limit, 10), "memory.oom.group": "1", "pids.max": "64"} {
		if err := os.WriteFile(filepath.Join(cg, k), []byte(v), 0644); err != nil {
			return nil, err
		}
	}
	dir, err := os.Open(cg)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if err := os.MkdirAll(thumbEmpty, 0555); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), thumbTime)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/proc/self/exe")
	cmd.Args = []string{thumbArg0}
	cmd.Dir, cmd.Env = "/", []string{fmt.Sprintf("GOMEMLIMIT=%d", limit*8/10), "GOMAXPROCS=1"}
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout = f, &limitedBuffer{&out, 256 << 10}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC,
		UseCgroupFD: true, CgroupFD: int(dir.Fd()), Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if err := cmd.Wait(); err != nil {
		return []byte{}, nil
	}
	return out.Bytes(), nil
}

type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.b.Len()+len(p) > l.max {
		return 0, errors.New("too big")
	}
	return l.b.Write(p)
}

// care deletes old pictures when too many pile up. Those still in use are made again
func (t *Thumbs) care() {
	if time.Since(t.tidy) < 24*time.Hour {
		return
	}
	t.tidy = time.Now()
	type old struct {
		p  string
		at time.Time
	}
	var all []old
	filepath.WalkDir(thumbDir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				all = append(all, old{p, fi.ModTime()})
			}
		}
		return nil
	})
	if len(all) <= thumbKeep {
		return
	}
	slices.SortFunc(all, func(a, b old) int { return a.at.Compare(b.at) })
	for _, o := range all[:len(all)-thumbKeep/2] {
		os.Remove(o.p)
	}
}

// ---- in the child process ----

func thumbMain() {
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := errors.Join(unix.Chroot(thumbEmpty), unix.Chdir("/")); err != nil {
		fail(err)
	}
	unix.Setpriority(unix.PRIO_PROCESS, 0, 10)
	if err := errors.Join(unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0), syscall.Setgroups([]int{}), syscall.Setgid(65534), syscall.Setuid(65534)); err != nil {
		fail(err)
	}
	debug.SetGCPercent(20)
	b, err := shrink(os.Stdin)
	if err != nil {
		fail(err)
	}
	os.Stdout.Write(b)
	os.Exit(0)
}

// shrink returns a small JPEG from a picture file
func shrink(f io.ReadSeeker) ([]byte, error) {
	head := make([]byte, 256<<10)
	n, _ := io.ReadFull(f, head)
	small, turn := readEXIF(head[:n])
	var m image.Image
	if small != nil {
		if c, err := jpeg.DecodeConfig(bytes.NewReader(small)); err == nil && max(c.Width, c.Height) >= 120 && c.Width*c.Height < 1<<20 {
			m, _ = jpeg.Decode(bytes.NewReader(small))
		}
	}
	if m == nil {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		c, _, err := image.DecodeConfig(f)
		if err != nil {
			return nil, err
		}
		if c.Width < 1 || c.Height < 1 || c.Width > thumbPixels/c.Height {
			return nil, errors.New("too many pixels")
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if m, _, err = image.Decode(f); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	err := jpeg.Encode(&out, rotate(scaleDown(m, thumbSize), turn), &jpeg.Options{Quality: 78})
	return out.Bytes(), err
}

// scaleDown averages the color of all points that merge into one. Transparent areas become white. Very large pictures aren't sampled at every point
func scaleDown(m image.Image, size int) *image.RGBA {
	b := m.Bounds()
	w, h := b.Dx(), b.Dy()
	tw, th := w, h
	if max(w, h) > size {
		if w >= h {
			tw, th = size, max(1, h*size/w)
		} else {
			tw, th = max(1, w*size/h), size
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	for y := range th {
		y0, y1 := y*h/th, max((y+1)*h/th, y*h/th+1)
		sy := max(1, (y1-y0)/6)
		for x := range tw {
			x0, x1 := x*w/tw, max((x+1)*w/tw, x*w/tw+1)
			sx := max(1, (x1-x0)/6)
			var r, g, bl, n uint64
			for yy := y0; yy < y1; yy += sy {
				for xx := x0; xx < x1; xx += sx {
					cr, cg, cb, ca := m.At(b.Min.X+xx, b.Min.Y+yy).RGBA()
					white := uint64(0xffff - ca)
					r, g, bl, n = r+uint64(cr)+white, g+uint64(cg)+white, bl+uint64(cb)+white, n+1
				}
			}
			out.SetRGBA(x, y, color.RGBA{uint8(r / n >> 8), uint8(g / n >> 8), uint8(bl / n >> 8), 255})
		}
	}
	return out
}

// rotate turns by the EXIF Orientation value (1-8)
func rotate(m *image.RGBA, turn int) *image.RGBA {
	if turn < 2 || turn > 8 {
		return m
	}
	w, h := m.Rect.Dx(), m.Rect.Dy()
	nw, nh := w, h
	if turn >= 5 {
		nw, nh = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		for x := range nw {
			sx, sy := x, y
			switch turn {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			out.SetRGBA(x, y, m.RGBAAt(sx, sy))
		}
	}
	return out
}

// readEXIF finds the thumbnail and orientation in the JPEG header. Damaged data counts as none
func readEXIF(b []byte) (thumb []byte, turn int) {
	if len(b) < 4 || b[0] != 0xff || b[1] != 0xd8 {
		return
	}
	for b = b[2:]; len(b) > 4 && b[0] == 0xff; {
		n := int(binary.BigEndian.Uint16(b[2:])) + 2
		if b[1] == 0xda || n < 4 || n > len(b) {
			return
		}
		if seg := b[4:n]; b[1] == 0xe1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
			return parseTIFF(seg[6:])
		}
		b = b[n:]
	}
	return
}

func parseTIFF(t []byte) (thumb []byte, turn int) {
	if len(t) < 8 {
		return
	}
	var o binary.ByteOrder = binary.BigEndian
	if t[0] == 'I' {
		o = binary.LittleEndian
	}
	ifd := func(at uint32, each func(tag uint16, v []byte)) uint32 {
		if at < 8 || uint64(at)+2 > uint64(len(t)) {
			return 0
		}
		n := int(o.Uint16(t[at:]))
		p := int(at) + 2
		if p+n*12+4 > len(t) {
			return 0
		}
		for i := range n {
			e := t[p+i*12:]
			each(o.Uint16(e), e[8:12])
		}
		return o.Uint32(t[p+n*12:])
	}
	next := ifd(o.Uint32(t[4:]), func(tag uint16, v []byte) {
		if tag == 0x112 {
			turn = int(o.Uint16(v))
		}
	})
	var at, size uint32
	ifd(next, func(tag uint16, v []byte) {
		switch tag {
		case 0x201:
			at = o.Uint32(v)
		case 0x202:
			size = o.Uint32(v)
		}
	})
	if at > 0 && size > 0 && uint64(at)+uint64(size) <= uint64(len(t)) {
		thumb = t[at : at+size]
	}
	return
}
