package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ---- moving ----

type movedFile struct {
	From string `json:"from"` // the old path in the source share
	Name string `json:"name"` // the name at the destination, differs if the name was taken
}

// moveInto moves one item into an open folder. The kernel itself refuses if the name exists, so nothing is overwritten even if someone makes the same name at that moment
func moveInto(src *os.Root, rel string, dst *os.File, across func() (string, error)) (string, error) {
	fi, err := src.Lstat(rel)
	if err != nil {
		return "", err
	}
	from, err := src.Open(path.Dir(rel))
	if err != nil {
		return "", err
	}
	defer func() { from.Close() }()
	a, err := from.Stat()
	if err != nil {
		return "", err
	}
	b, err := dst.Stat()
	if err != nil {
		return "", err
	}
	base, name := path.Base(rel), path.Base(rel)
	if os.SameFile(a, b) { // otherwise it would find its own name and add a number
		return "", fmt.Errorf("“%s” is already in this folder", base)
	}
	for n := 1; n < 10000; n++ {
		try := numbered(base, n)
		if fi.IsDir() && n > 1 { // a dot in a folder name is not an extension
			try = base + " (" + strconv.Itoa(n) + ")"
		}
		switch err := unix.Renameat2(int(from.Fd()), name, int(dst.Fd()), try, unix.RENAME_NOREPLACE); err {
		case nil:
			return try, nil
		case unix.EEXIST:
		case unix.EXDEV: // shares with a size limit are separate subvolumes: copy with shared blocks, then delete the source
			if name, err = across(); err != nil {
				return "", err
			}
			from.Close()
			if from, err = os.Open(fmt.Sprintf("/proc/self/fd/%d", dst.Fd())); err != nil {
				return "", err
			}
			n--
		case unix.EINVAL:
			return "", fmt.Errorf("Can't move “%s” into itself", base)
		case unix.ENAMETOOLONG:
			return "", fmt.Errorf("“%s” already exists, and the name is too long to add a number", base)
		default:
			return "", err
		}
	}
	return "", errors.New("Too many items have this name")
}

func moveAll(src *os.Root, paths []string, dst *os.Root, dir string, room uint64) ([]movedFile, error) {
	if len(paths) == 0 {
		return nil, errors.New("No files chosen")
	}
	for _, p := range paths { // check every path before moving the first
		if rel, err := cleanRel(p); err != nil || rel == "." {
			return nil, errors.New("Invalid path")
		}
	}
	to, err := dst.Open(dir)
	if err != nil {
		return nil, err
	}
	defer to.Close()
	if fi, err := to.Stat(); err != nil || !fi.IsDir() {
		return nil, errors.New("The destination is not a folder")
	}
	out := []movedFile{}
	for _, p := range paths {
		tmp := ""
		name, err := moveInto(src, p, to, func() (string, error) {
			tmp = uploadPrefix + rand.Text()
			return tmp, copyAcross(src, p, dst, path.Join(dir, tmp), room)
		})
		if tmp != "" {
			if err == nil {
				err = src.RemoveAll(p)
			} else {
				dst.RemoveAll(path.Join(dir, tmp))
			}
		}
		if err != nil && len(paths) > 1 {
			return nil, fmt.Errorf("Moved %d of %d items: %w", len(out), len(paths), friendly(err))
		}
		if err != nil {
			return nil, err
		}
		out = append(out, movedFile{p, name})
	}
	return out, nil
}

// copyAcross copies a whole item to another share. It first checks that everything can be copied, because the source will be deleted
func copyAcross(src *os.Root, rel string, dst *os.Root, to string, room uint64) error {
	var size uint64
	err := fs.WalkDir(src.FS(), rel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			return fmt.Errorf("“%s” is a link or a special file and can't be moved to another share", p)
		}
		if fi.Mode().IsRegular() {
			size += uint64(fi.Size())
		}
		return nil
	})
	if err != nil {
		return err
	}
	if size > room {
		return errors.New("The destination share doesn't have enough space")
	}
	return new(Snapshots).copyTree(src, dst, rel, to, nil)
}

// ---- details ----

type fileInfo struct {
	Dir     bool  `json:"dir"`
	Size    int64 `json:"size"` // folder = everything inside it
	MTime   int64 `json:"mtime"`
	Created int64 `json:"created,omitempty"` // when it came to the NAS, not when the photo was taken
	Files   int   `json:"files"`
	Dirs    int   `json:"dirs"`
	Hidden  int   `json:"hidden"`            // starts with a dot: not shown on the page but uses space
	Partial bool  `json:"partial,omitempty"` // ran out of time
}

const infoLimit = 45 * time.Second // must be shorter than stallLimit, the time a connection may stay silent

func (t *transfers) stopping() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closing
}

// describe counts a folder without following symlinks. It stops when the user closes the window, time runs out or the NAS shuts down
func describe(ctx context.Context, root *os.Root, rel string, stopping func() bool) (out fileInfo, err error) {
	fi, err := root.Stat(rel)
	if err != nil {
		return out, err
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() { // check before opening: opening a special file may hang
		return out, errors.New("Only works for files and folders")
	}
	out = fileInfo{Dir: fi.IsDir(), MTime: fi.ModTime().Unix()}
	f, err := root.Open(rel)
	if err != nil {
		return out, err
	}
	defer f.Close()
	var st unix.Statx_t
	if unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &st) == nil && st.Mask&unix.STATX_BTIME != 0 {
		out.Created = st.Btime.Sec
	}
	if !out.Dir {
		out.Size = fi.Size()
		return out, nil
	}
	limit := time.Now().Add(infoLimit)
	err = fs.WalkDir(root.FS(), rel, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(limit) || stopping() {
			out.Partial = true
			return fs.SkipAll
		}
		if err != nil || p == rel { // gone while counting
			return nil
		}
		if strings.HasPrefix(d.Name(), uploadPrefix) {
			return nil
		}
		if d.Name()[0] == '.' {
			out.Hidden++
		}
		if d.IsDir() {
			out.Dirs++
		} else if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			out.Files++
			out.Size += fi.Size()
		}
		return nil
	})
	return out, err
}
