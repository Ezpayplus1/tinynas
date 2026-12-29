package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The RAID types to choose from, all of Btrfs itself, from risky to safe.
// File system data (metadata) always has at least two copies, so after losing one disk the remaining files can still be read even without data copies.
// No RAID 5/6: in Btrfs they can still damage data when the power fails during a write, and its developers advise against them for real data

type raidLevel struct {
	Name   string
	Meta   string
	Copies int
	Min    int // fewest disks
}

var raidLevels = []raidLevel{
	{"single", "raid1", 1, 1},
	{"raid0", "raid1", 1, 2},
	{"raid1", "raid1", 2, 2},
	{"raid10", "raid1", 2, 4},
	{"raid1c3", "raid1c3", 3, 3},
}

func findLevel(name string) int {
	return slices.IndexFunc(raidLevels, func(l raidLevel) bool { return l.Name == name })
}

// pickLevel checks the wanted type against the number of disks. Not given = one disk without copies, two or more keep two copies
func pickLevel(name string, disks int) (raidLevel, error) {
	if name == "" {
		if name = "raid1"; disks == 1 {
			name = "single"
		}
	}
	i := findLevel(name)
	if i < 0 {
		return raidLevel{}, errors.New("Unknown RAID type")
	}
	if l := raidLevels[i]; disks < l.Min {
		return l, fmt.Errorf("This RAID type needs at least %d disks", l.Min)
	}
	return raidLevels[i], nil
}

func (l raidLevel) meta(disks int) string {
	if disks == 1 {
		return "dup"
	}
	return l.Meta
}

// capacity is the estimated space for files. Each copy must be on another disk, so a disk larger than the others may not be used fully
func (l raidLevel) capacity(sizes []uint64) uint64 {
	s := slices.Clone(sizes)
	slices.Sort(s)
	var sum uint64
	for _, n := range s {
		sum += n
	}
	best := sum / uint64(l.Copies)
	for k := 1; k < l.Copies && k <= len(s); k++ { // the k largest disks take one copy each, the rest must hold the others
		sum -= s[len(s)-k]
		best = min(best, sum/uint64(l.Copies-k))
	}
	return best
}

// profiles are the types this kind of data (data, metadata, system) really uses. More than one means a conversion isn't finished
func profiles(fsid, kind string) (out []string) {
	base := filepath.Join(sysBtrfs, fsid, "allocation", kind)
	ents, _ := os.ReadDir(base)
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(base, e.Name(), "total_bytes")); e.IsDir() && err == nil {
			out = append(out, e.Name())
		}
	}
	return
}

var sysBtrfs = "/sys/fs/btrfs"

// survives is how many disks can be lost with all data still there
func survives(profile string) int {
	switch profile {
	case "raid1", "raid10", "raid5":
		return 1
	case "raid1c3", "raid6":
		return 2
	case "raid1c4":
		return 3
	}
	return 0
}

// raidOf returns the pool's type (the safest when several are mixed) and how many disks can be lost, from its weakest part
func raidOf(fsid string) (name string, mixed bool, spare int) {
	data := profiles(fsid, "data")
	slices.SortFunc(data, func(a, b string) int { return findLevel(b) - findLevel(a) })
	spare = 9
	for _, k := range []string{"data", "metadata", "system"} {
		for _, p := range profiles(fsid, k) {
			spare = min(spare, survives(p))
		}
	}
	if len(data) == 0 {
		return "", false, 0
	}
	return data[0], len(data) > 1, spare
}

// missingDevs are the ids of the pool's missing disks
func missingDevs(fsid string) (ids []string, total int) {
	devs, _ := filepath.Glob(filepath.Join(sysBtrfs, fsid, "devinfo", "*"))
	for _, d := range devs {
		if sysStr(d, "missing") == "1" {
			ids = append(ids, filepath.Base(d))
		}
	}
	return ids, len(devs)
}

// deviceUsage is how much of each disk in the pool is used
func deviceUsage() string {
	s, _ := output(time.Minute, "/bin/btrfs", "device", "usage", "-b", dataDir)
	return s
}

var chunkRe = regexp.MustCompile(`(?m)^\s+(?:Data|Metadata|System)[^,\n]*,([A-Za-z0-9]+)(?:/\d+)?:`)

// lostSpare is how many disks the data that was on the missing ones can lose. It can't look at the whole pool,
// because things written while a disk is missing may have a single copy for now, but on a disk that is still there
func lostSpare(usage string) int {
	spare := 9
	for _, dev := range strings.Split(usage, "\n\n") {
		if !strings.HasPrefix(strings.TrimSpace(dev), "missing") {
			continue
		}
		for _, m := range chunkRe.FindAllStringSubmatch(dev, -1) {
			spare = min(spare, survives(strings.ToLower(m[1])))
		}
	}
	return spare
}

