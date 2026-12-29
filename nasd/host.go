package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// TinyNAS on an existing Linux.
//
// systemd starts "nasd host" (the launcher), which starts itself again in new namespaces with folders arranged as in TinyNAS OS.
// The inner nasd then runs as PID 1 of its own group, so most of the code is shared with the OS and doesn't need to know where it runs.
//
// This is all it touches on the machine. Everything is gone when the service stops, except the settings folder
//   - the pool appears at /srv/tinynas, because ksmbd in the kernel looks from the machine's folders, not ours
//   - an nftables table named tinynas that only covers the NAS ports
// It doesn't set the IP or the time, shut down the machine, or format disks the machine uses

const (
	hostArg0   = "tinynas-host"
	hostEnv    = "TINYNAS_HOST"
	hostConfig = "/var/lib/tinynas" // on the machine. The inner one sees it as /boot
	hostPool   = "/srv/tinynas"
	hostRun    = "/run/tinynas"
	hostUser   = "tinynas"
	hostProc   = "/host/proc" // the machine's /proc as the inner one sees it
	hostRoot   = hostProc + "/1/root"
	smbMarker  = "smb.running"  // if this file exists, we started ksmbd in the kernel
	exitAgain  = 75             // tells systemd to start again
	hostStop   = syscall.SIGHUP // the launcher tells the inner one to stop
)

// Host is set when running on an existing Linux. In TinyNAS OS it is nil
type Host struct {
	ID    int `json:"id"` // owner of the files as the machine sees them. On disk it is always 1000, so disks can move to and from TinyNAS OS
	HTTP  int `json:"http"`
	HTTPS int `json:"https"`

	WebUpdate bool   `json:"web_update"` // the owner allows changing versions from the web page, which means NAS admins choose a program that runs as root
	Slot      string `json:"slot"`       // the running slot, empty = not installed with two slots
	Trying    bool   `json:"trying"`

	mu      sync.Mutex
	plugins fwSet
	smbVPN  bool
	lan6    []string
	peers   bool // the kernel can tell the IP of SMB clients
	hostVPN bool // the machine has its own Tailscale. Decided once at the start. If that changes TinyNAS restarts (hostCare)
}

var hosted *Host

// nasID is the user who owns the files in shares
var nasID = 1000

func webPort(p int, std int) string {
	if p == std {
		return ""
	}
	return ":" + strconv.Itoa(p)
}

func httpPort() int {
	if hosted != nil {
		return hosted.HTTP
	}
	return 80
}

func httpsPort() int {
	if hosted != nil {
		return hosted.HTTPS
	}
	return 443
}

// ---- the launcher, in the machine's namespaces ----

func hostPorts() (*Host, error) {
	h := &Host{HTTP: 80, HTTPS: 443, WebUpdate: true}
	b, err := os.ReadFile(hostConfig + "/host.json")
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err == nil {
		err = json.Unmarshal(b, h)
	}
	if err != nil || h.HTTP < 1 || h.HTTPS < 1 || h.HTTP > 65535 || h.HTTPS > 65535 || h.HTTP == h.HTTPS {
		return nil, fmt.Errorf("%s/host.json is not valid", hostConfig)
	}
	return h, nil
}

// hostCheck is for the installer: wait until the web page answers, then print the address
func hostCheck() {
	h, err := hostPorts()
	if err != nil {
		logf("%v", err)
		os.Exit(1)
	}
	hosted = h
	c := http.Client{Timeout: 5 * time.Second}
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/state", h.HTTP))
		if err != nil {
			continue
		}
		var s struct{ Fatal *string }
		err = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&s)
		r.Body.Close()
		if err != nil || s.Fatal == nil || *s.Fatal != "" {
			continue
		}
		for _, ip := range hostIPs() {
			fmt.Printf("http://%s%s/admin\n", ip, webPort(h.HTTP, 80))
		}
		return
	}
	os.Exit(1)
}

