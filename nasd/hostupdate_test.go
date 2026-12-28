package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, body, link string
	mode             int64
}

func runFile(version string, files ...entry) []byte {
	var p bytes.Buffer
	z := gzip.NewWriter(&p)
	t := tar.NewWriter(z)
	t.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0755})
	for _, f := range files {
		h := &tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: f.mode, Size: int64(len(f.body))}
		if strings.HasSuffix(f.name, "/") {
			h.Typeflag = tar.TypeDir
		}
		if f.link != "" {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, f.link, 0
		}
		t.WriteHeader(h)
		t.Write([]byte(f.body))
	}
	t.Close()
	z.Close()
	return append(fmt.Appendf(nil, "#!/bin/sh\n# TinyNAS installer\n# tinynas-linux amd64 %s %x\nexit 0\n__PAYLOAD__\n", version, sha256.Sum256(p.Bytes())), p.Bytes()...)
}

func goodRun(version string, extra ...entry) []byte {
	return runFile(version, append([]entry{{name: "./info.json", body: `{"name":"tinynas-linux","arch":"amd64","version":"` + version + `"}`, mode: 0644},
		{name: "./guard.sh", body: "#!/bin/sh\n", mode: 0644}, {name: "./bin/", mode: 0755}, {name: "./bin/nasd", body: "ELF", mode: 04777}, {name: "./bin/[", link: "nasd"}}, extra...)...)
}

func TestReceiveRunBad(t *testing.T) {
	asHost(t, &Host{Slot: "a"})
	bin := entry{name: "./nasd", body: "ELF", mode: 0755}
	good := goodRun("0.11.0")
	flip := bytes.Clone(good)
	flip[len(flip)-20] ^= 1
	for what, b := range map[string][]byte{
		"end missing":                     good[:len(good)-30],
		"one bit flipped":                 flip,
		"version differs from the header": bytes.Replace(good, []byte("amd64 0.11.0 "), []byte("amd64 0.12.0 "), 1),
		"old version":                     []byte("#!/bin/sh\n# TinyNAS installer 0.10.0\n__PAYLOAD__\nxx"),
		"file for the USB version":        bundle(info("tinynas", "amd64", "2", "K", "T"), part{"kernel", "K"}, part{"tailscaled.gz", "T"}),
		"empty":                           nil,
		"out of the folder":               goodRun("0.11.0", entry{name: "../evil", body: "x", mode: 0755}),
		"absolute path":                   goodRun("0.11.0", entry{name: "/evil", body: "x", mode: 0755}),
		"link to the outside":             goodRun("0.11.0", entry{name: "./x", link: "/etc"}, entry{name: "./x/evil", body: "x", mode: 0755}),
		"link upwards":                    goodRun("0.11.0", entry{name: "./x", link: ".."}, entry{name: "./x/evil", body: "x", mode: 0755}),
		"another script":                  []byte("#!/bin/sh\necho hi\n"),
		"no info":                         runFile("0.11.0", bin),
		"no nasd":                         runFile("0.11.0", entry{name: "./info.json", body: `{"name":"tinynas-linux","arch":"amd64","version":"0.11.0"}`, mode: 0644}, entry{name: "./guard.sh", body: "x", mode: 0644}),
	} {
		d := t.TempDir()
		in := filepath.Join(d, "in")
		os.Mkdir(in, 0755)
		if s, err := unpackRun(bytes.NewReader(b), in); err == nil {
			t.Errorf("%s: must be refused, got %v", what, s)
		} else {
			t.Logf("%s: %v", what, err)
		}
		if l, _ := os.ReadDir(d); len(l) != 1 {
			t.Errorf("%s: wrote out of the folder %v", what, l)
		}
	}
}

func TestUnpackRunGood(t *testing.T) {
	asHost(t, &Host{Slot: "a"})
	d := t.TempDir()
	s, err := unpackRun(bytes.NewReader(goodRun("0.11.0-x")), d)
	if err != nil || s.Version != "0.11.0-x" {
		t.Fatal(s, err)
	}
	if fi, err := os.Stat(d + "/bin/nasd"); err != nil || fi.Mode() != 0755 {
		t.Error("file mode must be 0755 without setuid", fi.Mode(), err)
	}
	if l, _ := os.Readlink(d + "/bin/["); l != "nasd" {
		t.Error("the command's links must all be there", l)
	}
}
