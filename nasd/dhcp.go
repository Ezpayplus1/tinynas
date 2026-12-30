package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"time"
)

const (
	dhcpDiscover = 1
	dhcpOffer    = 2
	dhcpRequest  = 3
	dhcpAck      = 5
	dhcpNak      = 6
)

var dhcpCookie = []byte{99, 130, 83, 99}

type lease struct {
	IP, Mask, Router, Server net.IP
	DNS                      []net.IP
	Time                     time.Duration
}

// dhcpPacket builds a message. ciaddr is for renewing, want/server for requesting after an offer
func dhcpPacket(typ byte, xid uint32, mac net.HardwareAddr, ciaddr, want, server net.IP) []byte {
	b := make([]byte, 240, 320)
	b[0], b[1], b[2] = 1, 1, 6
	binary.BigEndian.PutUint32(b[4:], xid)
	if ciaddr == nil {
		b[10] = 0x80 // no IP yet, ask for a broadcast answer
	}
	copy(b[12:16], ciaddr.To4())
	copy(b[28:34], mac)
	copy(b[236:], dhcpCookie)
	b = append(b, 53, 1, typ)
	b = append(append(b, 61, 7, 1), mac...)
	host := lanNameNow()
	b = append(append(b, 12, byte(len(host))), host...)
	b = append(b, 55, 4, 1, 3, 6, 51)
	if want != nil {
		b = append(append(b, 50, 4), want.To4()...)
	}
	if server != nil {
		b = append(append(b, 54, 4), server.To4()...)
	}
	b = append(b, 255)
	for len(b) < 300 {
		b = append(b, 0)
	}
	return b
}

func parseDHCP(b []byte, xid uint32, mac net.HardwareAddr) (typ byte, l lease, err error) {
	bad := errors.New("Not a DHCP reply for us")
	if len(b) < 240 || b[0] != 2 || binary.BigEndian.Uint32(b[4:]) != xid ||
		!bytes.Equal(b[28:34], mac) || !bytes.Equal(b[236:240], dhcpCookie) {
		return 0, l, bad
	}
	l.IP = net.IP(bytes.Clone(b[16:20]))
	for o := b[240:]; len(o) > 0 && o[0] != 255; {
		if o[0] == 0 {
			o = o[1:]
			continue
		}
		if len(o) < 2 || len(o) < 2+int(o[1]) {
			return 0, l, bad
		}
		v := bytes.Clone(o[2 : 2+int(o[1])])
		switch {
		case o[0] == 53 && len(v) == 1:
			typ = v[0]
		case o[0] == 1 && len(v) == 4:
			l.Mask = v
		case o[0] == 3 && len(v) >= 4:
			l.Router = v[:4]
		case o[0] == 6:
			for ; len(v) >= 4 && len(l.DNS) < 3; v = v[4:] {
				l.DNS = append(l.DNS, v[:4])
			}
		case o[0] == 54 && len(v) == 4:
			l.Server = v
		case o[0] == 51 && len(v) == 4:
			l.Time = time.Duration(binary.BigEndian.Uint32(v)) * time.Second
		}
		o = o[2+int(o[1]):]
	}
	if typ == dhcpOffer || typ == dhcpAck {
		if l.IP.IsUnspecified() || !l.IP.IsGlobalUnicast() {
			return 0, l, bad
		}
		if l.Mask == nil {
			l.Mask = net.IP(l.IP.DefaultMask())
		}
		if l.Time < time.Minute {
			l.Time = time.Minute
		}
	}
	return typ, l, nil
}
