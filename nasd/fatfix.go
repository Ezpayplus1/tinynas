package main

import (
	"encoding/binary"
	"errors"
	"os"
	"syscall"
)

// The boot USB drive only has room for two versions. If the power fails after space was taken for a new version but before its file name was saved,
// that space would belong to nobody forever, and the next update would say the drive is full. So it is given back at every boot, before the USB drive is mounted

var errOddFAT = errors.New("The FAT table doesn't match the file list")

type fat16 struct {
	f                         *os.File
	fatAt, fatLen, root, data int64
	copies, rootLen, cluster  int64
	table                     []byte
	used                      []bool // the index is the cluster number
}

func openFAT16(f *os.File) (*fat16, error) {
	b := make([]byte, 512)
	if _, err := f.ReadAt(b, 0); err != nil {
		return nil, err
	}
	u16 := func(at int) int64 { return int64(binary.LittleEndian.Uint16(b[at:])) }
	const sector = 512
	v := &fat16{f: f, fatAt: u16(14) * sector, fatLen: u16(22) * sector, copies: int64(b[16]), rootLen: u16(17) * 32, cluster: int64(b[13]) * sector}
	total := u16(19)
	if total == 0 {
		total = int64(binary.LittleEndian.Uint32(b[32:]))
	}
	v.root = v.fatAt + v.copies*v.fatLen
	v.data = v.root + v.rootLen
	if u16(510) != 0xaa55 || u16(11) != sector || v.cluster == 0 || v.fatLen == 0 || v.copies < 1 || v.copies > 2 {
		return nil, errors.New("Not FAT16")
	}
	n := (total*sector - v.data) / v.cluster
	if n < 4085 || n >= 65525 || (n+2)*2 > v.fatLen {
		return nil, errors.New("Not FAT16")
	}
	v.used, v.table = make([]bool, n+2), make([]byte, v.fatLen)
	_, err := f.ReadAt(v.table, v.fatAt)
	return v, err
}

func (v *fat16) next(c int) int { return int(binary.LittleEndian.Uint16(v.table[2*c:])) }

// chain marks the clusters of one file. If anything looks odd, give up on everything. Never guess
func (v *fat16) chain(c int) (out []int, err error) {
	for ; c < 0xfff8; c = v.next(c) {
		if c < 2 || c >= len(v.used) || v.used[c] {
			return nil, errOddFAT
		}
		v.used[c] = true
		out = append(out, c)
	}
	return
}

func (v *fat16) walk(dir []byte, depth int) error {
	for ; len(dir) >= 32 && dir[0] != 0; dir = dir[32:] {
		attr, start, size := dir[11], int(binary.LittleEndian.Uint16(dir[26:])), int64(binary.LittleEndian.Uint32(dir[28:]))
		if dir[0] == 0xe5 || dir[0] == '.' || attr&8 != 0 { // deleted, . and .., labels and long names
			continue
		}
		var list []int
		if start != 0 {
			var err error
			if list, err = v.chain(start); err != nil {
				return err
			}
		}
		if attr&16 == 0 {
			if size > int64(len(list))*v.cluster {
				return errOddFAT
			}
			continue
		}
		if depth == 8 || len(list) == 0 {
			return errOddFAT
		}
		sub := make([]byte, 0, int64(len(list))*v.cluster)
		for _, c := range list {
			b := make([]byte, v.cluster)
			if _, err := v.f.ReadAt(b, v.data+int64(c-2)*v.cluster); err != nil {
				return err
			}
			sub = append(sub, b...)
		}
		if err := v.walk(sub, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// freeLostClusters gives back space no file uses and returns the number of bytes. Only while the partition isn't mounted
func freeLostClusters(dev string) (int64, error) {
	r, err := os.Open(dev)
	if err != nil {
		return 0, err
	}
	defer r.Close()
	v, err := openFAT16(r)
	if err != nil {
		return 0, err
	}
	root := make([]byte, v.rootLen)
	if _, err := r.ReadAt(root, v.root); err != nil {
		return 0, err
	}
	if err := v.walk(root, 0); err != nil {
		return 0, err
	}
	var freed int64
	changed := map[int64]bool{}
	for c := 2; c < len(v.used); c++ {
		if n := v.next(c); n != 0 && n != 0xfff7 && !v.used[c] { // fff7 marks bad media
			binary.LittleEndian.PutUint16(v.table[2*c:], 0)
			changed[int64(2*c)/512*512] = true
			freed += v.cluster
		}
	}
	if freed == 0 {
		return 0, nil
	}
	w, err := os.OpenFile(dev, os.O_WRONLY|syscall.O_EXCL, 0)
	if err != nil {
		return 0, err
	}
	defer w.Close()
	for at := range changed { // each sector only frees space, so a power cut anywhere does no harm
		for i := v.copies - 1; i >= 0; i-- {
			if _, err := w.WriteAt(v.table[at:at+512], v.fatAt+i*v.fatLen+at); err != nil {
				return 0, err
			}
		}
	}
	return freed, w.Sync()
}
