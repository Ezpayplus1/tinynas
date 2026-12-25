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

// Disk คือดิสก์ทั้งลูก (ไม่ใช่พาร์ทิชัน)
type Disk struct {
	Name   string `json:"name"`
	Seq    string `json:"seq"` // เลขประจำการเสียบแต่ละครั้ง กันชื่อ sdX สลับลูกระหว่างที่ผู้ใช้กำลังยืนยัน
	Model  string `json:"model"`
	Serial string `json:"serial"`
	Size   uint64 `json:"size"`
	Holds  string `json:"holds"` // สิ่งที่อยู่บนดิสก์ ใช้เตือนก่อนฟอร์แมต
	Use    string `json:"use"`   // "" ว่าง, "boot", "pool", "host" = เครื่องใช้อยู่
	super  *superblock
}

const poolLabel = "tinynas"

// loopPool คือชื่อ loop device ของพูลในไฟล์ (มีเฉพาะบน Linux ที่มีอยู่แล้ว)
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
		if sectors == 0 { // ช่องอ่านการ์ดที่ไม่มีการ์ด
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
			d.Model = "ไฟล์ใน Linux เครื่องนี้"
		}
		switch {
		case n == bootDisk:
			d.Use, d.Holds = "boot", "TinyNAS (USB บูต)"
		case d.super != nil:
			d.Holds = "Btrfs"
			if d.super.Label != "" {
				d.Holds += " “" + strings.ToValidUTF8(d.super.Label, "?") + "”"
			}
			if poolUUID != "" && d.super.FSID == poolUUID {
				d.Use = "pool"
			}
		case len(parts) > 0:
			d.Holds = fmt.Sprintf("มีข้อมูลเดิม %d พาร์ทิชัน", len(parts))
			if slices.ContainsFunc(parts, func(p string) bool { return isNTFS(readAt("/dev/"+filepath.Base(filepath.Dir(p)), 0, 512)) }) {
				d.Holds += " รวมถึง Windows"
			}
		case !allZero(readAt("/dev/"+n, 0, 4096)):
			d.Holds = "มีข้อมูลเดิม"
		}
		if why := uses[n]; len(why) > 0 && d.Use != "pool" && !file {
			d.Use, d.Holds = "host", "Linux เครื่องนี้ใช้อยู่ ("+strings.Join(why, ", ")+")"
		}
		out = append(out, d)
	}
	return out
}

// isNTFS รวมไดรฟ์ที่ล็อกด้วย BitLocker ในเครื่องที่ลงสองระบบ ดิสก์ของ Windows ไม่ได้ถูกเปิดใช้ จึงยังเลือกได้
func isNTFS(b []byte) bool {
	return len(b) > 11 && (string(b[3:11]) == "NTFS    " || string(b[3:11]) == "-FVE-FS-")
}

func allZero(b []byte) bool { return len(bytes.Trim(b, "\x00")) == 0 }

// findBoot หาพาร์ทิชัน FAT ชื่อ TINYNAS คืน (พาร์ทิชัน, ดิสก์แม่)
func findBoot() (string, string) {
	ps, _ := filepath.Glob("/sys/block/*/*/partition")
	for _, p := range ps {
		dir := filepath.Dir(p)
		part, disk := filepath.Base(dir), filepath.Base(filepath.Dir(dir))
		if isBootSector(readAt("/dev/"+part, 0, 512)) {
			return part, disk
		}
	}
	return "", ""
}

func isBootSector(b []byte) bool {
	return len(b) == 512 && b[510] == 0x55 && b[511] == 0xaa &&
		(string(b[43:54]) == "TINYNAS    " || string(b[71:82]) == "TINYNAS    ")
}

// checkTargets ยืนยันว่าดิสก์ที่จะล้างคือดิสก์ที่ผู้ใช้เห็นจริง และไม่ได้ใช้งานอยู่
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
			return nil, fmt.Errorf("ดิสก์ %s เปลี่ยนไปแล้ว กรุณาโหลดหน้าใหม่", w.Name)
		}
		if disks[i].Use != "" {
			return nil, fmt.Errorf("ดิสก์ %s กำลังใช้งานอยู่", w.Name)
		}
		for _, n := range names {
			if n == w.Name {
				return nil, fmt.Errorf("เลือกดิสก์ %s ซ้ำ", n)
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
		return nil, fmt.Errorf("ยังไม่ได้เลือกดิสก์")
	}
	if strings.Join(strings.Fields(confirm), " ") != strings.Join(names, " ") {
		return nil, fmt.Errorf("พิมพ์ชื่อดิสก์ให้ตรงเพื่อยืนยัน: %s", strings.Join(names, " "))
	}
	return names, nil
}
