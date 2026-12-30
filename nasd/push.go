package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Web Push: RFC 8030 (sending), 8291 (encryption to the device), 8292 (VAPID).
// Google and Apple only pass messages on and can't read them

var (
	errPushGone  = errors.New("This device removed the app or turned off notifications")
	errPushRetry = errors.New("will try again")
	errPushNet   = fmt.Errorf("The NAS can't reach the notification service, %w", errPushRetry)
	pushTest     string // only set when building the test version
)

// the destination comes from the user's browser, so only real services are accepted, or the NAS could be used to send requests elsewhere
var pushHosts = []string{"fcm.googleapis.com", "jmt17.google.com", "push.apple.com", "push.services.mozilla.com", "notify.windows.com"}

func checkEndpoint(s string) error {
	if pushTest != "" && strings.HasPrefix(s, pushTest) {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || len(s) > 1000 {
		return errors.New("Invalid notification address")
	}
	h := strings.ToLower(u.Hostname())
	for _, p := range pushHosts {
		if h == p || strings.HasSuffix(h, "."+p) {
			return nil
		}
	}
	return errors.New("This browser's notification service isn't supported yet")
}

func (d *PushDevice) setKeys(p256dh, auth string) error {
	if err := checkEndpoint(d.Endpoint); err != nil {
		return err
	}
	dec := func(s string) []byte {
		b, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		return b
	}
	d.P256dh, d.Auth = dec(p256dh), dec(auth)
	if _, err := ecdh.P256().NewPublicKey(d.P256dh); err != nil || len(d.Auth) != 16 {
		return errors.New("This device's key is not valid")
	}
	return nil
}

// encryptPush encrypts as in RFC 8291. Only the holder of the private key on the device can read it
func encryptPush(plain, p256dh, auth []byte, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	ua, err := ecdh.P256().NewPublicKey(p256dh)
	if err != nil {
		return nil, err
	}
	secret, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	pub := as.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, secret, auth, "WebPush: info\x00"+string(p256dh)+string(pub), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(append(out, byte(len(pub))), pub...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plain...), 2), nil), nil
}

func vapid(key *ecdsa.PrivateKey, endpoint, site string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": site})
	msg := enc([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + enc(claims)
	h := sha256.Sum256([]byte(msg))
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return "vapid t=" + msg + "." + enc(sig) + ", k=" + enc(pub), nil
}

var pushHTTP = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 10 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func sendPush(key *ecdsa.PrivateKey, d PushDevice, p pastAlert) error {
	if err := checkEndpoint(d.Endpoint); err != nil {
		return err
	}
	p.Title = signed(p.Title)
	p.Text = cutRunes(p.Text, 600) // a Thai letter takes 3 bytes, and the services allow 4 KB
	plain, err := json.Marshal(p)
	if err != nil {
		return err
	}
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	body, err := encryptPush(plain, d.P256dh, d.Auth, as, salt)
	if err != nil {
		return err
	}
	auth, err := vapid(key, d.Endpoint, d.Site, time.Now())
	if err != nil {
		return err
	}
	r, err := http.NewRequest("POST", d.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", auth)
	r.Header.Set("Content-Encoding", "aes128gcm")
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("TTL", "604800") // a device that is off still gets it within a week
	r.Header.Set("Urgency", map[bool]string{true: "high", false: "normal"}[p.Urgent])
	resp, err := pushHTTP.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // cut out the destination address, because it is that device's secret
		}
		return fmt.Errorf("%w: %v", errPushNet, err)
	}
	defer resp.Body.Close()
	why, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	switch c := resp.StatusCode; {
	case c/100 == 2:
		return nil
	case c == 404 || c == 410:
		return errPushGone
	case c == 429 || c >= 500:
		return fmt.Errorf("The notification service isn't available (%d), %w", c, errPushRetry)
	default:
		return fmt.Errorf("The notification service rejected the message (%d %s)", c, strings.ToValidUTF8(strings.TrimSpace(string(why)), ""))
	}
}
