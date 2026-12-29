package main

import (
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/webdav"
)

// The top level lists the shares the user may open. Below are the real files through os.Root, so nothing leads out of a share

const uploadPrefix = ".tinynas-upload-" // the same name TinyNAS uses, so every part hides them

type shares map[string]*os.Root

type reqKey struct{}

// request is the data of one request, passed in the context because webdav doesn't give the request to the file layer
type request struct {
	shares   []string // every share it can see
	readonly []string // those that can only be viewed
	body     *checkedBody
	mtime    time.Time
	keepOld  bool // MOVE or COPY: RemoveAll sets the old target aside, and settle deletes it or puts it back
	settle   func(failed bool) error
}

func (r *request) canWrite(share string) bool {
	return slices.Contains(r.shares, share) && !slices.Contains(r.readonly, share)
}

func reqOf(ctx context.Context) *request {
	if r, ok := ctx.Value(reqKey{}).(*request); ok {
		return r
	}
	return &request{}
}

// checkedBody remembers whether the whole file came, because webdav closes the file the same way when the connection dropped
type checkedBody struct {
	io.ReadCloser
	done bool
}

func (b *checkedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.done = true
	}
	return n, err
}

// split separates the share name from the path inside. Empty rel = the share itself
func (s shares) split(ctx context.Context, name string) (root *os.Root, share, rel string, err error) {
	name = strings.Trim(path.Clean("/"+name), "/")
	share, rel, _ = strings.Cut(name, "/")
	if share == "" {
		return nil, "", "", nil
	}
	if root = s[share]; root == nil || !slices.Contains(reqOf(ctx).shares, share) {
		return nil, "", "", fs.ErrNotExist
	}
	if strings.HasPrefix(path.Base(rel), uploadPrefix) {
		return nil, "", "", fs.ErrPermission
	}
	if rel == "" {
		rel = "."
	}
	return
}

// splitWrite is used by every command that changes files
func (s shares) splitWrite(ctx context.Context, name string) (*os.Root, string, string, error) {
	root, share, rel, err := s.split(ctx, name)
	if err == nil && root != nil && !reqOf(ctx).canWrite(share) {
		return nil, "", "", fs.ErrPermission
	}
	return root, share, rel, err
}

func (s shares) Mkdir(ctx context.Context, name string, _ os.FileMode) error {
	root, _, rel, err := s.splitWrite(ctx, name)
	if err != nil {
		return err
	}
	if root == nil || rel == "." {
		return fs.ErrExist
	}
	return root.Mkdir(rel, 0770)
}

func (s shares) RemoveAll(ctx context.Context, name string) error {
	root, _, rel, err := s.splitWrite(ctx, name)
	if err != nil {
		return err
	}
	if root == nil || rel == "." { // never delete the share itself
		return fs.ErrPermission
	}
	r := reqOf(ctx)
	if !r.keepOld {
		return root.RemoveAll(rel)
	}
	old := path.Join(path.Dir(rel), "replaced-"+rand.Text()) // not a hidden name, so after a power cut the user can see and rename it
	if err := root.Rename(rel, old); err != nil {
		return err
	}
	r.settle = func(failed bool) error {
		if !failed {
			return root.RemoveAll(old)
		}
		return errors.Join(root.RemoveAll(rel), root.Rename(old, rel))
	}
	return nil
}

// checkMove refuses what can never work, such as putting a folder into itself. It returns 0 when webdav may go on
func (s shares) checkMove(ctx context.Context, move bool, from, to string) int {
	r1, s1, p1, err := s.split(ctx, from)
	if err != nil {
		return http.StatusNotFound
	}
	r2, s2, p2, err := s.split(ctx, to)
	if err != nil {
		return http.StatusForbidden
	}
	a, b := path.Join(s1, p1)+"/", path.Join(s2, p2)+"/"
	if r1 == nil || r2 == nil || p2 == "." || strings.HasPrefix(a, b) || strings.HasPrefix(b, a) || move && (s1 != s2 || p1 == ".") {
		return http.StatusForbidden
	}
	if _, err := r1.Stat(p1); err != nil {
		return http.StatusNotFound
	}
	reqOf(ctx).keepOld = true
	return 0
}