// missingText explains what a missing disk means, and whether a new disk brings the data back
func missingText(missing, spare int) (text string, fixable bool) {
	switch {
	case missing > spare:
		return fmt.Sprintf("%d disk(s) missing, with no copies of the data on them. Only files on the remaining disks can be read. Try putting the old disk back and rebooting first. If that doesn't work, copy out the files you can still read", missing), false
	case missing == spare:
		return fmt.Sprintf("%d disk(s) missing. All data is still here, but there are no spare copies left. Read-only until the disk is replaced", missing), true
	}
	return fmt.Sprintf("%d disk(s) missing. All data is still here. Read-only until the disk is replaced", missing), true
}

func balanceArgs(l raidLevel, disks int, soft bool) []string {
	tail := ""
	if soft { // skip parts that already have this type
		tail = ",soft"
	}
	return []string{"balance", "start", "-dconvert=" + l.Name + tail, "-mconvert=" + l.meta(disks) + tail, dataDir}
}

// reshape adds disks and changes the RAID type while in use. The data is converted in the background
func (p *Pool) reshape(level string, names []string, disks []Disk) error {
	fsid, state, _ := p.get()
	p.mu.Lock()
	busy, file := p.busy, p.loop != nil
	p.mu.Unlock()
	missing, have := missingDevs(fsid)
	switch {
	case state != "ok" || len(missing) > 0:
		return errors.New("Storage must be in its normal state first")
	case file:
		return errors.New("Storage inside a file can't change to RAID. It must be created from whole disks")
	case busy:
		return errors.New("Data is being rearranged. Wait for it to finish first")
	}
	total := have + len(names)
	l, err := pickLevel(level, total)
	if err != nil {
		return err
	}
	now, mixed, _ := raidOf(fsid)
	if undone, _ := raidTarget(); len(names) == 0 && now == l.Name && !mixed && undone == "" {
		return errors.New("This RAID type is already in use")
	}
	var sizes []uint64
	for _, d := range disks {
		if d.super != nil && d.super.FSID == fsid || slices.Contains(names, d.Name) {
			sizes = append(sizes, d.Size)
		}
	}
	var fs syscall.Statfs_t
	syncPool() // files still in memory aren't counted
	if err := syscall.Statfs(dataDir, &fs); err != nil {
		return err
	}
	// leave room for moving chunk by chunk and for metadata, or Btrfs gets stuck halfway
	if used, room := (fs.Blocks-fs.Bfree)*uint64(fs.Bsize), l.capacity(sizes); used+used/10+min(room/10, 10<<30) > room {
		return fmt.Errorf("Not enough space. There is %.1f GB of data, but this type holds about %.1f GB", float64(used)/1e9, float64(room)/1e9)
	}
	for _, n := range names {
		if err := wipe("/dev/" + n); err != nil {
			return err
		}
	}
	if len(names) > 0 {
		args := []string{"device", "add", "-f"}
		for _, n := range names {
			args = append(args, "/dev/"+n)
		}
		if err := run(5*time.Minute, "/bin/btrfs", append(args, dataDir)...); err != nil {
			return err
		}
	}
	// after adding disks all data must be spread again, or the full old disks have no room for copies to pair with the new one
	// combined space doesn't need it, new files go to the emptier disk
	undone, spread := raidTarget()
	spread = l.Name != "single" && (len(names) > 0 || spread && undone == l.Name)
	if err := setRaidTarget(l.Name, spread); err != nil {
		return err
	}
	p.startBalance(l.Name, spread)
	return nil
}

// targetAttr remembers the chosen type in the pool itself until the conversion ends, so it can go on after a power cut or a stop.
// spreadMark is added if spreading data to new disks hasn't started. Once started, the kernel remembers the rest
const targetAttr, spreadMark = "trusted.tinynas.raid", "+spread"

func raidTarget() (level string, spread bool) {
	b := make([]byte, 32)
	n, err := unix.Getxattr(dataDir, targetAttr, b)
	if err != nil {
		return "", false
	}
	return parseTarget(string(b[:n]))
}

func parseTarget(s string) (level string, spread bool) {
	level, spread = strings.CutSuffix(s, spreadMark)
	if findLevel(level) < 0 {
		return "", false
	}
	return
}

func setRaidTarget(level string, spread bool) error {
	if spread {
		level += spreadMark
	}
	return unix.Setxattr(dataDir, targetAttr, []byte(level), 0)
}

func syncPool() {
	if d, err := os.Open(dataDir); err == nil {
		unix.Syncfs(int(d.Fd()))
		d.Close()
	}
}

var usageRe = regexp.MustCompile(`(?m)^\s+(Device size|Unallocated):\s+(\d+)`)

