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

// Web Push: RFC 8030 (ส่ง) 8291 (เข้ารหัสถึงเครื่องปลายทาง) 8292 (VAPID)
// Google และ Apple เป็นแค่ผู้ส่งต่อ อ่านข้อความไม่ได้

var (
	errPushGone  = errors.New("เครื่องนี้ถอนแอปหรือปิดแจ้งเตือนแล้ว")
	errPushRetry = errors.New("จะลองส่งใหม่")
	errPushNet   = fmt.Errorf("NAS ติดต่อบริการแจ้งเตือนไม่ได้ %w", errPushRetry)
	pushTest     string // ใส่ตอนบิลด์ชุดทดสอบเท่านั้น
)

// ปลายทางมาจากเบราว์เซอร์ของผู้ใช้ จึงรับเฉพาะบริการจริง ไม่ให้ใช้ NAS ยิงคำขอไปที่อื่น
var pushHosts = []string{"fcm.googleapis.com", "jmt17.google.com", "push.apple.com", "push.services.mozilla.com", "notify.windows.com"}

func checkEndpoint(s string) error {
	if pushTest != "" && strings.HasPrefix(s, pushTest) {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || len(s) > 1000 {
		return errors.New("ที่อยู่รับแจ้งเตือนไม่ถูกต้อง")
	}
	h := strings.ToLower(u.Hostname())
	for _, p := range pushHosts {
		if h == p || strings.HasSuffix(h, "."+p) {
			return nil
		}
	}
	return errors.New("ยังไม่รองรับบริการแจ้งเตือนของเบราว์เซอร์นี้")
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
		return errors.New("กุญแจของเครื่องนี้ไม่ถูกต้อง")
	}
	return nil
}

// encryptPush เข้ารหัสตาม RFC 8291 ผู้ถือกุญแจลับในเครื่องปลายทางเท่านั้นที่อ่านได้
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
	p.Text = cutRunes(p.Text, 600) // ข้อความไทยกินตัวละ 3 ไบต์ เพดานของบริการคือ 4 KB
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
	r.Header.Set("TTL", "604800") // เครื่องที่ปิดอยู่ยังได้รับภายในหนึ่งสัปดาห์
	r.Header.Set("Urgency", map[bool]string{true: "high", false: "normal"}[p.Urgent])
	resp, err := pushHTTP.Do(r)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // ตัดที่อยู่ปลายทางออก เพราะเป็นความลับของเครื่องนั้น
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
		return fmt.Errorf("บริการแจ้งเตือนไม่พร้อม (%d) %w", c, errPushRetry)
	default:
		return fmt.Errorf("บริการแจ้งเตือนไม่รับข้อความ (%d %s)", c, strings.ToValidUTF8(strings.TrimSpace(string(why)), ""))
	}
}