func (s shares) Rename(ctx context.Context, from, to string) error {
	r1, s1, p1, err := s.splitWrite(ctx, from)
	r2, s2, p2, err2 := s.splitWrite(ctx, to)
	if err = errors.Join(err, err2); err != nil {
		return err
	}
	if r1 == nil || r2 == nil || p1 == "." || p2 == "." || s1 != s2 {
		return fs.ErrPermission
	}
	return r1.Rename(p1, p2)
}

func (s shares) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	root, share, rel, err := s.split(ctx, name)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return topInfo("/"), nil
	}
	fi, err := root.Stat(rel)
	if err != nil {
		return nil, err
	}
	if rel == "." {
		return named{fi, share}, nil
	}
	return named{fi, fi.Name()}, nil
}

func (s shares) OpenFile(ctx context.Context, name string, flag int, _ os.FileMode) (webdav.File, error) {
	write := flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0
	split := s.split
	if write {
		split = s.splitWrite
	}
	root, share, rel, err := split(ctx, name)
	if err != nil {
		return nil, err
	}
	if root == nil {
		if write {
			return nil, fs.ErrPermission
		}
		return &topDir{s: s, ctx: ctx}, nil
	}
	if flag&(os.O_CREATE|os.O_TRUNC) != 0 {
		return newUpload(ctx, root, rel)
	}
	fi, err := root.Stat(rel)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() { // opening a FIFO would hang
		return nil, fs.ErrPermission
	}
	f, err := root.OpenFile(rel, flag&(os.O_WRONLY|os.O_RDWR), 0)
	if err != nil {
		return nil, err
	}
	if rel != "." {
		share = fi.Name()
	}
	return &file{File: f, name: share, dir: fi.IsDir()}, nil
}

// ---- files and folders ----

type named struct {
	fs.FileInfo
	name string
}

func (n named) Name() string { return n.name }

// ContentType only guesses from the extension. webdav's default would open and read every file in the list
func (n named) ContentType(context.Context) (string, error) {
	if t := mime.TypeByExtension(path.Ext(n.name)); t != "" {
		return t, nil
	}
	return "application/octet-stream", nil
}

type file struct {
	*os.File
	name string
	dir  bool
}

func (f *file) Stat() (os.FileInfo, error) {
	fi, err := f.File.Stat()
	if err != nil {
		return nil, err
	}
	return named{fi, f.name}, nil
}

func (f *file) Readdir(n int) ([]os.FileInfo, error) {
	l, err := f.File.Readdir(n)
	out := l[:0]
	for _, fi := range l {
		if (fi.IsDir() || fi.Mode().IsRegular()) && !strings.HasPrefix(fi.Name(), uploadPrefix) {
			out = append(out, named{fi, fi.Name()})
		}
	}
	return out, err
}

// DeadProps tells the free space, or Windows and Mac show a wrong drive size
func (f *file) DeadProps() (map[xml.Name]webdav.Property, error) {
	if !f.dir {
		return nil, nil
	}
	return quota(f.File), nil
}

func (f *file) Patch(p []webdav.Proppatch) ([]webdav.Propstat, error) { return denyPatch(p) }

func quota(f *os.File) map[xml.Name]webdav.Property {
	var st syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &st) != nil {
		return nil
	}
	out := map[xml.Name]webdav.Property{}
	for n, v := range map[string]uint64{"quota-available-bytes": st.Bavail * uint64(st.Bsize), "quota-used-bytes": (st.Blocks - st.Bfree) * uint64(st.Bsize)} {
		x := xml.Name{Space: "DAV:", Local: n}
		out[x] = webdav.Property{XMLName: x, InnerXML: []byte(strconv.FormatUint(v, 10))}
	}
	return out
}