func hostMain() {
	fail := func(f string, a ...any) {
		logf(f, a...)
		os.Exit(1)
	}
	if os.Getuid() != 0 {
		fail("must run as root")
	}
	h, err := hostPorts()
	if err != nil {
		fail("%v", err)
	}
	u, err := user.Lookup(hostUser)
	if err != nil {
		fail("%v", err)
	}
	h.ID, _ = strconv.Atoi(u.Uid)
	if u.Uid != u.Gid || h.ID < 1 {
		fail("user %s must have the same uid and gid, and must not be root", hostUser)
	}
	for d, mode := range map[string]os.FileMode{hostConfig: 0700, hostPool: 0755, hostRun + "/root": 0700} {
		if err := os.MkdirAll(d, mode); err != nil {
			fail("%v", err)
		}
	}
	lock, err := os.OpenFile(hostRun+"/lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		fail("%v", err)
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		fail("already running")
	}
	hostClean()
	for _, m := range []string{"btrfs", "loop", "nf_tables", "tun", "ksmbd"} { // some are built into the kernel, so this is not a failure
		exec.Command("modprobe", "-q", m).Run()
	}

	app := appDir()
	if h.Slot, h.Trying = hostSlot(app); h.Slot != "" && !h.Trying {
		syncUnit(app)
	}
	b, _ := json.Marshal(h)
	r, w, err := os.Pipe()
	if err != nil {
		fail("%v", err)
	}
	cmd := exec.Command("/proc/self/exe")
	cmd.Args = []string{hostArg0}
	cmd.Env = []string{"PATH=/bin", hostEnv + "=" + string(b), "TINYNAS_APP=" + app}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{r}
	runtime.LockOSThread() // Pdeathsig follows the thread that started it, not the process
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL,
		Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWCGROUP}
	stop := make(chan os.Signal, 4)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	if err := cmd.Start(); err != nil {
		fail("%v", err)
	}
	r.Close()
	if err := delegate(cmd.Process.Pid); err != nil {
		logf("cgroup: %v (plugins and terminal will not start)", err)
	}
	w.Close()
	go func() {
		for range stop {
			cmd.Process.Signal(hostStop)
		}
	}()
	err = cmd.Wait()
	hostClean()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 {
		os.Exit(ee.ExitCode())
	} else if err != nil {
		fail("%v", err)
	}
}

func appDir() string {
	p, _ := os.Executable()
	return filepath.Dir(filepath.Dir(p)) // /opt/tinynas/app/bin/nasd
}

// delegate moves both of us into a subgroup. A group with processes directly in it can't give memory limits to its children
func delegate(child int) error {
	_, own, ok := strings.Cut(sysStr("/proc/self/cgroup"), "0::")
	own, _, _ = strings.Cut(own, "\n")
	if !ok || own == "/" {
		return errors.New("not started by systemd, or cgroup v2 is off")
	}
	dir := filepath.Join("/sys/fs/cgroup", own)
	if err := os.Mkdir(dir+"/main", 0755); err != nil && !os.IsExist(err) {
		return err
	}
	for _, pid := range []int{child, os.Getpid()} {
		if err := os.WriteFile(dir+"/main/cgroup.procs", []byte(strconv.Itoa(pid)), 0644); err != nil {
			return err
		}
	}
	return os.WriteFile(dir+"/cgroup.subtree_control", []byte("+memory +pids"), 0644)
}

// hostClean removes what an unclean stop left behind. It can always be called
func hostClean() {
	if os.Remove(hostConfig+"/"+smbMarker) == nil {
		os.WriteFile("/sys/class/ksmbd-control/kill_server", []byte("hard"), 0644)
	}
	for range 8 { // can be stacked if it died several times
		if !mounted(hostPool) || syscall.Unmount(hostPool, unix.MNT_DETACH) != nil {
			break
		}
	}
	removeHostFirewall()
}

// ---- the inner one ----

func readHost() *Host {
	h := &Host{}
	if err := json.Unmarshal([]byte(os.Getenv(hostEnv)), h); err != nil || h.ID < 1 {
		logf("start TinyNAS with systemctl start tinynas")
		os.Exit(1)
	}
	os.Unsetenv(hostEnv)
	io.Copy(io.Discard, os.NewFile(3, "ready")) // wait for the launcher to set up the cgroup
	h.peers = kernelTellsPeer(unameRelease())
	return h
}

