package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestWifiConfig(t *testing.T) {
	for _, c := range []WifiConfig{{}, {SSID: strings.Repeat("x", 33)}, {"home", "short"}, {"home", "with\nnewline"}, {"home", "ภาษาไทยไทย"}, {"home", strings.Repeat("a", 64)}} {
		if c.check() == nil {
			t.Errorf("%q should not work", c)
		}
	}
	c := WifiConfig{"บ้าน\" }", `pa"ss word\`}
	if err := c.check(); err != nil {
		t.Fatal(err)
	}
	s := c.wpa()
	if !strings.Contains(s, " ssid=e0b89ae0b989e0b8b2e0b8992220"+"7d\n") || !strings.Contains(s, "psk=\"pa\"ss word\\\"\n") {
		t.Error(s)
	}
	if s := (WifiConfig{SSID: "cafe"}).wpa(); !strings.Contains(s, "key_mgmt=NONE") || strings.Contains(s, "psk") {
		t.Error(s)
	}
	if strings.Contains(WifiConfig{}.wpa(), "network") {
		t.Error("not set since there is a network")
	}
}

func TestParseScan(t *testing.T) {
	got := parseScan("bssid / frequency / signal level / flags / ssid\n" +
		"02:00:00:00:00:01\t2412\t-70\t[WPA2-PSK-CCMP][ESS]\thome\n" +
		"02:00:00:00:00:02\t5180\t-40\t[WPA2-PSK+SAE-CCMP][ESS]\thome\n" +
		"02:00:00:00:00:03\t2437\t-30\t[ESS]\t\\xe0\\xb8\\x9a\\xe0\\xb9\\x89\\xe0\\xb8\\xb2\\xe0\\xb8\\x99\\\\\n" +
		"02:00:00:00:00:04\t2437\t-20\t[WPA2-EAP-CCMP][ESS]\toffice\n" +
		"02:00:00:00:00:05\t2437\t-10\t[WEP][ESS]\told\n" +
		"02:00:00:00:00:06\t2437\t-10\t[WPA2-PSK-CCMP][ESS]\t\n" +
		"02:00:00:00:00:07\t2437\t-10\t[ESS]\t\\x00\\x00\\x00\n")
	want := []wifiNet{{"old", -10, false, false, "02:00:00:00:00:05"}, {"office", -20, false, false, "02:00:00:00:00:04"},
		{"บ้าน\\", -30, true, true, "02:00:00:00:00:03"}, {"home", -40, false, true, "02:00:00:00:00:02"}}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestWifiFailure(t *testing.T) {
	for ev, want := range map[string]string{
		`<3>CTRL-EVENT-SSID-TEMP-DISABLED id=0 ssid="x" auth_failures=1 duration=10 reason=WRONG_KEY`: "Wrong Wi-Fi password",
		"<3>CTRL-EVENT-NETWORK-NOT-FOUND ":                                    "This network can't be found nearby",
		"<3>CTRL-EVENT-CONNECTED - Connection to 02:00:00:00:00:01 completed": "",
	} {
		if got, ok := wifiFailure(ev); !ok || got != want {
			t.Errorf("%s: %q %v", ev, got, ok)
		}
	}
	if _, ok := wifiFailure("<3>CTRL-EVENT-SCAN-RESULTS "); ok {
		t.Error("a scan result is not a failure")
	}
}

func TestWifiFile(t *testing.T) {
	for s, want := range map[string]WifiConfig{
		"\ufeffบ้าน\r\npassword 1\r\n": {"บ้าน", "password 1"},
		"\n\ncafe\n":                   {"cafe", ""},
	} {
		if got, err := parseWifiFile([]byte(s)); err != nil || got != want {
			t.Errorf("%q: %+v %v", s, got, err)
		}
	}
	if _, err := parseWifiFile([]byte("home\n1234\n")); err == nil {
		t.Error("a short password passed")
	}
}

func TestWiredTo(t *testing.T) {
	all := []Port{{Name: "eth0", Up: true, IP: "192.168.1.5/24"}, {Name: "eth1", IP: "10.0.0.5/24"}, {Name: "wlan0", Up: true, Wifi: true, IP: "192.168.2.5/24"}}
	for ip, want := range map[string]string{"192.168.1.9": "eth0", "10.0.0.9": "", "192.168.2.9": ""} {
		if got := wiredTo(net.ParseIP(ip), all); got != want {
			t.Errorf("%s: %q", ip, got)
		}
	}
}

func TestModuleOrder(t *testing.T) {
	x := Extras{modules: map[string]extraModule{
		"iwlwifi": {Deps: []string{"cfg80211"}, After: []string{"iwlmvm"}, Alias: []string{"pci:v00008086d00002723sv*sd*bc*sc*i*"}},
		"iwlmvm":  {Deps: []string{"mac80211", "cfg80211", "iwlwifi"}}, "cfg80211": {}, "mac80211": {Deps: []string{"cfg80211"}},
		"mt7601u": {Deps: []string{"mac80211"}, Alias: []string{"usb:v0E8Dp760[AB]d*dc*dsc*dp*ic*isc*ip*in*"}},
	}, ready: true}
	none := func(string) bool { return false }
	if got := x.order([]string{"iwlwifi"}, none); !slices.Equal(got, []string{"cfg80211", "iwlwifi", "mac80211", "iwlmvm"}) {
		t.Error(got)
	}
	if got := x.order([]string{"iwlmvm"}, func(n string) bool { return n == "cfg80211" }); !slices.Equal(got, []string{"mac80211", "iwlwifi", "iwlmvm"}) {
		t.Error(got)
	}
	if got := x.matching("pci:v00008086d00002723sv00008086sd00000084bc02sc80i00"); !slices.Equal(got, []string{"iwlwifi"}) {
		t.Error(got)
	}
	if got := x.matching("usb:v0E8Dp760Bd0000dc00dsc00dp00icFFisc02ipFFin00"); !slices.Equal(got, []string{"mt7601u"}) {
		t.Error(got)
	}
	if got := x.matching("usb:v1111p2222d0000"); got != nil {
		t.Error(got)
	}
}

func TestOpenExtras(t *testing.T) {
	f := t.TempDir() + "/x"
	b := append([]byte("GZIPxz-data"), binary.LittleEndian.AppendUint64(nil, 4)...)
	os.WriteFile(f, append(b, extrasMagic...), 0600)
	h, r, err := openExtras(f)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if got, _ := io.ReadAll(r); !bytes.Equal(got, []byte("xz-data")) {
		t.Errorf("%q", got)
	}
	for _, s := range []string{"", "short", "GZIPxz-data\xff\xff\xff\xff\xff\xff\xff\x7f" + extrasMagic, "a file from the previous version has nothing appended"} {
		os.WriteFile(f, []byte(s), 0600)
		if _, _, err := openExtras(f); err == nil {
			t.Errorf("%q should not open", s)
		}
	}
}
