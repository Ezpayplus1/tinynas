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
	if !strings.Contains(x, "label=\"\" path=\"/shares/รูป &amp; งาน\" type") || !strings.Contains(x, `id="a" path="/shares/x"`) {
		t.Fatal(x)
	}
	if folderDefault(x, shares) != x {
		t.Error("a value already in a share must not change")
	}
	if y := folderDefault(x, shares[1:]); !strings.Contains(y, `path="/shares/b"`) {
		t.Error("the old share isn't allowed any more, it must move", y)
	}
}

func TestOption(t *testing.T) {
	x := option("<options><a>1</a></options>", "a", "2")
	if x = option(x, "b", "$1"); x != "<options><a>2</a><b>$1</b></options>" {
		t.Fatal(x)
	}
}
