package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCapacity(t *testing.T) {
	for _, c := range []struct {
		level string
		sizes []uint64
		want  uint64
	}{
		{"single", []uint64{4, 2}, 6}, {"raid0", []uint64{4, 4}, 8}, {"raid1", []uint64{4, 4}, 4}, {"raid1", []uint64{8, 2, 2}, 4}, {"raid1", []uint64{4, 2, 2}, 4}, {"raid1", []uint64{2, 2, 2}, 3},
		{"raid10", []uint64{4, 4, 4, 4}, 8}, {"raid1c3", []uint64{4, 4, 4}, 4}, {"raid1c3", []uint64{9, 9, 2, 2}, 4}, {"raid1c3", []uint64{9, 2, 2}, 2}, {"raid1c3", []uint64{3, 3, 3, 3}, 4},
	} {
		if got := raidLevels[findLevel(c.level)].capacity(c.sizes); got != c.want {
			t.Errorf("%s %v: got %d want %d", c.level, c.sizes, got, c.want)
		}
	}
}

func fakeBtrfs(t *testing.T, missing int, dirs ...string) {
	old := sysBtrfs
	sysBtrfs = t.TempDir()
	t.Cleanup(func() { sysBtrfs = old })
	put := func(p, s string) {
		p = filepath.Join(sysBtrfs, "x", p)
		os.MkdirAll(filepath.Dir(p), 0755)
		os.WriteFile(p, []byte(s), 0644)
	}
	for _, d := range dirs {
		put("allocation/"+d+"/total_bytes", "1")
	}
	put("allocation/data/bytes_used", "1")
	for i := range 4 {
		m := "0"
		if i < missing {
			m = "1"
		}
		put("devinfo/"+string(rune('1'+i))+"/missing", m)
	}
}

func TestRaidOf(t *testing.T) {
	for _, c := range []struct {
		dirs    []string
		name    string
		mixed   bool
		spare   int
		missing int
	}{
		{[]string{"data/single", "metadata/dup", "system/dup"}, "single", false, 0, 1},
		{[]string{"data/single", "metadata/raid1", "system/raid1"}, "single", false, 0, 1},
		{[]string{"data/raid1", "metadata/raid1", "system/raid1"}, "raid1", false, 1, 1},
		{[]string{"data/raid1", "metadata/raid1", "system/raid1"}, "raid1", false, 1, 2},
		{[]string{"data/raid1c3", "metadata/raid1c3", "system/raid1c3"}, "raid1c3", false, 2, 2},
		{[]string{"data/raid10", "metadata/raid1", "system/raid1"}, "raid10", false, 1, 1},
		{[]string{"data/raid0", "data/raid1", "metadata/raid1", "system/raid1"}, "raid1", true, 0, 1}, // unfinished conversion
		{[]string{"data/raid1", "data/raid1c3", "metadata/raid1c3", "system/raid1c3"}, "raid1c3", true, 1, 1},
	} {
		fakeBtrfs(t, c.missing, c.dirs...)
		name, mixed, spare := raidOf("x")
		ids, total := missingDevs("x")
		if name != c.name || mixed != c.mixed || spare != c.spare || len(ids) != c.missing || total != 4 {
			t.Errorf("%v: got %s %v %d", c.dirs, name, mixed, spare)
		}
	}
}

func TestBalancePct(t *testing.T) {
	for in, want := range map[string]string{"Balance on '/data' is running\n3 out of about 12 chunks balanced (4 considered),  75% left\n": "25%", "No balance found on '/data'\n": "", "x -nan% left": "", "": ""} {
		if got := balancePct(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestRoomToMove(t *testing.T) {
	disk := func(size, free string) string {
		return "/dev/sda, ID: 1\n   Device size:     " + size + "\n   Device slack:     0\n   Data,RAID1:     1073741824\n   Unallocated:     " + free + "\n\n"
	}
	full, tb, small := disk("1000000000000", "1048576"), disk("1000000000000", "4000000000"), disk("629145600", "200000000")
	for _, c := range []struct {
		usage  string
		copies int
		want   bool
	}{{tb + tb, 2, true}, {tb + full, 2, false}, {tb + full + small, 2, true}, {tb + tb + full, 3, false}, {small, 1, true}, {"", 1, false}} {
		if got := roomToMove(c.usage, c.copies); got != c.want {
			t.Errorf("%d copies %q: %v", c.copies, c.usage, got)
		}
	}
}

func TestLostSpare(t *testing.T) {
	dev := func(name string, chunks ...string) string {
		s := name + ", ID: 1\n   Device size:     1000\n   Device slack:       0\n"
		for _, c := range chunks {
			s += "   " + c + ":     1000\n"
		}
		return s + "   Unallocated:     1\n\n"
	}
	c3 := []string{"Data,RAID1C3", "Metadata,RAID1C3", "System,RAID1C3"}
	for _, c := range []struct {
		usage   string
		missing int
		want    bool
	}{
		{dev("/dev/sda", append(c3, "Data,single")...) + dev("missing", c3...), 1, true}, // a single copy for now, on a disk that is still there
		{dev("/dev/sda", c3...) + dev("missing", c3...) + dev("missing", c3...), 2, true},
		{dev("missing", c3...) + dev("missing", c3...) + dev("missing", c3...), 3, false},
		{dev("/dev/sda", "Data,RAID0/2", "Metadata,RAID1") + dev("missing", "Data,RAID0/2", "Metadata,RAID1"), 1, false},
		{dev("missing", "Data,RAID10/4", "Metadata,RAID1"), 1, true},
		{dev("missing", "Data,single", "Metadata,RAID1"), 1, false},
		{dev("missing"), 1, true}, // an empty disk that never held data
	} {
		if text, got := missingText(c.missing, lostSpare(c.usage)); got != c.want {
			t.Errorf("%q: %v %s", c.usage, got, text)
		}
	}
}

func TestParseTarget(t *testing.T) {
	for in, want := range map[string]string{"raid1": "raid1", "raid1c3+spread": "raid1c3+", "raid5+spread": "", "": "", "+spread": ""} {
		level, spread := parseTarget(in)
		if spread {
			level += "+"
		}
		if level != want {
			t.Errorf("%q: got %q want %q", in, level, want)
		}
	}
}
