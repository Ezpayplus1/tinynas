package main

import (
	"errors"
	"runtime"
	"syscall"
	"testing"

	"github.com/google/nftables/expr"
)

// เคอร์เนลตอบกลับทุกกฎก่อนที่เราจะเริ่มอ่าน บัฟเฟอร์ปกติรับได้ราวสิบพอร์ต แล้วทั้งชุดล้ม
func TestManyFirewallPorts(t *testing.T) {
	done := make(chan error)
	go func() {
		runtime.LockOSThread() // ไม่ปลดล็อก เธรดนี้จบไปพร้อมเครือข่ายแยกของมัน
		if err := syscall.Unshare(syscall.CLONE_NEWNET); err != nil {
			done <- err
			return
		}
		var ports []fwPort
		for i := range 256 {
			ports = append(ports, fwPort{6, uint16(10000 + i), true})
		}
		done <- writeRules(families([]string{"2001:db8:1::/64", "2001:db8:2::/64"}), func(f ipFamily) [][]expr.Any { return firewallRules(f, ports) }, nil)
	}()
	if err := <-done; errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EPROTONOSUPPORT) || errors.Is(err, syscall.EOPNOTSUPP) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
}
