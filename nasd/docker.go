package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

// ปลั๊กอินที่ขอ "docker": true
//
// ใน TinyNAS OS ปลั๊กอินพา dockerd มาเอง จึงได้กล่องแบบที่มีสิทธิ์ root (enterDocker) คนละแบบกับปลั๊กอินทั่วไป
// บน Linux ที่มีอยู่แล้ว ใช้ Docker ของเครื่องนั้น nasd แค่ส่งต่อ socket ให้ ปลั๊กอินอยู่ในกล่องปกติ
// ทั้งสองแบบเท่ากับให้สิทธิ์ root จึงต้องใส่รหัสผู้ดูแลตอนเปิด และเจ้าของเครื่อง Linux ปิดได้ด้วย --no-web-update
//
// dockerd ถูกสั่งไม่ให้แตะไฟร์วอลล์ พอร์ตของคอนเทนเนอร์เปิดด้วย docker-proxy ซึ่งเป็นโปรแกรมธรรมดาในเครื่อง
// จึงผ่านกฎชุดเดียวกับปลั๊กอินอื่น: เข้าได้เฉพาะในบ้านและ VPN พอร์ตไหนเปิดอยู่ปลั๊กอินบอกมาในไฟล์สถานะ

const (
	dockerOwn   = "own"  // dockerd อยู่ในปลั๊กอิน
	dockerHost  = "host" // ใช้ของเครื่อง
	dockerTable = "tinynas-docker"
	dockerGrace = 30 * time.Second // คอนเทนเนอร์มีเวลา 15 วินาทีให้ปิดฐานข้อมูล
)

var dockerModules = []string{"overlay", "veth", "bridge", "nft_ct", "nft_chain_nat", "nft_masq", "nft_nat"}

func dockerMode() string {
	if hosted != nil {
		return dockerHost
	}
	return dockerOwn
}

type dockerInfo struct {
	Own    bool   `json:"own"`
	Data   string `json:"data"`   // ที่เก็บของปลั๊กอิน มองจาก dockerd
	Shares string `json:"shares"` // โฟลเดอร์ที่มีแชร์ทั้งหมด มองจาก dockerd
	UID    int    `json:"uid"`
}

func (p installed) dockerInfo() dockerInfo {
	if dockerMode() == dockerOwn {
		return dockerInfo{true, "/data", "/shares", nasID}
	}
	return dockerInfo{false, hostPool + strings.TrimPrefix(p.dir, dataDir) + "/data", hostPool, nasID}
}

// dockerAllowed: เจ้าของเครื่องที่ไม่ยอมให้ผู้ดูแล NAS เปลี่ยนโปรแกรมที่รันเป็น root ก็ไม่ยอมเรื่องนี้ด้วย
func dockerAllowed() error {
	if hosted != nil && !hosted.WebUpdate {
		return errors.New("เจ้าของเครื่องไม่อนุญาตให้ผู้ดูแล NAS รันโปรแกรมด้วยสิทธิ์ root (ติดตั้งด้วย --no-web-update) จึงใช้ปลั๊กอินนี้ไม่ได้")
	}
	return nil
}

// ---- เครือข่ายของคอนเทนเนอร์ใน TinyNAS OS ----

const (
	metaIIFKind = expr.MetaKey(26) // ชนิดของการ์ด เช่น "bridge" ไลบรารียังไม่มีชื่อให้
	metaOIFKind = expr.MetaKey(27)
)

// matchBridge ใช้ได้แต่แบบเท่ากับ การ์ดแลนจริงไม่มีชนิดให้อ่าน เคอร์เนลข้ามกฎนั้นไปเลยแม้จะเขียนว่า “ไม่ใช่ bridge”
func matchBridge(key expr.MetaKey) []expr.Any {
	b := make([]byte, 16)
	copy(b, "bridge")
	return []expr.Any{&expr.Meta{Key: key, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: b}}
}

func matchKnown() []expr.Any { // ct state established,related
	mask := binary.NativeEndian.AppendUint32(nil, expr.CtStateBitESTABLISHED|expr.CtStateBitRELATED)
	return []expr.Any{&expr.Ct{Key: expr.CtKeySTATE, Register: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: mask, Xor: make([]byte, 4)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: make([]byte, 4)}}
}

