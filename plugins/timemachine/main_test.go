package main

import (
	"net"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func TestNTHash(t *testing.T) {
	for pw, want := range map[string]string{ // compared with openssl md4 of the UTF-16LE text
		"password": "8846F7EAEE8FB117AD06BDD830B7586C",
		"":         "31D6CFE0D16AE931B73C59D7E0C089C0",
	} {
		if got := ntHash(pw); got != want {
			t.Errorf("%q: %s", pw, got)
		}
	}
}

func TestOneLine(t *testing.T) {
	if got := oneLine("NAS\n[global]\n guest ok = yes; %U"); strings.ContainsAny(got, "\n=;%") {
		t.Errorf("a line could be slipped into smb.conf: %q", got)
	}
	if got := oneLine(strings.Repeat("ก", 40)); len(got) > 60 || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("name cut wrongly %q", got)
	}
	if oneLine(" \t") != "TinyNAS" {
		t.Error("empty name")
	}
}

func ask(t *testing.T, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7})
	b.StartQuestions()
	b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET})
	m, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAnswer(t *testing.T) {
	a, ip := newAnnouncer("NAS บ้าน v1.2"), net.IPv4(192, 168, 1, 9)
	id, l := a.answer(ask(t, "_adisk._tcp.local.", dnsmessage.TypePTR), ip)
	m := a.message(id, l, mdnsTTL)
	var p dnsmessage.Parser
	h, err := p.Start(m)
	if err != nil || h.ID != 7 || !h.Response {
		t.Fatal(h, err)
	}
	p.SkipAllQuestions()
	all, err := p.AllAnswers()
	if err != nil {
		t.Fatal(err)
	}
	var port0 uint16
	var addr [4]byte
	txt := ""
	for _, r := range all {
		switch b := r.Body.(type) {
		case *dnsmessage.SRVResource:
			if strings.Contains(r.Header.Name.String(), "_smb._tcp") {
				port0 = b.Port
			}
		case *dnsmessage.AResource:
			addr = b.A
		case *dnsmessage.TXTResource:
			txt += strings.Join(b.TXT, " ") + " "
		}
	}
	if port0 != port || addr != [4]byte{192, 168, 1, 9} || !strings.Contains(txt, "adVN=TimeMachine,adVF=0x82") {
		t.Error(port0, addr, txt)
	}
	if _, l := a.answer(ask(t, "_ipp._tcp.local.", dnsmessage.TypePTR), ip); len(l) != 0 {
		t.Error("answered about something that isn't ours")
	}
	if _, l := a.answer(m, ip); len(l) != 0 {
		t.Error("answered another machine's answer, which would never end")
	}
	for i := range m {
		a.answer(m[:i], ip)
	}
}
