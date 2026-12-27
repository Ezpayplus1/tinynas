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

// ---- ย้าย ----

type movedFile struct {
	From string `json:"from"` // ที่อยู่เดิมในแชร์ต้นทาง
	Name string `json:"name"` // ชื่อที่ปลายทาง ต่างจากเดิมถ้าชื่อซ้ำ
}

// moveInto ย้ายหนึ่งรายการเข้าโฟลเดอร์ที่เปิดไว้ เคอร์เนลปฏิเสธเองเมื่อมีชื่อนั้นอยู่ จึงไม่มีทางเขียนทับ แม้มีคนสร้างชื่อเดียวกันพร้อมกัน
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
	if os.SameFile(a, b) { // ถ้าปล่อยผ่านจะเจอชื่อตัวเองซ้ำแล้วถูกเติมเลข
		return "", fmt.Errorf("“%s” อยู่ในโฟลเดอร์นี้อยู่แล้ว", base)
	}
	for n := 1; n < 10000; n++ {
		try := numbered(base, n)
		if fi.IsDir() && n > 1 { // จุดในชื่อโฟลเดอร์ไม่ใช่นามสกุล
			try = base + " (" + strconv.Itoa(n) + ")"
		}
		switch err := unix.Renameat2(int(from.Fd()), name, int(dst.Fd()), try, unix.RENAME_NOREPLACE); err {
		case nil:
			return try, nil
		case unix.EEXIST:
		case unix.EXDEV: // แชร์ที่จำกัดพื้นที่เป็นคนละ subvolume คัดลอกแบบใช้บล็อกร่วมกันแล้วลบต้นทาง
			if name, err = across(); err != nil {
				return "", err
			}
			from.Close()
			if from, err = os.Open(fmt.Sprintf("/proc/self/fd/%d", dst.Fd())); err != nil {
				return "", err
			}
			n--
		case unix.EINVAL:
			return "", fmt.Errorf("ย้าย “%s” เข้าไปในตัวเองไม่ได้", base)
		case unix.ENAMETOOLONG:
			return "", fmt.Errorf("มี “%s” อยู่แล้ว และชื่อยาวเกินกว่าจะเติมเลข", base)
		default:
			return "", err
		}
	}
	return "", errors.New("มีชื่อนี้มากเกินไป")
}

func moveAll(src *os.Root, paths []string, dst *os.Root, dir string, room uint64) ([]movedFile, error) {
	if len(paths) == 0 {
		return nil, errors.New("ไม่ได้เลือกไฟล์")
	}
	for _, p := range paths { // ตรวจทุกเส้นทางก่อนย้ายตัวแรก
		if rel, err := cleanRel(p); err != nil || rel == "." {
			return nil, errors.New("เส้นทางไม่ถูกต้อง")
		}
	}
	to, err := dst.Open(dir)
	if err != nil {
		return nil, err
	}
	defer to.Close()
	if fi, err := to.Stat(); err != nil || !fi.IsDir() {
		return nil, errors.New("ปลายทางไม่ใช่โฟลเดอร์")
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
			return nil, fmt.Errorf("ย้ายได้ %d จาก %d รายการ: %w", len(out), len(paths), friendly(err))
		}
		if err != nil {
			return nil, err
		}
		out = append(out, movedFile{p, name})
	}
	return out, nil
}

// copyAcross คัดลอกทั้งรายการไปอีกแชร์ ตรวจก่อนว่าคัดลอกได้ครบ เพราะต้นทางจะถูกลบ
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
			return fmt.Errorf("“%s” เป็นลิงก์หรือไฟล์พิเศษ ย้ายข้ามแชร์นี้ไม่ได้", p)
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
		return errors.New("แชร์ปลายทางมีที่ว่างไม่พอ")
	}
	return new(Snapshots).copyTree(src, dst, rel, to, nil)
}

// ---- รายละเอียด ----

type fileInfo struct {
	Dir     bool  `json:"dir"`
	Size    int64 `json:"size"` // โฟลเดอร์ = รวมทุกอย่างข้างใน
	MTime   int64 `json:"mtime"`
	Created int64 `json:"created,omitempty"` // เวลาที่มาอยู่ใน NAS ไม่ใช่วันถ่ายรูป
	Files   int   `json:"files"`
	Dirs    int   `json:"dirs"`
	Hidden  int   `json:"hidden"`            // ขึ้นต้นด้วยจุด หน้าเว็บไม่แสดงแต่กินพื้นที่
	Partial bool  `json:"partial,omitempty"` // นับไม่ทันเวลา
}

const infoLimit = 45 * time.Second // ต้องสั้นกว่า stallLimit ซึ่งเป็นเวลาที่การเชื่อมต่อยอมรอ

func (t *transfers) stopping() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.closing
}

// describe นับโฟลเดอร์โดยไม่ตาม symlink หยุดเมื่อผู้ใช้ปิดหน้าต่าง หมดเวลา หรือ NAS กำลังปิด
func describe(ctx context.Context, root *os.Root, rel string, stopping func() bool) (out fileInfo, err error) {
	fi, err := root.Stat(rel)
	if err != nil {
		return out, err
	}
	if !fi.IsDir() && !fi.Mode().IsRegular() { // ตรวจก่อนเปิด: เปิดไฟล์พิเศษอาจค้าง
		return out, errors.New("ดูได้เฉพาะไฟล์และโฟลเดอร์")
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
		if err != nil || p == rel { // หายไประหว่างนับ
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