// dockerNet ให้คอนเทนเนอร์ออกไปข้างนอกได้ แต่ NAS ไม่กลายเป็นเราเตอร์ให้เครื่องอื่น และเครือข่ายของแต่ละแอปมองไม่เห็นกัน
func dockerNet() error {
	c, err := nftConn()
	if err != nil {
		return err
	}
	drop, accept := nftables.ChainPolicyDrop, nftables.ChainPolicyAccept
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: dockerTable})
	c.FlushTable(t)
	fwd := c.AddChain(&nftables.Chain{Name: "forward", Table: t, Type: nftables.ChainTypeFilter, Hooknum: nftables.ChainHookForward, Priority: nftables.ChainPriorityFilter, Policy: &drop})
	nat := c.AddChain(&nftables.Chain{Name: "nat", Table: t, Type: nftables.ChainTypeNAT, Hooknum: nftables.ChainHookPostrouting, Priority: nftables.ChainPriorityNATSource, Policy: &accept})
	within := slices.Concat(matchBridge(metaIIFKind), matchBridge(metaOIFKind)) // จากเครือข่ายของแอปหนึ่งไปอีกแอป
	for _, r := range []struct {
		ch *nftables.Chain
		e  []expr.Any
	}{
		{fwd, append(matchKnown(), &expr.Verdict{Kind: expr.VerdictAccept})},
		{fwd, append(slices.Clone(within), &expr.Verdict{Kind: expr.VerdictDrop})},
		{fwd, append(matchBridge(metaIIFKind), &expr.Verdict{Kind: expr.VerdictAccept})},
		{nat, append(slices.Clone(within), &expr.Verdict{Kind: expr.VerdictReturn})},
		{nat, append(matchBridge(metaIIFKind), &expr.Masq{})},
	} {
		c.AddRule(&nftables.Rule{Table: t, Chain: r.ch, Exprs: r.e})
	}
	if err := c.Flush(); err != nil {
		return err
	}
	return os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0644)
}

// closeDockerNet เก็บของที่ dockerd ทิ้งไว้ใน network namespace ของระบบ
func closeDockerNet() {
	os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("0"), 0644)
	if c, err := nftConn(); err == nil {
		t := &nftables.Table{Family: nftables.TableFamilyIPv4, Name: dockerTable}
		c.AddTable(t)
		c.DelTable(t)
		c.Flush()
	}
	bridges, _ := filepath.Glob("/sys/class/net/*/bridge")
	for _, b := range bridges {
		run(5*time.Second, "/bin/busybox", "ip", "link", "del", filepath.Base(filepath.Dir(b)))
	}
}

// ---- cgroup ----

// removeCgroup ลบทั้งกิ่ง คอนเทนเนอร์สร้างกิ่งย่อยไว้ข้างใน
func removeCgroup(dir string) {
	os.WriteFile(dir+"/cgroup.kill", []byte("1"), 0644)
	for end := time.Now().Add(5 * time.Second); strings.Contains(sysStr(dir, "cgroup.events"), "populated 1") && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	var dirs []string
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	slices.Reverse(dirs)
	for _, d := range dirs {
		os.Remove(d)
	}
}

// dockerMemory กันแรมไว้ให้การเก็บไฟล์เสมอ
func dockerMemory(total uint64) uint64 {
	return max(min(total*3/4, total-min(total, 512<<20)), total/2)
}

// ---- กล่องของปลั๊กอินที่มี dockerd รันในโปรเซสลูก ----

// dockerDevices คืออุปกรณ์ที่คอนเทนเนอร์ขอใช้ได้ ไม่มีดิสก์ของ NAS ในนี้ จะได้ไม่มีใครเผลอเขียนทับ
var dockerDevices = []string{"null", "zero", "full", "random", "urandom", "tty", "net/tun", "fuse", "kvm", "dri", "ttyUSB*", "ttyACM*"}

func enterDocker(s sandboxSpec) error {
	const nosuid, noexec, nodev = unix.MS_NOSUID, unix.MS_NOEXEC, unix.MS_NODEV
	// ต้องเข้า cgroup namespace หลังจากอยู่ใน cgroup ของปลั๊กอินแล้ว จะได้เห็นเป็นราก
	if err := errors.Join(unix.Unshare(unix.CLONE_NEWCGROUP), unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""),
		unix.Mount("docker", sandboxRoot, "tmpfs", nosuid, "size=16m,mode=755")); err != nil {
		return err
	}
	in := func(p string) string { return sandboxRoot + p }
	if err := s.layout("/dev/net", "/sys", "/var", "/root", "/opt/containerd"); err != nil {
		return err
	}
	err := errors.Join(
		os.Symlink("/run", in("/var/run")),
		bindInto(s.Dir+"/pkg", in("/app"), unix.MS_RDONLY|nodev),
		bindInto(s.Dir+"/data", in("/data"), 0),
		bindInto(s.Dir+"/tmp", in("/tmp"), nodev),
		bindInto(s.runDir(), in("/run"), nodev),
		unix.Mount("proc", in("/proc"), "proc", nosuid|nodev|noexec, ""),
		unix.Mount("sysfs", in("/sys"), "sysfs", nosuid|nodev|noexec, ""),
		unix.Mount("cgroup2", in(cgroupRoot), "cgroup2", nosuid|nodev|noexec, ""),
		s.common())
	for _, d := range []string{"/dev/pts", "/dev/shm"} {
		err = errors.Join(err, os.MkdirAll(in(d), 0755))
	}
	err = errors.Join(err, unix.Mount("devpts", in("/dev/pts"), "devpts", nosuid|noexec, "newinstance,ptmxmode=0666,mode=0620"),
		unix.Mount("shm", in("/dev/shm"), "tmpfs", nosuid|nodev|noexec, "size=64m,mode=1777"), os.Symlink("pts/ptmx", in("/dev/ptmx")))
	for i, n := range []string{"fd", "stdin", "stdout", "stderr"} {
		to := "/proc/self/fd"
		if i > 0 {
			to += "/" + strconv.Itoa(i-1)
		}
		err = errors.Join(err, os.Symlink(to, in("/dev/"+n)))
	}
	for _, g := range dockerDevices {
		found, _ := filepath.Glob("/dev/" + g)
		for _, d := range found {
			err = errors.Join(err, bindInto(d, in(d), noexec))
		}
	}
	for _, b := range s.Binds {
		err = errors.Join(err, bindInto(b.Src, in(b.Dst), nodev))
	}
	if err != nil {
		return err
	}
	if err := switchRoot(); err != nil {
		return err
	}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: 1024, Max: 524288}); err != nil {
		return err
	}
	p := "/app/" + s.Exec[0]
	return fmt.Errorf("%s: %w", p, syscall.Exec(p, append([]string{p}, s.Exec[1:]...), os.Environ()))
}

