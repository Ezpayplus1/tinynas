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

// Plugins that ask for "docker": true.
//
// In TinyNAS OS the plugin brings its own dockerd, so it gets a box with root rights (enterDocker), unlike other plugins.
// On an existing Linux it uses that machine's Docker. nasd only passes the socket on, and the plugin stays in the normal box.
// Both amount to root rights, so turning it on needs the admin password, and the owner of a Linux machine can forbid it with --no-web-update.
//
// dockerd is told not to touch the firewall. Container ports are opened by docker-proxy, a normal program on the machine,
// so they follow the same rules as other plugins: only from home and VPN. The plugin reports the open ports in its status file

const (
	dockerOwn   = "own"  // dockerd is in the plugin
	dockerHost  = "host" // uses the machine's
	dockerTable = "tinynas-docker"
	dockerGrace = 30 * time.Second // containers get 15 seconds to close their databases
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
	Data   string `json:"data"`   // the plugin's storage as dockerd sees it
	Shares string `json:"shares"` // the folder with all shares as dockerd sees it
	UID    int    `json:"uid"`
}

func (p installed) dockerInfo() dockerInfo {
	if dockerMode() == dockerOwn {
		return dockerInfo{true, "/data", "/shares", nasID}
	}
	return dockerInfo{false, hostPool + strings.TrimPrefix(p.dir, dataDir) + "/data", hostPool, nasID}
}

// dockerAllowed: an owner who doesn't let NAS admins replace programs running as root doesn't allow this either
func dockerAllowed() error {
	if hosted != nil && !hosted.WebUpdate {
		return errors.New("The machine's owner doesn't let NAS admins run programs with root rights (installed with --no-web-update), so this plugin can't be used")
	}
	return nil
}

// ---- container networks in TinyNAS OS ----

const (
	metaIIFKind = expr.MetaKey(26) // the kind of interface, such as "bridge". The library has no name for it yet
	metaOIFKind = expr.MetaKey(27)
)

// matchBridge only works as "equal". Real LAN cards have no kind to read, and the kernel then skips the rule even if it says "not a bridge"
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

// dockerNet lets containers reach the outside, but the NAS doesn't become a router for others, and the networks of different apps can't see each other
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
	within := slices.Concat(matchBridge(metaIIFKind), matchBridge(metaOIFKind)) // from one app's network to another app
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

// closeDockerNet removes what dockerd left in the system's network namespace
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

// removeCgroup deletes the whole branch. Containers make branches inside it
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

// dockerMemory always keeps some memory for file storage
func dockerMemory(total uint64) uint64 {
	return max(min(total*3/4, total-min(total, 512<<20)), total/2)
}

// ---- the box of a plugin with dockerd, runs in a child process ----

// dockerDevices are the devices containers may ask for. The NAS disks are not here, so nobody can overwrite them by accident
var dockerDevices = []string{"null", "zero", "full", "random", "urandom", "tty", "net/tun", "fuse", "kvm", "dri", "ttyUSB*", "ttyACM*"}

func enterDocker(s sandboxSpec) error {
	const nosuid, noexec, nodev = unix.MS_NOSUID, unix.MS_NOEXEC, unix.MS_NODEV
	// the cgroup namespace must be entered after joining the plugin's cgroup, so that it is seen as the root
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

// ---- the machine's Docker ----

// relayDocker passes the machine's Docker socket on to the plugin. It connects anew each time, so it works as soon as the owner installs or starts Docker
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
					d.(*net.UnixConn).CloseWrite() // attach closes the sending side first and still waits for the answer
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

// ---- container ports ----

// containerPorts reads the ports the plugin reports. The system's own ports can't be asked for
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

// followPorts opens the firewall for the ports containers really have open. When a container stops, its port closes too
func (p *pluginProc) followPorts(ctx context.Context, pl *Plugins) {
	for ; ctx.Err() == nil; sleepCtx(ctx, 2*time.Second) {
		ports := readReport(p.spec.ID).Ports
		pl.mu.Lock()
		if ctx.Err() == nil && !slices.Equal(ports, p.ports) {
			p.ports = ports
			if err := pl.openPorts(); err != nil {
				logf("plugin firewall: %v", err)
				p.ports = nil // try again next round
			}
		}
		pl.mu.Unlock()
	}
}

// fwSet is every port the plugins want
type fwSet struct {
	Plugins    []fwPort
	Containers []fwPort
	Docker     bool // the Docker plugin is on and allowed over VPN
}

func (s fwSet) equal(o fwSet) bool {
	a, _ := json.Marshal(s)
	b, _ := json.Marshal(o)
	return string(a) == string(b)
}

// openPorts: the caller must hold pl.mu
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
