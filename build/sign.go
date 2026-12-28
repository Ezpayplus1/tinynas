//go:build ignore

// Signatures of published files. The private key stays with the publisher, never put it in git
//
//	go run build/sign.go key <key file>                          makes a new key and prints the public key for build/release.pub
//	go run build/sign.go update <key file> <info.json>           signs the info of an .update file
//	go run build/sign.go run <key file> <version> <sha256>       prints the signature of a .run file
//	go run build/sign.go catalog <key file> <folder> <version>   makes tinynas.json and tinynas.json.sig
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func sign(keyFile, msg string) string {
	b, err := os.ReadFile(keyFile)
	must(err)
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		must(fmt.Errorf("%s isn't a key file", keyFile))
	}
	return base64.StdEncoding.EncodeToString(ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte(msg)))
}

type file struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func describe(p string) file {
	f, err := os.Open(p)
	must(err)
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	must(err)
	return file{filepath.Base(p), n, hex.EncodeToString(h.Sum(nil))}
}

type plugin struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	About   string `json:"about"`
	File    file   `json:"file"`
	// The name and About in other languages
	I18n map[string]map[string]string `json:"i18n,omitempty"`
}

func readPlugin(p string) plugin {
	f, err := os.Open(p)
	must(err)
	defer f.Close()
	z, err := gzip.NewReader(f)
	must(err)
	t := tar.NewReader(z)
	h, err := t.Next()
	must(err)
	if h.Name != "plugin.json" {
		must(fmt.Errorf("%s isn't a plugin", p))
	}
	var m struct {
		ID, Name, Version, Description string
		I18n                           map[string]map[string]string
	}
	must(json.NewDecoder(t).Decode(&m))
	i18n := map[string]map[string]string{}
	for lang, say := range m.I18n {
		i18n[lang] = map[string]string{}
		for _, s := range []string{m.Name, m.Description} {
			if say[s] != "" {
				i18n[lang][s] = say[s]
			}
		}
	}
	return plugin{m.ID, m.Name, m.Version, m.Description, describe(p), i18n}
}

func main() {
	a := os.Args[1:]
	if len(a) < 2 {
		must(fmt.Errorf("usage is at the top of build/sign.go"))
	}
	switch {
	case a[0] == "key" && len(a) == 2:
		f, err := os.OpenFile(a[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) // never overwrites an old key
		must(err)
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		must(err)
		_, err = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed()))
		must(err)
		must(f.Close())
		fmt.Println(base64.StdEncoding.EncodeToString(pub))
	case a[0] == "update" && len(a) == 3:
		var s struct {
			Name    string            `json:"name"`
			Arch    string            `json:"arch"`
			Version string            `json:"version"`
			Files   map[string]string `json:"files"`
			Sig     string            `json:"sig,omitempty"`
		}
		b, err := os.ReadFile(a[2])
		must(err)
		must(json.Unmarshal(b, &s))
		msg := "tinynas-update\n" + s.Name + "\n" + s.Arch + "\n" + s.Version + "\n"
		for _, n := range slices.Sorted(maps.Keys(s.Files)) {
			msg += n + " " + s.Files[n] + "\n"
		}
		s.Sig = sign(a[1], msg)
		b, err = json.Marshal(s)
		must(err)
		must(os.WriteFile(a[2], append(b, '\n'), 0644))
	case a[0] == "run" && len(a) == 4:
		fmt.Println(sign(a[1], "tinynas-run\n"+a[2]+"\n"+a[3]+"\n"))
	case a[0] == "catalog" && len(a) == 4:
		c := struct {
			Version string   `json:"version"`
			Update  file     `json:"update"`
			Linux   file     `json:"linux"`
			Plugins []plugin `json:"plugins"`
		}{a[3], describe(filepath.Join(a[2], "tinynas-"+a[3]+".update")), describe(filepath.Join(a[2], "tinynas-"+a[3]+"-linux.run")), []plugin{}}
		l, err := filepath.Glob(filepath.Join(a[2], "*.tnp"))
		must(err)
		for _, p := range l {
			c.Plugins = append(c.Plugins, readPlugin(p))
		}
		b, err := json.MarshalIndent(c, "", " ")
		must(err)
		b = append(b, '\n')
		must(os.WriteFile(filepath.Join(a[2], "tinynas.json"), b, 0644))
		must(os.WriteFile(filepath.Join(a[2], "tinynas.json.sig"), []byte(sign(a[1], "tinynas-catalog\n"+string(b))+"\n"), 0644))
	default:
		must(fmt.Errorf("usage is at the top of build/sign.go"))
	}
}
