package main

import (
	"errors"
	"runtime"
	"syscall"
	"testing"

	"github.com/google/nftables/expr"
)

// the kernel answers every rule before we start reading. A normal buffer takes about ten ports, then the whole set fails
func TestManyFirewallPorts(t *testing.T) {
	done := make(chan error)
	go func() {
		runtime.LockOSThread() // not unlocked: this thread ends together with its own network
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
