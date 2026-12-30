package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Two-step sign-in for the admin page: TOTP as in RFC 6238, works with common authenticator apps

const (
	totpStep   = 30
	totpReset  = "reset-2fa" // a file with this name on the USB drive, then a restart = two-step sign-in off
	totpCodes  = 8
	totpExpire = 10 * time.Minute
)

type TOTPConfig struct {
	Secret []byte   `json:"secret,omitempty"`
	Codes  []string `json:"codes,omitempty"` // hashes of unused recovery codes
}

func (t TOTPConfig) on() bool { return len(t.Secret) > 0 }

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpCode(secret []byte, step int64) string {
	h := hmac.New(sha1.New, secret)
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	s := h.Sum(nil)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(s[s[19]&15:])&0x7fffffff%1000000)
}

// totpMatch allows the clock to be off by one step, and refuses a step that was already used
func totpMatch(secret []byte, code string, now time.Time, used int64) (int64, bool) {
	cur := now.Unix() / totpStep
	for _, s := range []int64{cur, cur - 1, cur + 1} {
		if s > used && subtle.ConstantTimeCompare([]byte(totpCode(secret, s)), []byte(code)) == 1 {
			return s, true
		}
	}
	return 0, false
}

func cleanCode(s string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s))
}

func newRecoveryCodes() (plain, hashed []string) {
	for range totpCodes {
		c := rand.Text()[:10]
		plain, hashed = append(plain, c[:5]+"-"+c[5:]), append(hashed, hash64("tinynas recovery "+c))
	}
	return
}

type totpState struct { // guarded by App.login
	used    int64
	pending []byte
	until   time.Time
}

// checkCode checks the second step. The caller must hold a.login. It returns the hash of the recovery code if one was used
func (a *App) checkCode(t TOTPConfig, code string) (recovery string, ok bool) {
	if !t.on() {
		return "", true
	}
	code = cleanCode(code)
	if len(code) == 6 {
		s, ok := totpMatch(t.Secret, code, time.Now(), a.totp.used)
		if ok {
			a.totp.used = s
		}
		return "", ok
	}
	h := hash64("tinynas recovery " + strings.ReplaceAll(code, "0", "O")) // the codes have no zero, people often type it for the letter O
	return h, slices.Contains(t.Codes, h)
}

// signIn checks both steps together and doesn't say which one was wrong
func (a *App) signIn(pw, code string) error {
	c := a.config()
	recovery, good := func() (string, bool) {
		a.login.Lock()
		defer a.login.Unlock()
		if c.adminOK(pw) {
			if h, ok := a.checkCode(c.TOTP, code); ok {
				return h, true
			}
		}
		time.Sleep(500 * time.Millisecond)
		return "", false
	}()
	switch {
	case !good && c.TOTP.on():
		return errors.New("Wrong password or second code")
	case !good:
		return errors.New("Wrong password")
	case recovery == "":
		return nil
	}
	// works once, it must be deleted successfully before letting anyone in
	a.op.Lock()
	defer a.op.Unlock()
	left := 0
	err := a.saveOnly(func(c *Config) error {
		n := len(c.TOTP.Codes)
		c.TOTP.Codes = slices.DeleteFunc(slices.Clone(c.TOTP.Codes), func(h string) bool { return h == recovery })
		if left = len(c.TOTP.Codes); left == n {
			return errors.New("This recovery code was already used")
		}
		return nil
	})
	if err == nil {
		a.notifier.event(Alert{Title: "Someone used a recovery code to open the admin page", Text: fmt.Sprintf("%d left. If it wasn't you, change the admin password right away", left), Urgent: true})
	}
	return err
}

// saveOnly saves settings that don't affect shares. The caller must hold a.op
func (a *App) saveOnly(edit func(*Config) error) error {
	c := a.config()
	if err := edit(&c); err != nil {
		return err
	}
	if err := a.save(c); err != nil {
		return err
	}
	a.mu.Lock()
	a.cfg = c
	a.mu.Unlock()
	nasName.Store(&c.Name)
	return nil
}

// resetTOTP runs at startup. Windows hides extensions, so the file may be called reset-2fa.txt
func (a *App) resetTOTP(c *Config) {
	files, _ := filepath.Glob(filepath.Join(bootDir, totpReset+"*"))
	if len(files) == 0 {
		return
	}
	was := c.TOTP.on()
	c.TOTP = TOTPConfig{}
	err := withBootWritable(func() error {
		if was {
			if err := saveConfig(bootDir, *c); err != nil {
				return err
			}
		}
		for _, f := range files {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		logf("%v", err)
	}
	if was {
		a.notifier.event(Alert{Title: "Two-step sign-in was turned off", Text: "Found the file " + totpReset + ". The admin page now only needs the password. You can turn it on again in the admin page", Urgent: true})
	}
}

func (a *App) totpRoutes(m *http.ServeMux, signedIn func(http.ResponseWriter, *http.Request) (req, bool), post func(string, bool, func(http.ResponseWriter, req) error)) {
	m.HandleFunc("POST /api/totp/begin", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := signedIn(w, r); !ok {
			return
		}
		if time.Now().Year() < 2026 {
			reply(w, nil, errors.New("The NAS clock is not set yet. Connect to the internet and try again"))
			return
		}
		s := make([]byte, 20)
		rand.Read(s)
		a.login.Lock()
		a.totp.pending, a.totp.until = s, time.Now().Add(totpExpire)
		a.login.Unlock()
		text := b32.EncodeToString(s)
		u := url.URL{Scheme: "otpauth", Host: "totp", Path: "/TinyNAS:admin", RawQuery: "secret=" + text + "&issuer=TinyNAS"}
		reply(w, map[string]string{"secret": text, "qr": qrPNG(u.String()), "url": u.String()}, nil)
	})
	m.HandleFunc("POST /api/totp/enable", func(w http.ResponseWriter, r *http.Request) {
		q, ok := signedIn(w, r)
		if !ok {
			return
		}
		if !a.checkAdmin(q.Password) {
			reply(w, nil, errors.New("Wrong password"))
			return
		}
		a.op.Lock()
		defer a.op.Unlock()
		a.login.Lock()
		defer a.login.Unlock()
		if a.totp.pending == nil || time.Now().After(a.totp.until) {
			reply(w, nil, errors.New("Time ran out. Start again"))
			return
		}
		step, ok := totpMatch(a.totp.pending, cleanCode(q.Code), time.Now(), 0)
		if !ok {
			time.Sleep(500 * time.Millisecond)
			reply(w, nil, errors.New("Wrong 6-digit code. Check that your phone's clock is right, then enter the latest code"))
			return
		}
		plain, hashed := newRecoveryCodes()
		err := a.saveOnly(func(c *Config) error { c.TOTP = TOTPConfig{a.totp.pending, hashed}; return nil })
		if err == nil {
			a.totp.used, a.totp.pending = step, nil
		}
		reply(w, map[string]any{"codes": plain}, err)
	})
	post("totp/disable", false, func(_ http.ResponseWriter, q req) error {
		if err := a.signIn(q.Password, q.Code); err != nil {
			return err
		}
		a.op.Lock()
		defer a.op.Unlock()
		return a.saveOnly(func(c *Config) error { c.TOTP = TOTPConfig{}; return nil })
	})
}