// roomToMove: Btrfs takes disk space in chunks. A conversion needs enough space not taken yet, on enough disks for every copy.
// Without it the file system stops writing halfway (usage is the output of btrfs device usage -b)
func roomToMove(usage string, copies int) bool {
	ok, size := 0, uint64(0)
	for _, m := range usageRe.FindAllStringSubmatch(usage, -1) {
		n, _ := strconv.ParseUint(m[2], 10, 64)
		if m[1] == "Device size" {
			size = n
		} else if n >= min(size/10, 3<<30) {
			ok++
		}
	}
	return ok >= copies
}

// startBalance converts or spreads data in the background. If the kernel is going on with a job after booting, it waits for that first
func (p *Pool) startBalance(level string, spread bool) {
	p.mu.Lock()
	p.busy, p.progress, p.note = true, "", ""
	p.mu.Unlock()
	go func() {
		err := p.convert(level, spread)
		if p.isClosing() { // paused at shutdown, the kernel goes on at the next boot
			return
		}
		fsid, _, _ := p.get()
		name, mixed, _ := raidOf(fsid)
		if err == nil && mixed {
			err = errors.New("some data has not been converted yet")
		}
		note, ev := "", Alert{Title: "Finished rearranging data", Text: "Storage now uses " + raidTitle(name)}
		if err != nil {
			logf("balance: %v", err)
			note = "Rearranging didn't finish: " + balanceError(err) + ". All files still work. Choose the RAID type and start again to continue"
			ev = Alert{Title: "Couldn't change RAID", Text: note, Urgent: true}
			if level != "" { // remember it, so it can go on when asked again or at the next boot
				setRaidTarget(level, spread)
			}
		} else {
			unix.Removexattr(dataDir, targetAttr)
		}
		p.mu.Lock()
		p.busy, p.progress, p.note = false, "", note
		p.mu.Unlock()
		p.event(ev)
	}()
}

// isClosing waits until the pool is unmounted if it is closing. A paused btrfs command ends as if it succeeded, so ask before the next step
func (p *Pool) isClosing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closing
}

func (p *Pool) convert(level string, spread bool) error {
	if strings.Contains(balanceStatus(), "Balance on") {
		if err := p.runBalance(nil); err != nil {
			return err
		}
	}
	i := findLevel(level)
	if i < 0 {
		return nil
	}
	fsid, _, _ := p.get()
	l := raidLevels[i]
	copies := max(2, l.Copies)
	if l.Name == "raid10" {
		copies = l.Min
	}
	_, total := missingDevs(fsid)
	if total == 1 {
		copies = 1
	}
	// old disks that are fully taken must give back space first: join half-empty chunks, then move nearly full ones into free space in other chunks or the new disk
	for _, pick := range []string{"-dusage=70", "-dusage=99,limit=16"} {
		if roomToMove(deviceUsage(), copies) {
			break
		}
		if err := p.runBalance([]string{"balance", "start", pick, dataDir}); err != nil && !strings.Contains(err.Error(), "No space left") {
			return err
		}
		if p.isClosing() {
			return nil
		}
	}
	if !roomToMove(deviceUsage(), copies) {
		return errors.New("The current disks are too full to move data around. Delete some files or restore points first")
	}
	if err := setRaidTarget(l.Name, false); err != nil {
		return err
	}
	return p.runBalance(balanceArgs(l, total, !spread))
}

func raidTitle(name string) string {
	if t, ok := map[string]string{"single": "Combined space, no copies", "raid0": "RAID 0", "raid1": "RAID 1, two copies", "raid10": "RAID 10", "raid1c3": "RAID 1, three copies"}[name]; ok {
		return t
	}
	return strings.ToUpper(name)
}

func balanceError(err error) string {
	s := err.Error()
	if strings.Contains(s, "No space left") {
		return "Not enough space. Delete some files or restore points first"
	}
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s) > 200 {
		s = s[i+2:]
	}
	return s
}

func (p *Pool) runBalance(args []string) error {
	done := make(chan error, 1)
	if args != nil {
		go func() { done <- run(90*24*time.Hour, "/bin/btrfs", args...) }()
	}
	for {
		select {
		case err := <-done:
			return err
		case <-time.After(2 * time.Second):
		}
		out := balanceStatus()
		p.mu.Lock()
		p.progress = balancePct(out)
		p.mu.Unlock()
		if args == nil && !strings.Contains(out, "Balance on") {
			return nil
		}
	}
}

// balanceStatus: this command returns 1 while a job is running, so look at the text
func balanceStatus() string {
	out, _ := exec.Command("/bin/btrfs", "balance", "status", dataDir).CombinedOutput()
	return string(out)
}

// balancePct turns "97% left" into the part that is done
func balancePct(s string) string {
	var left int
	if i := strings.LastIndex(s, "% left"); i > 0 {
		j := strings.LastIndexAny(s[:i], " \n") + 1
		if _, err := fmt.Sscan(s[j:i], &left); err == nil && left >= 0 && left <= 100 {
			return fmt.Sprintf("%d%%", 100-left)
		}
	}
	return ""
}
