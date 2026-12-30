package main

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestLanName(t *testing.T) {
	for in, want := range map[string]string{"": "tinynas", "My NAS": "my-nas", "Home2": "home2", "บ้านเรา": "tinynas", "a-name-that-is-long": "tinynas", "1234": "tinynas", "-x": "tinynas", "a.b": "tinynas", "localhost": "tinynas"} {
		if got := lanName(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
	if !hostOK("my-nas.local", "", lanName("My NAS")) || !hostOK("tinynas", "", "my-nas") || hostOK("my-nas.evil.com", "", "my-nas") {
		t.Error("only the NAS's own names on the home network are accepted")
	}
	var c Config
	for _, bad := range []string{strings.Repeat("ก", 31), "a\nb", "a\x00", "\xff"} {
		if c.setName(bad) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if c.setName(" บ้าน ") != nil || c.name() != "บ้าน" || c.setName("TinyNAS") != nil || c.Name != "" {
		t.Error(c.Name)
	}
	c.setName("My NAS")
	if !strings.Contains(smbConf(c), "netbios name = MY-NAS\n") || !strings.Contains(smbConf(Config{}), "netbios name = TINYNAS\n") {
		t.Error(smbConf(c))
	}
}

func TestDress(t *testing.T) {
	c := Config{Name: `</script><b>"`}
	for name, page := range map[string][]byte{"index": indexHTML, "files": filesHTML} {
		b := webPage(name, page, "th")
		s := string(c.dress(b))
		if strings.Contains(s, c.Name) || !strings.Contains(s, "<title>&lt;/script&gt;&lt;b&gt;&#34;</title>") || !strings.Contains(s, `const NAS="\u003c/script`) {
			t.Error(name, "the name must be escaped")
		}
		if !strings.Contains(s, "function lookForm(") || strings.Contains(s, "/*look.js*/") || !strings.Contains(s, "color-scheme:light dark") { // look.js looks for this text
			t.Error(name, "the look is missing")
		}
		if s := string(Config{}.dress(b)); !strings.Contains(s, "<title>TinyNAS</title>") {
			t.Error(name, "without a name nothing changes")
		}
	}
}

// Buttons and links must be readable in every color: WCAG asks for at least 4.5
func TestAccents(t *testing.T) {
	lum := func(hex string) float64 {
		n, err := strconv.ParseUint(hex[1:], 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		f := func(v uint64) float64 {
			if c := float64(v&255) / 255; c > .04045 {
				return math.Pow((c+.055)/1.055, 2.4)
			} else {
				return c / 12.92
			}
		}
		return .2126*f(n>>16) + .7152*f(n>>8) + .0722*f(n)
	}
	accents := regexp.MustCompile(`(\w+|''):\['(#\w{6})','(#\w{6})'\]`).FindAllStringSubmatch(string(lookJS), -1)
	if len(accents) != 7 {
		t.Fatal(accents)
	}
	for _, a := range accents {
		name, a := a[1], a[2:]
		for i, backs := range [][]string{{"#ffffff", "#f4f5f3"}, {"#1d2320", "#141816"}} {
			for _, b := range backs {
				x, y := lum(a[i]), lum(b)
				if r := (max(x, y) + .05) / (min(x, y) + .05); r < 4.5 {
					t.Errorf("%s on %s: %.1f", name, b, r)
				}
			}
		}
	}
}
