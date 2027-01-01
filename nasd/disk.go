package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

// Disk is a whole disk (not a partition)
type Disk struct {
	Name   string `json:"name"`
	Seq    string `json:"seq"` // number of this plug-in, in case sdX names change disks while the user is confirming
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Size   uint64 `json:"size"`
	Holds  string `json:"holds"` // what is on the disk, shown as a warning before formatting
	Use    string `json:"use"`   // "" free, "boot", "pool", "host" = the machine is using it
	super  *superblock
}

const poolLabel = "tinynas"

// loopPool is the loop device of a pool in a file (only on an existing Linux)
var loopPool atomic.Pointer[string]

type superblock struct {
	FSID       string
	Label      string
	DevID      uint64
	NumDevices uint64
	Generation uint64
}

const superOffset, superSize = 65536, 4096

func parseSuper(b []byte) *superblock {
	if len(b) < superSize || string(b[0x40:0x48]) != "_BHRfS_M" {
		return nil
	}
	u := b[0x20:0x30]
	label, _, _ := bytes.Cut(b[0x12b:0x22b], []byte{0})
	le := binary.LittleEndian
	return &superblock{
		FSID:       fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16]),
		Label:      string(label),
		Generation: le.Uint64(b[0x48:]),
		NumDevices: le.Uint64(b[0x88:]),
		DevID:      le.Uint64(b[0xc9:]),
	}
}

func readAt(dev string, off int64, n int) []byte {
	f, err := os.Open(dev)
	if err != nil {
		return nil
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, off); err != nil {
		return nil
	}
	return b
}

func sysStr(parts ...string) string {
	b, _ := os.ReadFile(filepath.Join(parts...))
	return strings.TrimSpace(string(b))
}

func listDisks(bootDisk, poolUUID string) []Disk {
	ents, _ := os.ReadDir("/sys/block")
	var out []Disk
	var uses map[string][]string
	if hosted != nil {
		uses = hostUses(poolUUID)
	}
	loop := loopPool.Load()
	for _, e := range ents {
		n := e.Name()
		file := loop != nil && n == *loop
		if !file && !(strings.HasPrefix(n, "sd") || strings.HasPrefix(n, "nvme") || strings.HasPrefix(n, "vd") || strings.HasPrefix(n, "mmcblk")) ||
			strings.Contains(n, "boot") || strings.Contains(n, "rpmb") {
			continue
		}
		dir := "/sys/block/" + n
		sectors, _ := strconv.ParseUint(sysStr(dir, "size"), 10, 64)
		if sectors == 0 { // a card reader without a card
			continue
		}
		d := Disk{Name: n, Seq: sysStr(dir, "diskseq"), Size: sectors * 512,
			Model: strings.TrimSpace(sysStr(dir, "device/vendor") + " " + sysStr(dir, "device/model"))}
		if strings.HasPrefix(n, "vd") || strings.HasPrefix(n, "nvme") {
			d.Model = sysStr(dir, "device/model")
		}
		if d.Serial = sysStr(dir, "device/serial"); d.Serial == "" {
			d.Serial = sysStr(dir, "serial")
		}
		if b, _ := os.ReadFile(dir + "/device/vpd_pg80"); d.Serial == "" && len(b) > 4 {
			d.Serial = strings.TrimSpace(strings.ToValidUTF8(string(b[4:]), ""))
		}
		d.super = parseSuper(readAt("/dev/"+n, superOffset, superSize))
		parts, _ := filepath.Glob(dir + "/" + n + "*/partition")
		if file {
			d.Model = "A file on this Linux machine"
		}
		switch {
		case n == bootDisk:
			d.Use, d.Holds = "boot", "TinyNAS system drive"
		case d.super != nil:
			d.Holds = "Btrfs"
			if d.super.Label != "" {
				d.Holds += " “" + strings.ToValidUTF8(d.super.Label, "?") + "”"
			}
			if poolUUID != "" && d.super.FSID == poolUUID {
				d.Use = "pool"
			}
		case slices.ContainsFunc(parts, func(p string) bool { return isBootSector(readAt("/dev/"+filepath.Base(filepath.Dir(p)), 0, 512)) }):
			d.Holds = "TinyNAS system drive with its own settings and users"
			if bootDisk != "" { // one that appeared late. It may be the one the kernel came from, so it must not be erased
				d.Use, d.Holds = "system", "Another TinyNAS system drive. Shut down and unplug the one you don't use"
			}
		case len(parts) > 0:
			d.Holds = fmt.Sprintf("Existing data, %d partition(s)", len(parts))
			if slices.ContainsFunc(parts, func(p string) bool { return isNTFS(readAt("/dev/"+filepath.Base(filepath.Dir(p)), 0, 512)) }) {
				d.Holds = d.Holds + ", including Windows"
			}
		case !allZero(readAt("/dev/"+n, 0, 4096)):
			d.Holds = "Has existing data"
		}
		if why := uses[n]; len(why) > 0 && d.Use != "pool" && !file {
			d.Use, d.Holds = "host", "Used by this Linux machine ("+strings.Join(why, ", ")+")"
		}
		out = append(out, d)
	}
	return out
}

// isNTFS includes drives locked with BitLocker. On a dual-boot machine the Windows disk isn't mounted, so it can still be chosen
func isNTFS(b []byte) bool {
	return len(b) > 11 && (string(b[3:11]) == "NTFS    " || string(b[3:11]) == "-FVE-FS-")
}

func allZero(b []byte) bool { return len(bytes.Trim(b, "\x00")) == 0 }

// findBoot finds the FAT partitions named TINYNAS and returns their names and the disks they are on
func findBoot() (found, disks []string) {
	ps, _ := filepath.Glob("/sys/block/*/*/partition")
	for _, p := range ps {
		dir := filepath.Dir(p)
		part, disk := filepath.Base(dir), filepath.Base(filepath.Dir(dir))
		if isBootSector(readAt("/dev/"+part, 0, 512)) {
			found, disks = append(found, part), append(disks, disk)
		}
	}
	return
}

func isBootSector(b []byte) bool {
	return len(b) == 512 && b[510] == 0x55 && b[511] == 0xaa &&
		(string(b[43:54]) == "TINYNAS    " || string(b[71:82]) == "TINYNAS    ")
}

// checkTargets makes sure the disks to erase are the ones the user saw, and that they are not in use
func checkTargets(disks []Disk, want []Disk, confirm string) ([]string, error) {
	var names []string
	for _, w := range want {
		i := -1
		for j, d := range disks {
			if d.Name == w.Name {
				i = j
			}
		}
		if i < 0 || disks[i].Seq != w.Seq {
			return nil, fmt.Errorf("Disk %s has changed. Please reload the page", w.Name)
		}
		if disks[i].Use != "" {
			return nil, fmt.Errorf("Disk %s is in use", w.Name)
		}
		for _, n := range names {
			if n == w.Name {
				return nil, fmt.Errorf("Disk %s was chosen twice", n)
			}
		}
		if hosted != nil {
			if err := idle(w.Name); err != nil {
				return nil, err
			}
		}
		names = append(names, w.Name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("No disk chosen")
	}
	if strings.Join(strings.Fields(confirm), " ") != strings.Join(names, " ") {
		return nil, fmt.Errorf("Type the disk name exactly to confirm: %s", strings.Join(names, " "))
	}
	return names, nil
}
