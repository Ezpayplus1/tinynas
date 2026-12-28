package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// fatImage is the smallest valid FAT16: folder A has a file of two clusters
func fatImage() []byte {
	const total, fat, root = 4400, 18, 16 // all sectors, sectors of one FAT, names in the root folder
	b := make([]byte, total*512)
	le := binary.LittleEndian
	le.PutUint16(b[11:], 512)
	b[13] = 1
	le.PutUint16(b[14:], 1)
	b[16] = 2
	le.PutUint16(b[17:], root)
	le.PutUint16(b[19:], total)
	le.PutUint16(b[22:], fat)
	b[510], b[511] = 0x55, 0xaa
	entry := func(at int, name string, attr byte, start, size int) {
		copy(b[at:], name)
		b[at+11] = attr
		le.PutUint16(b[at+26:], uint16(start))
		le.PutUint32(b[at+28:], uint32(size))
	}
	data := (1 + 2*fat + 1) * 512
	entry((1+2*fat)*512, "TINYNAS    ", 8, 0, 0)
	entry((1+2*fat)*512+32, "A          ", 16, 2, 0)
	entry(data, ".          ", 16, 2, 0)
	entry(data+32, "..         ", 16, 0, 0)
	entry(data+64, "KERNEL     ", 0, 3, 700)
	entry(data+96, "\xe5LD        ", 0, 9, 700) // deleted
	setFAT(b, 0, 0xfff8, 0xffff, 0xffff, 4, 0xffff)
	return b
}

func setFAT(b []byte, from int, v ...uint16) {
	for i, x := range v {
		for c := range 2 {
			binary.LittleEndian.PutUint16(b[(1+18*c)*512+2*(from+i):], x)
		}
	}
}

func TestFreeLostClusters(t *testing.T) {
	for _, c := range []struct {
		name  string
		edit  func([]byte)
		freed int64
		fails bool
	}{
		{"normal", func([]byte) {}, 0, false},
		{"three clusters left", func(b []byte) { setFAT(b, 600, 601, 602, 0xffff) }, 1536, false},
		{"a place with a media error is not touched", func(b []byte) { setFAT(b, 600, 0xfff7, 0xffff) }, 512, false},
		{"a file points at free space", func(b []byte) { setFAT(b, 4, 0); setFAT(b, 600, 0xffff) }, 0, true},
		{"a loop", func(b []byte) { setFAT(b, 4, 3) }, 0, true},
		{"shorter than the file size", func(b []byte) { setFAT(b, 3, 0xffff) }, 0, true},
		{"points outside the partition", func(b []byte) { setFAT(b, 3, 0x9999) }, 0, true},
		{"FAT32", func(b []byte) { b[22], b[23] = 0, 0 }, 0, true},
	} {
		img := fatImage()
		c.edit(img)
		p := filepath.Join(t.TempDir(), "usb")
		os.WriteFile(p, img, 0600)
		freed, err := freeLostClusters(p)
		got, _ := os.ReadFile(p)
		if freed != c.freed || (err != nil) != c.fails {
			t.Errorf("%s: freed %d %v", c.name, freed, err)
		}
		if freed == 0 && !bytes.Equal(got, img) {
			t.Errorf("%s: nothing should be written", c.name)
		}
		if freed > 0 {
			want := fatImage()
			if c.freed == 512 {
				setFAT(want, 600, 0xfff7)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s: other parts of the USB changed", c.name)
			}
			if again, err := freeLostClusters(p); again != 0 || err != nil {
				t.Errorf("%s: second run %d %v", c.name, again, err)
			}
		}
	}
}
