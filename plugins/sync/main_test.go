package main

import (
	"strings"
	"testing"

	"tinynas-plugins/host"
)

func TestFolderDefault(t *testing.T) {
	x := `<folder id="a" path="/shares/x"></folder><defaults>
        <folder id="" label="" path="~" type="sendreceive"><param/></folder></defaults>`
	shares := []host.Share{{Path: "/shares/รูป & งาน"}, {Path: "/shares/b"}}
	x = folderDefault(x, shares)
	if !strings.Contains(x, `label="" path="/shares/รูป &amp; งาน" type`) || !strings.Contains(x, `id="a" path="/shares/x"`) {
		t.Fatal(x)
	}
	if folderDefault(x, shares) != x {
		t.Error("ค่าที่อยู่ในแชร์แล้วต้องไม่เปลี่ยน")
	}
	if y := folderDefault(x, shares[1:]); !strings.Contains(y, `path="/shares/b"`) {
		t.Error("แชร์เดิมไม่ได้รับแล้วต้องย้าย", y)
	}
}

func TestOption(t *testing.T) {
	x := option("<options><a>1</a></options>", "a", "2")
	if x = option(x, "b", "$1"); x != "<options><a>2</a><b>$1</b></options>" {
		t.Fatal(x)
	}
}