// denyPatch refuses to store extra properties and lists every name that was asked for, or programs would think they were stored
func denyPatch(patches []webdav.Proppatch) ([]webdav.Propstat, error) {
	out := webdav.Propstat{Status: http.StatusForbidden}
	for _, p := range patches {
		out.Props = append(out.Props, p.Props...)
	}
	return []webdav.Propstat{out}, nil
}

type topInfo string

func (t topInfo) Name() string       { return string(t) }
func (t topInfo) Size() int64        { return 0 }
func (t topInfo) Mode() os.FileMode  { return os.ModeDir | 0550 }
func (t topInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (t topInfo) IsDir() bool        { return true }
func (t topInfo) Sys() any           { return nil }

type topDir struct {
	s   shares
	ctx context.Context
}

func (t *topDir) Close() error                   { return nil }
func (t *topDir) Read([]byte) (int, error)       { return 0, fs.ErrInvalid }
func (t *topDir) Write([]byte) (int, error)      { return 0, fs.ErrPermission }
func (t *topDir) Seek(int64, int) (int64, error) { return 0, fs.ErrInvalid }
func (t *topDir) Stat() (os.FileInfo, error)     { return topInfo("/"), nil }
func (t *topDir) DeadProps() (map[xml.Name]webdav.Property, error) {
	for _, n := range reqOf(t.ctx).shares { // all shares are in the same pool
		if root := t.s[n]; root != nil {
			if f, err := root.Open("."); err == nil {
				defer f.Close()
				return quota(f), nil
			}
		}
	}
	return nil, nil
}
func (t *topDir) Patch(p []webdav.Proppatch) ([]webdav.Propstat, error) { return denyPatch(p) }

func (t *topDir) Readdir(int) (out []os.FileInfo, err error) {
	for _, n := range reqOf(t.ctx).shares {
		if fi, err := t.s.Stat(t.ctx, "/"+n); err == nil {
			out = append(out, fi)
		}
	}
	return
}

// ---- receiving files ----

// upload writes under a temporary name first and swaps it in when complete, so a dropped connection doesn't damage the old file
type upload struct {
	*os.File
	ctx     context.Context
	root    *os.Root
	tmp, to string
	err     error
}

func newUpload(ctx context.Context, root *os.Root, rel string) (webdav.File, error) {
	if fi, err := root.Lstat(rel); err == nil && !fi.Mode().IsRegular() {
		return nil, fs.ErrPermission
	}
	tmp := path.Join(path.Dir(rel), uploadPrefix+rand.Text())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0660)
	if err != nil {
		return nil, err
	}
	return &upload{File: f, ctx: ctx, root: root, tmp: tmp, to: rel}, nil
}

func (u *upload) Write(b []byte) (int, error) {
	n, err := u.File.Write(b)
	if err != nil {
		u.err = err
	}
	return n, err
}

func (u *upload) ReadFrom(r io.Reader) (int64, error) {
	n, err := u.File.ReadFrom(r)
	if err != nil {
		u.err = err
	}
	return n, err
}

func (u *upload) Stat() (os.FileInfo, error) {
	fi, err := u.File.Stat()
	if err != nil {
		return nil, err
	}
	return named{fi, path.Base(u.to)}, nil
}

func (u *upload) DeadProps() (map[xml.Name]webdav.Property, error)      { return nil, nil }
func (u *upload) Patch(p []webdav.Proppatch) ([]webdav.Propstat, error) { return denyPatch(p) }

func (u *upload) Close() error {
	r := reqOf(u.ctx)
	err := u.err
	if err == nil && r.body != nil && !r.body.done {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = u.File.Sync()
	}
	if cerr := u.File.Close(); err == nil {
		err = cerr
	}
	if err == nil && !r.mtime.IsZero() {
		err = u.root.Chtimes(u.tmp, r.mtime, r.mtime)
	}
	if err == nil {
		err = u.root.Rename(u.tmp, u.to)
	}
	if err != nil {
		u.root.Remove(u.tmp)
	}
	return err
}