// hostModule loads a module with the machine's modprobe. True if it is there or built into the kernel
func hostModule(name string) bool {
	for _, p := range []string{"/sbin/modprobe", "/usr/sbin/modprobe", "/usr/bin/modprobe"} {
		if _, err := os.Stat(hostRoot + p); err == nil {
			cmd := &exec.Cmd{Path: p, Args: []string{"modprobe", "-q", name}, Dir: "/", SysProcAttr: &syscall.SysProcAttr{Chroot: hostRoot}}
			return cmd.Run() == nil
		}
	}
	return false
}

func unameRelease() string { return sysStr("/proc/sys/kernel/osrelease") }

// kernelTellsPeer: since Linux 6.18 ksmbd no longer puts the client's IP in its access question
// (TinyNAS OS fixes this in build/patches/linux-ksmbd-peer-addr.patch, but other machines' kernels can't be fixed)
func kernelTellsPeer(release string) bool {
	var major, minor int
	fmt.Sscanf(release, "%d.%d", &major, &minor)
	return major < 6 || major == 6 && minor < 18
}

// enterHost arranges the folders as in TinyNAS OS, then drops the machine's folders from view
func enterHost(h *Host) error {
	app, root := os.Getenv("TINYNAS_APP"), hostRun+"/root"
	os.Unsetenv("TINYNAS_APP")
	// take the pool's mount point out before cutting the link: a pool mounted over it also appears on the machine
	pool, err := unix.OpenTree(unix.AT_FDCWD, hostPool, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return fmt.Errorf("open %s: %w", hostPool, err)
	}
	defer unix.Close(pool)
	const safe = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := errors.Join(unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""),
		unix.Mount("tinynas", root, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=755")); err != nil {
		return err
	}
	in := func(p string) string { return root + p }
	for d, mode := range map[string]os.FileMode{"/bin": 0755, "/boot": 0700, "/data": 0755, "/dev": 0755, "/etc/ssl/certs": 0755, "/etc/ksmbd": 0700,
		hostProc: 0700, "/proc": 0755, "/run": 0755, "/sys": 0755, "/tmp": 0755, "/var/lib/btrfs": 0700} {
		if err := os.MkdirAll(in(d), 0755); err != nil {
			return err
		}
		os.Chmod(in(d), mode)
	}
	ca, err := os.ReadFile(app + "/ca.crt")
	if err != nil {
		return err
	}
	files := map[string][]byte{"/etc/ssl/certs/ca-certificates.crt": ca,
		"/etc/passwd":  fmt.Appendf(nil, "nas:x:%d:%d::/:/bin/false\nroot:x:0:0::/:/bin/false\n", h.ID, h.ID),
		"/etc/profile": []byte("poweroff() { echo 'Shut this machine down from Linux, not from TinyNAS'; return 1; }\nhalt() { poweroff; }\n"),
		"/etc/group":   fmt.Appendf(nil, "root:x:0:\nnas:x:%d:\n", h.ID)}
	for p, b := range files {
		if err := os.WriteFile(in(p), b, 0644); err != nil {
			return err
		}
	}
	bind := func(src, dst string, flags uintptr) error {
		if err := unix.Mount(src, in(dst), "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dst, err)
		}
		return unix.Mount("", in(dst), "", unix.MS_REMOUNT|unix.MS_BIND|flags, "")
	}
	if err := errors.Join(
		bind(app+"/bin", "/bin", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV),
		bind(hostConfig, "/boot", safe),
		bind("/dev", "/dev", unix.MS_NOSUID|unix.MS_NOEXEC),
		bind("/proc", hostProc, safe),
		unix.Mount("devpts", in("/dev/pts"), "devpts", unix.MS_NOSUID|unix.MS_NOEXEC, "newinstance,mode=0600,ptmxmode=0600"),
		unix.Mount("proc", in("/proc"), "proc", safe, ""),
		unix.Mount("sysfs", in("/sys"), "sysfs", safe, ""),
		unix.Mount("tmpfs", in("/run"), "tmpfs", safe, "mode=755"),
		unix.Mount("tmpfs", in("/tmp"), "tmpfs", safe, "mode=700"),
		unix.MoveMount(pool, "", unix.AT_FDCWD, in("/data"), unix.MOVE_MOUNT_F_EMPTY_PATH),
	); err != nil {
		return err
	}
	if err := errors.Join(unix.Chdir(root), unix.PivotRoot(".", "."), unix.Unmount(".", unix.MNT_DETACH), unix.Chdir("/")); err != nil {
		return fmt.Errorf("root: %w", err)
	}
	setupCgroups()
	followDNS()
	return nil
}

