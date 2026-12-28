package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnpackRejectsWrongHash(t *testing.T) {
	d := t.TempDir()
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write([]byte("binary"))
	w.Close()
	src, dst := filepath.Join(d, "a.gz"), filepath.Join(d, "bin")
	os.WriteFile(src, z.Bytes(), 0600)
	if unpack(src, dst, strings.Repeat("0", 64)) == nil || unpack(src, dst, "") == nil {
		t.Fatal("a wrong hash must be refused")
	}
	if ents, _ := os.ReadDir(d); len(ents) != 1 {
		t.Fatal("no file may be left behind", ents)
	}
	h := sha256.Sum256([]byte("binary"))
	if err := unpack(src, dst, hex.EncodeToString(h[:])); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(src, z.Bytes()[:z.Len()-6], 0600)
	if unpack(src, dst, hex.EncodeToString(h[:])) == nil {
		t.Fatal("an incomplete file must be refused")
	}
}

func TestVPNView(t *testing.T) {
	s, need := tsState{BackendState: "NeedsLogin", AuthURL: "https://login.tailscale.com/a/0123456789ab"}.view()
	if !need || s.State != "login" || !strings.HasPrefix(s.QR, "data:image/png;base64,") {
		t.Fatal(s)
	}
	if s, _ := (tsState{BackendState: "NeedsLogin", AuthURL: "javascript:alert(1)"}).view(); s.URL != "" || s.QR != "" {
		t.Fatal("only http(s) is accepted")
	}
	if s, _ := (tsState{BackendState: "Running", TailscaleIPs: []string{"fd7a::1", "100.64.0.3"}}).view(); s.State != "on" || s.IP != "100.64.0.3" {
		t.Fatal(s)
	}
}

func TestCheckServer(t *testing.T) {
	for s, ok := range map[string]bool{"": true, "https://hs.example.com": true, "http://10.0.0.2:8080": true, "hs.example.com": false, "file:///etc": false, "https://a:b@x": false} {
		if (checkServer(s) == nil) != ok {
			t.Error(s)
		}
	}
}

func TestNTP(t *testing.T) {
	nonce := []byte("12345678")
	b := make([]byte, 48)
	b[0], b[1] = 4<<3|4, 2
	copy(b[24:], nonce)
	want := time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)
	binary.BigEndian.PutUint32(b[40:], uint32(want.Unix()+ntpEpoch))
	if got, err := parseNTP(b, nonce); err != nil || !got.Equal(want) {
		t.Fatal(got, err)
	}
	if _, err := parseNTP(b, []byte("87654321")); err == nil {
		t.Fatal("an answer to another question must be refused")
	}
	binary.BigEndian.PutUint32(b[40:], 1)
	if _, err := parseNTP(b, nonce); err == nil {
		t.Fatal("a wrong time must be refused")
	}
}
