package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"syscall"
	"time"
)

const ntpEpoch = 2208988800 // seconds from 1900 to 1970

func parseNTP(b, nonce []byte) (time.Time, error) {
	if len(b) < 48 || b[0]&7 != 4 || b[0]>>6 == 3 || b[1] == 0 || b[1] > 15 || string(b[24:32]) != string(nonce) {
		return time.Time{}, errors.New("Invalid NTP reply")
	}
	sec, frac := int64(binary.BigEndian.Uint32(b[40:])), int64(binary.BigEndian.Uint32(b[44:]))
	t := time.Unix(sec-ntpEpoch, frac*1e9>>32)
	if t.Year() < 2026 || t.Year() > 2035 {
		return t, errors.New("The time from NTP makes no sense")
	}
	return t, nil
}

func syncTime(server string) error {
	c, err := net.DialTimeout("udp", net.JoinHostPort(server, "123"), 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	q := make([]byte, 48)
	q[0] = 4<<3 | 3
	rand.Read(q[40:48]) // a random number instead of our time. The server must send the same back
	sent := time.Now()
	c.SetDeadline(sent.Add(3 * time.Second))
	if _, err := c.Write(q); err != nil {
		return err
	}
	b := make([]byte, 128)
	n, err := c.Read(b)
	if err != nil {
		return err
	}
	t, err := parseNTP(b[:n], q[40:48])
	if err != nil {
		return err
	}
	t = t.Add(time.Since(sent) / 2)
	if d := time.Until(t); d.Abs() < 500*time.Millisecond {
		return nil
	}
	tv := syscall.NsecToTimeval(t.UnixNano())
	return syscall.Settimeofday(&tv)
}

// keepTime sets the clock, because the VPN's TLS fails when the machine's clock battery is dead
func keepTime() {
	for {
		wait := 20 * time.Second
		for _, s := range []string{"time.cloudflare.com", "pool.ntp.org"} {
			if len(myIPs()) > 0 && syncTime(s) == nil {
				wait = 6 * time.Hour
				break
			}
		}
		time.Sleep(wait)
	}
}