// followDNS uses the machine's DNS, which can change at any time with the network. It writes over the same file, so running plugins see it too
func followDNS() {
	const own = "/etc/resolv.conf"
	root, err := unix.Open(hostRoot, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer unix.Close(root)
	fd, err := unix.Openat2(root, own, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_IN_ROOT})
	if err != nil {
		return // the file may be gone for a moment while the network changes, keep the old one
	}
	f := os.NewFile(uintptr(fd), own)
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if old, _ := os.ReadFile(own); err == nil && len(b) > 0 && !bytes.Equal(b, old) {
		os.WriteFile(own, b, 0644)
	}
}

// ---- the pool ----

// idSwap swaps two user numbers, all others stay the same
func idSwap(a, b int) (m []syscall.SysProcIDMap) {
	const last = 1<<32 - 2
	if a > b {
		a, b = b, a
	}
	add := func(from, to, n int) {
		if n > 0 {
			m = append(m, syscall.SysProcIDMap{ContainerID: from, HostID: to, Size: n})
		}
	}
	add(0, 0, a)
	add(a, b, 1)
	add(a+1, a+1, b-a-1)
	add(b, a, 1)
	add(b+1, b+1, last-b)
	return
}

// mountPool mounts the pool at /data, which also appears at /srv/tinynas. Files of user 1000 on disk are seen as owned by the user tinynas
func (h *Host) mountPool(dev string, flags uintptr, opts string) error {
	const stage = "/run/pool"
	os.Mkdir(stage, 0700)
	if err := syscall.Mount(dev, stage, "btrfs", flags, opts); err != nil {
		return err
	}
	defer syscall.Unmount(stage, 0)
	// read-only is set on the file system, not on the mount, because the machine's side of the mount can't be changed back from in here later
	if err := syscall.Mount("", stage, "", syscall.MS_REMOUNT|syscall.MS_BIND|flags&^syscall.MS_RDONLY, ""); err != nil {
		return err
	}
	tree, err := unix.OpenTree(unix.AT_FDCWD, stage, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return err
	}
	defer unix.Close(tree)
	if h.ID != 1000 {
		ids := idSwap(1000, h.ID)
		cmd := exec.Command("/bin/busybox", "cat")
		in, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER, UidMappings: ids, GidMappings: ids, GidMappingsEnableSetgroups: true}
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("user namespace: %w", err)
		}
		ns, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", cmd.Process.Pid))
		if err == nil {
			err = unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_IDMAP, Userns_fd: uint64(ns.Fd())})
			ns.Close()
		}
		in.Close()
		cmd.Wait()
		if err != nil {
			return fmt.Errorf("idmap: %w", err)
		}
	}
	if err := unix.MoveMount(tree, "", unix.AT_FDCWD, dataDir, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		return err
	}
	var in, out syscall.Stat_t
	if err := errors.Join(syscall.Stat(dataDir, &in), syscall.Stat(hostRoot+hostPool, &out)); err != nil || in.Dev != out.Dev {
		syscall.Unmount(dataDir, 0)
		return fmt.Errorf("The storage didn't appear at %s on the machine", hostPool) // otherwise SMB would write to the machine's disk instead
	}
	return nil
}

// ---- terminal ----