// ---- Docker ของเครื่อง ----

// relayDocker ส่งต่อ socket ของ Docker ในเครื่องให้ปลั๊กอิน ต่อใหม่ทุกครั้ง จึงใช้ได้ทันทีที่เจ้าของเครื่องติดตั้งหรือเปิด Docker
func relayDocker(ctx context.Context, sock, target string, uid int) error {
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := errors.Join(os.Chown(sock, uid, uid), os.Chmod(sock, 0600)); err != nil {
		l.Close()
		return err
	}
	context.AfterFunc(ctx, func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				d, err := net.Dial("unix", target)
				if err != nil {
					return
				}
				defer d.Close()
				defer context.AfterFunc(ctx, func() { c.Close(); d.Close() })()
				done := make(chan struct{})
				go func() {
					io.Copy(d, c)
					d.(*net.UnixConn).CloseWrite() // attach ปิดฝั่งส่งก่อนแล้วยังรออ่านคำตอบ
					close(done)
				}()
				io.Copy(c, d)
				c.(*net.UnixConn).CloseWrite()
				<-done
			}()
		}
	}()
	return nil
}

// ---- พอร์ตของคอนเทนเนอร์ ----

// containerPorts อ่านพอร์ตที่ปลั๊กอินรายงาน พอร์ตของระบบเองขอไม่ได้
func containerPorts(list []string, vpn bool) (out []fwPort) {
	for _, s := range list {
		n, proto, _ := strings.Cut(s, "/")
		port, err := strconv.ParseUint(n, 10, 16)
		p := fwPort{6, uint16(port), vpn}
		if proto == "udp" {
			p.Proto = 17
		}
		system := p.Proto == 6 && (int(port) == httpPort() || int(port) == httpsPort() || port == 445) || p.Proto == 17 && (port == 68 || port == 41641)
		if err != nil || port == 0 || proto != "tcp" && proto != "udp" || system || slices.Contains(out, p) || len(out) == 256 {
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b fwPort) int { return int(a.Port)*64 + int(a.Proto) - int(b.Port)*64 - int(b.Proto) })
	return
}

// followPorts เปิดไฟร์วอลล์ตามพอร์ตที่คอนเทนเนอร์เปิดอยู่จริง ปิดคอนเทนเนอร์แล้วพอร์ตก็ปิดตาม
func (p *pluginProc) followPorts(ctx context.Context, pl *Plugins) {
	for ; ctx.Err() == nil; sleepCtx(ctx, 2*time.Second) {
		ports := readReport(p.spec.ID).Ports
		pl.mu.Lock()
		if ctx.Err() == nil && !slices.Equal(ports, p.ports) {
			p.ports = ports
			if err := pl.openPorts(); err != nil {
				logf("plugin firewall: %v", err)
				p.ports = nil // ลองใหม่รอบหน้า
			}
		}
		pl.mu.Unlock()
	}
}

// fwSet คือพอร์ตทั้งหมดที่ปลั๊กอินต้องการ
type fwSet struct {
	Plugins    []fwPort
	Containers []fwPort
	Docker     bool // ปลั๊กอิน Docker เปิดอยู่และยอมให้ใช้ผ่าน VPN
}

func (s fwSet) equal(o fwSet) bool {
	a, _ := json.Marshal(s)
	b, _ := json.Marshal(o)
	return string(a) == string(b)
}

// openPorts ผู้เรียกต้องถือ pl.mu
func (pl *Plugins) openPorts() error {
	want := fwSet{Plugins: pl.declared}
	for _, p := range pl.run {
		if p.spec.Docker != "" {
			want.Docker = want.Docker || p.vpn
			want.Containers = append(want.Containers, containerPorts(p.ports, p.vpn)...)
		}
	}
	if want.equal(pl.opened) {
		return nil
	}
	if err := installFirewall(want); err != nil {
		return err
	}
	pl.opened = want
	return nil
}
