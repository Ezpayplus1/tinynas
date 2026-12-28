package main

import (
	"log"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// A Bonjour announcer with just what a Mac needs to see a Time Machine disk. IPv4 only.
// There is one socket per LAN card, so answers always have the IP of the network that asked

var mdnsGroup = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

const mdnsTTL = 120

type announcer struct {
	name string // the name people see
	host string // the machine name
	mu   sync.Mutex
	on   map[string]*net.UDPConn // LAN card+IP → socket
}

func newAnnouncer(name string) *announcer {
	h := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return -1
	}, strings.ToLower(name))
	return &announcer{name: name, host: strings.Trim("tm-"+h, "-") + ".local.", on: map[string]*net.UDPConn{}}
}

// label allows names with dots or spaces, because dnsmessage only splits names at dots
func label(s string) string { return strings.ReplaceAll(s, ".", " ") }

type record struct {
	name string
	typ  dnsmessage.Type
	body dnsmessage.ResourceBody
}

func (a *announcer) records(ip net.IP) (out []record) {
	n := dnsmessage.MustNewName
	add := func(name string, b dnsmessage.ResourceBody) {
		t := dnsmessage.TypePTR
		switch b.(type) {
		case *dnsmessage.SRVResource:
			t = dnsmessage.TypeSRV
		case *dnsmessage.TXTResource:
			t = dnsmessage.TypeTXT
		case *dnsmessage.AResource:
			t = dnsmessage.TypeA
		}
		out = append(out, record{name, t, b})
	}
	service := func(typ string, p uint16, txt ...string) {
		full := label(a.name) + "." + typ
		add("_services._dns-sd._udp.local.", &dnsmessage.PTRResource{PTR: n(typ)})
		add(typ, &dnsmessage.PTRResource{PTR: n(full)})
		add(full, &dnsmessage.SRVResource{Port: p, Target: n(a.host)})
		add(full, &dnsmessage.TXTResource{TXT: txt})
	}
	service("_smb._tcp.local.", port, "")
	service("_adisk._tcp.local.", 9, "sys=waMa=0,adVF=0x100", "dk0=adVN="+share+",adVF=0x82")
	add(label(a.name)+"._device-info._tcp.local.", &dnsmessage.TXTResource{TXT: []string{"model=TimeCapsule8,119"}})
	var v4 [4]byte
	copy(v4[:], ip.To4())
	add(a.host, &dnsmessage.AResource{A: v4})
	return
}

func shared(t dnsmessage.Type) bool { return t == dnsmessage.TypePTR }

func (a *announcer) message(id uint16, l []record, ttl uint32) []byte {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id, Response: true, Authoritative: true})
	b.EnableCompression()
	b.StartAnswers()
	for _, r := range l {
		c := dnsmessage.ClassINET
		if !shared(r.typ) {
			c |= 0x8000 // cache-flush
		}
		h := dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName(r.name), Class: c, TTL: ttl}
		switch v := r.body.(type) {
		case *dnsmessage.PTRResource:
			b.PTRResource(h, *v)
		case *dnsmessage.SRVResource:
			b.SRVResource(h, *v)
		case *dnsmessage.TXTResource:
			b.TXTResource(h, *v)
		case *dnsmessage.AResource:
			b.AResource(h, *v)
		}
	}
	m, err := b.Finish()
	if err != nil {
		log.Print("mdns: ", err)
	}
	return m
}

// answer returns the records that match the question, and those the asker would ask for next
func (a *announcer) answer(q []byte, ip net.IP) (id uint16, out []record) {
	var p dnsmessage.Parser
	h, err := p.Start(q)
	if err != nil || h.Response {
		return
	}
	qs, err := p.AllQuestions()
	if err != nil {
		return
	}
	all := a.records(ip)
	for _, q := range qs {
		for _, r := range all {
			if strings.EqualFold(q.Name.String(), r.name) && (q.Type == r.typ || q.Type == dnsmessage.TypeALL) {
				out = append(out, r)
			}
		}
	}
	if len(out) > 0 && shared(out[0].typ) {
		out = all
	}
	return h.ID, out
}

func (a *announcer) run() {
	for ; ; time.Sleep(20 * time.Second) {
		now := map[string]bool{}
		ifs, _ := net.Interfaces()
		for _, i := range ifs {
			if i.Flags&(net.FlagUp|net.FlagMulticast|net.FlagLoopback|net.FlagPointToPoint) != net.FlagUp|net.FlagMulticast {
				continue
			}
			addrs, _ := i.Addrs()
			for _, ad := range addrs {
				n, ok := ad.(*net.IPNet)
				if !ok || n.IP.To4() == nil {
					continue
				}
				key := i.Name + " " + n.IP.String()
				now[key] = true
				a.mu.Lock()
				_, have := a.on[key]
				a.mu.Unlock()
				if !have {
					a.open(key, i, n.IP)
				}
				break
			}
		}
		a.mu.Lock()
		for k, c := range a.on {
			if !now[k] {
				c.Close()
				delete(a.on, k)
			}
		}
		a.mu.Unlock()
	}
}

func (a *announcer) open(key string, i net.Interface, ip net.IP) {
	c, err := net.ListenMulticastUDP("udp4", &i, mdnsGroup)
	if err != nil {
		log.Printf("mdns %s: %v", i.Name, err)
		return
	}
	if raw, err := c.SyscallConn(); err == nil {
		raw.Control(func(fd uintptr) {
			syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, 49, 0) // IP_MULTICAST_ALL: only receive from this card
			syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 255)
			syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1) // programs on the same machine on Linux
		})
	}
	a.mu.Lock()
	a.on[key] = c
	a.mu.Unlock()
	go func() {
		for range 3 {
			c.WriteToUDP(a.message(0, a.records(ip), mdnsTTL), mdnsGroup)
			time.Sleep(time.Second)
		}
	}()
	go func() {
		b := make([]byte, 9000)
		for {
			n, from, err := c.ReadFromUDP(b)
			if err != nil {
				return
			}
			id, l := a.answer(b[:n], ip)
			if len(l) == 0 {
				continue
			}
			to := mdnsGroup
			if from.Port != 5353 { // a plain DNS asker waits for the answer itself
				to = from
			} else {
				id = 0
			}
			c.WriteToUDP(a.message(id, l, mdnsTTL), to)
		}
	}()
}

// bye tells Macs to take this name off the list at once
func (a *announcer) bye() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, c := range a.on {
		if f := strings.Fields(k); len(f) == 2 {
			c.WriteToUDP(a.message(0, a.records(net.ParseIP(f[1])), 0), mdnsGroup)
		}
	}
}