// confineShell lets the terminal see only the NAS and write only in shares: the NAS admin password must not become root of the whole machine
func confineShell() error {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}
	const dev = "/tmp/dev"
	if err := errors.Join(unix.Mount("tmpfs", "/tmp", "tmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, "mode=755,size=1m"), os.MkdirAll(dev+"/pts", 0755)); err != nil {
		return err
	}
	for _, d := range []string{"null", "zero", "random", "urandom", "tty"} {
		if err := errors.Join(os.WriteFile(dev+"/"+d, nil, 0666), unix.Mount("/dev/"+d, dev+"/"+d, "", unix.MS_BIND, "")); err != nil {
			return err
		}
	}
	ro := func(p string) error {
		if _, err := os.Stat(p); err != nil {
			return nil
		}
		return errors.Join(unix.Mount(p, p, "", unix.MS_BIND, ""),
			unix.Mount("", p, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""))
	}
	const safe = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	if err := errors.Join(
		unix.Mount("/dev/pts", dev+"/pts", "", unix.MS_MOVE, ""),
		unix.Mount(dev, "/dev", "", unix.MS_BIND|unix.MS_REC, ""),
		unix.Unmount("/tmp", unix.MNT_DETACH),
		unix.Mount("tmpfs", "/tmp", "tmpfs", safe, "mode=1777,size=64m"),
		unix.Mount("tmpfs", "/boot", "tmpfs", safe|unix.MS_RDONLY, "mode=755,size=4k"),
		unix.Unmount(hostProc, unix.MNT_DETACH),
		unix.Unmount("/sys/fs/cgroup", unix.MNT_DETACH),
		ro("/sys"), ro("/proc/sys"), ro("/proc/irq"), ro("/proc/bus"), ro("/proc/fs"), ro("/proc/scsi"), ro("/proc/acpi"),
		unix.Mount("/dev/null", "/proc/sysrq-trigger", "", unix.MS_BIND, ""),
		unix.Mount("/dev/null", "/proc/kcore", "", unix.MS_BIND, ""),
		// writes only in shares: nasd is root on the machine, and a planted link in a system folder would make it write the machine's files
		ro("/run"), ro(dataDir),
		unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, "")); err != nil {
		return err
	}
	if !mounted(dataDir) {
		return nil
	}
	dirs, err := os.ReadDir(dataDir)
	for _, d := range dirs {
		if p := dataDir + "/" + d.Name(); d.IsDir() && d.Name()[0] != '.' {
			err = errors.Join(err, unix.Mount(p, p, "", unix.MS_BIND, ""), unix.Mount("", p, "", unix.MS_REMOUNT|unix.MS_BIND|safe, ""))
		}
	}
	return err
}

// shellCaps are the rights needed to manage the NAS files. CAP_DAC_READ_SEARCH is not among them,
// because it can open any file on the machine's disk through open_by_handle_at
var shellCaps = []uintptr{unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_FOWNER, unix.CAP_FSETID, unix.CAP_KILL, unix.CAP_NET_RAW}

// ---- regular work ----

// hostCare: other programs on the machine can clear the firewall or take a port at any time
func (a *App) hostCare() {
	changed := 0
	for n := 1; ; n++ {
		time.Sleep(5 * time.Second)
		if a.closing.Load() {
			return
		}
		// someone installed or removed Tailscale on the machine: the firewall rules and the one in use must follow, or SSH over the machine's VPN would be blocked
		if changed++; hostHasTailscale() == hosted.hostVPN {
			changed = 0
		} else if changed == 2 {
			logf("Tailscale on this machine changed. Restarting TinyNAS")
			a.shutdown(syscall.LINUX_REBOOT_CMD_RESTART)
			return
		}
		followDNS()
		if err := hosted.keepFirewall(); err != nil {
			logf("firewall: %v", err)
		}
		if n%6 == 0 && a.smb.blockedBy() != "" && a.op.TryLock() {
			if err := a.smb.apply(a.config(), false); err != nil {
				logf("smb: %v", err)
			}
			a.op.Unlock()
		}
	}
}

// hostStatus is nil in TinyNAS OS. The page uses it to decide which parts to show
func (a *App) hostStatus(c Config) any {
	if hosted == nil {
		return nil
	}
	m := map[string]any{"name": hostname(), "dir": hostPool, "http": hosted.HTTP, "smb": a.smb.blockedBy(), "file": c.File, "places": []hostPlace{},
		"smbvpn": hosted.smbOverVPN(c) || len(c.Users) == 0}
	if _, _, up := a.pool.get(); !up || c.File != "" {
		m["places"] = hostPlaces()
	}
	return m
}

func hostname() string {
	n, _ := os.Hostname()
	n, _, _ = strings.Cut(strings.ToLower(n), ".")
	return n
}

// hostBlocked are commands that belong to the machine, not the NAS
func hostBlocked(path string) bool {
	return hosted != nil && (path == "/api/net" || !hostUpdatable() && (path == "/api/update" || path == "/api/update/switch"))
}
