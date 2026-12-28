package main

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

func TestInstallTargets(t *testing.T) {
	ds := []Disk{{Name: "sda", Seq: "1", Size: 4e12}, {Name: "sdb", Seq: "2", Size: 8e9}, {Name: "sdc", Seq: "3", Size: 5e7},
		{Name: "sdd", Seq: "4", Size: 1e9, super: &superblock{Label: poolLabel}}}
	if l := installDisks(ds, 85e6); l[0].Name != "sdb" || l[1].Name != "sda" || l[2].Blocked == "" || l[3].Blocked == "" {
		t.Fatal(l)
	}
	pick := func(confirm string, w ...Disk) error { _, err := pickInstallTarget(ds, 85e6, w, confirm); return err }
	if err := pick("sdb", ds[1]); err != nil {
		t.Fatal(err)
	}
	for what, err := range map[string]error{"typo": pick("sda", ds[1]), "too small": pick("sdc", ds[2]), "data disk": pick("sdd", ds[3]),
		"two disks": pick("sda sdb", ds[0], ds[1]), "disks swapped": pick("sdb", Disk{Name: "sdb", Seq: "9"}), "nothing chosen": pick("")} {
		if err == nil {
			t.Error(what)
		}
	}
}

func TestWriteImage(t *testing.T) {
	img := make([]byte, 3<<20+512)
	rand.Read(img)
	var z bytes.Buffer
	g := gzip.NewWriter(&z)
	g.Write(img)
	g.Close()
	im := imageInfo{Size: int64(len(img)), SHA: fmt.Sprintf("%x", sha256.Sum256(img))}
	write := func(src []byte, im imageInfo) ([]byte, error) {
		f, _ := os.CreateTemp(t.TempDir(), "d")
		defer f.Close()
		f.Write(bytes.Repeat([]byte{7}, 5<<20))
		err := writeImage(bytes.NewReader(src), f, im, func(string, int) {})
		b, _ := os.ReadFile(f.Name())
		return b, err
	}
	b, err := write(z.Bytes(), im)
	if err != nil || !bytes.Equal(b[:len(img)], img) || b[len(img)] != 7 {
		t.Fatal(err)
	}
	bad := im
	bad.SHA = fmt.Sprintf("%x", sha256.Sum256(nil))
	for what, f := range map[string]func() ([]byte, error){
		"wrong hash":  func() ([]byte, error) { return write(z.Bytes(), bad) },
		"end missing": func() ([]byte, error) { return write(z.Bytes()[:z.Len()/2], im) },
	} {
		if b, err := f(); err == nil || !allZero(b[:512]) {
			t.Error(what, "must fail, and the drive must not look bootable")
		}
	}
	if isInstaller("quiet tinynas.slot=a") || !isInstaller("quiet tinynas.install") {
		t.Error("cmdline")
	}
}
