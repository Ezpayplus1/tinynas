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

// TinyNAS บน Linux ที่มีอยู่แล้ว
//
// systemd เปิด "nasd host" (ตัวเปิด) ซึ่งเปิดตัวเองซ้ำใน namespace ใหม่ จัดโฟลเดอร์ให้เหมือนใน TinyNAS OS
// แล้ว nasd ตัวในทำงานเป็น PID 1 ของกลุ่มตัวเอง โค้ดส่วนใหญ่จึงใช้ร่วมกับตัว OS ได้โดยไม่ต้องรู้ว่าอยู่ที่ไหน
//
// ของเครื่องที่แตะมีเท่านี้ ทุกอย่างหายไปเมื่อบริการหยุด ยกเว้นโฟลเดอร์ตั้งค่า
//   - พูลโผล่ที่ /srv/tinynas เพราะ ksmbd ในเคอร์เนลมองจากโฟลเดอร์ของเครื่อง ไม่ใช่ของเรา
//   - ตาราง nftables ชื่อ tinynas ที่คุมเฉพาะพอร์ตของ NAS
// ไม่ตั้ง IP ไม่ตั้งเวลา ไม่ปิดเครื่อง และไม่ฟอร์แมตดิสก์ที่เครื่องใช้อยู่

const (
	hostArg0   = "tinynas-host"
	hostEnv    = "TINYNAS_HOST"
	hostConfig = "/var/lib/tinynas" // ในเครื่อง ส่วนตัวในเห็นเป็น /boot
	hostPool   = "/srv/tinynas"
	hostRun    = "/run/tinynas"
	hostUser   = "tinynas"
	hostProc   = "/host/proc" // /proc ของเครื่อง มองจากตัวใน
	hostRoot   = hostProc + "/1/root"
	smbMarker  = "smb.running"  // มีไฟล์นี้ = เราเป็นคนเปิด ksmbd ในเคอร์เนล
	exitAgain  = 75             // บอก systemd ให้เปิดใหม่
	hostStop   = syscall.SIGHUP // ตัวเปิดสั่งตัวในให้หยุด
)

// Host มีค่าเมื่อรันอยู่บน Linux ที่มีอยู่แล้ว ใน TinyNAS OS เป็น nil
type Host struct {
	ID    int `json:"id"` // เจ้าของไฟล์เมื่อมองจากเครื่อง บนดิสก์เป็น 1000 เสมอ จึงย้ายดิสก์ไปมากับ TinyNAS OS ได้
	HTTP  int `json:"http"`
	HTTPS int `json:"https"`

	WebUpdate bool   `json:"web_update"` // เจ้าของเครื่องยอมให้เปลี่ยนรุ่นจากหน้าเว็บ ซึ่งเท่ากับให้ผู้ดูแล NAS เลือกโปรแกรมที่รันเป็น root ได้
	Slot      string `json:"slot"`       // ช่องที่รันอยู่ ว่าง = ไม่ได้ติดตั้งแบบสองช่อง
	Trying    bool   `json:"trying"`

	mu      sync.Mutex
	plugins fwSet
	smbVPN  bool
	lan6    []string
	peers   bool // เคอร์เนลบอก IP ของคนที่ต่อ SMB ได้
	hostVPN bool // เครื่องมี Tailscale ของตัวเอง ตัดสินครั้งเดียวตอนเริ่ม ถ้าเปลี่ยนจะเริ่ม TinyNAS ใหม่ (hostCare)
}

var hosted *Host

// nasID คือผู้ใช้ที่เป็นเจ้าของไฟล์ในแชร์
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

// ---- ตัวเปิด อยู่ใน namespace ของเครื่อง ----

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

// hostCheck ให้ตัวติดตั้งใช้: รอจนหน้าเว็บตอบ แล้วพิมพ์ที่อยู่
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
		fail("TinyNAS is already running")
	}
	hostClean()
	for _, m := range []string{"btrfs", "loop", "nf_tables", "tun", "ksmbd"} { // บางตัวอยู่ในเคอร์เนลเลย จึงไม่ถือว่าพลาด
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
	runtime.LockOSThread() // Pdeathsig นับจากเธรดที่เปิด ไม่ใช่จากโปรเซส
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

// delegate ย้ายเราทั้งคู่ลงกลุ่มย่อย กลุ่มที่มีโปรเซสอยู่ตรง ๆ แบ่งเพดานแรมให้กลุ่มลูกไม่ได้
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

// hostClean เก็บของที่ค้างจากการหยุดแบบไม่ปกติ เรียกได้เสมอ
func hostClean() {
	if os.Remove(hostConfig+"/"+smbMarker) == nil {
		os.WriteFile("/sys/class/ksmbd-control/kill_server", []byte("hard"), 0644)
	}
	for range 8 { // ซ้อนกันได้ถ้าเคยตายหลายครั้ง
		if !mounted(hostPool) || syscall.Unmount(hostPool, unix.MNT_DETACH) != nil {
			break
		}
	}
	removeHostFirewall()
}

// ---- ตัวใน ----

func readHost() *Host {
	h := &Host{}
	if err := json.Unmarshal([]byte(os.Getenv(hostEnv)), h); err != nil || h.ID < 1 {
		logf("start TinyNAS with systemctl start tinynas")
		os.Exit(1)
	}
	os.Unsetenv(hostEnv)
	io.Copy(io.Discard, os.NewFile(3, "ready")) // รอตัวเปิดจัด cgroup
	h.peers = kernelTellsPeer(unameRelease())
	return h
}

// hostModule โหลดโมดูลด้วย modprobe ของเครื่อง คืน true ถ้ามีหรืออยู่ในเคอร์เนลเลย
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

// kernelTellsPeer: ตั้งแต่ Linux 6.18 ksmbd ไม่ได้ใส่ IP ของผู้ต่อมาในคำถามเรื่องสิทธิ์
// (TinyNAS OS แก้ไว้ใน build/patches/linux-ksmbd-peer-addr.patch แต่เคอร์เนลของเครื่องอื่นแก้ไม่ได้)
func kernelTellsPeer(release string) bool {
	var major, minor int
	fmt.Sscanf(release, "%d.%d", &major, &minor)
	return major < 6 || major == 6 && minor < 18
}

// enterHost จัดโฟลเดอร์ให้เหมือนใน TinyNAS OS แล้วทิ้งโฟลเดอร์ของเครื่องออกจากมุมมอง
func enterHost(h *Host) error {
	app, root := os.Getenv("TINYNAS_APP"), hostRun+"/root"
	os.Unsetenv("TINYNAS_APP")
	// หยิบจุดเปิดพูลออกมาก่อนตัดความเชื่อมโยง: พูลที่เปิดทับจุดนี้จะโผล่ในเครื่องด้วย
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
		"/etc/profile": []byte("poweroff() { echo 'ปิดเครื่องนี้จาก Linux ไม่ใช่จาก TinyNAS'; return 1; }\nhalt() { poweroff; }\n"),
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

// followDNS ใช้ DNS ตามเครื่อง ซึ่งเปลี่ยนได้ตลอดเวลาตามเครือข่ายที่ต่ออยู่ เขียนทับไฟล์เดิม ปลั๊กอินที่เปิดอยู่จึงเห็นด้วย
func followDNS() {
	const own = "/etc/resolv.conf"
	root, err := unix.Open(hostRoot, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer unix.Close(root)
	fd, err := unix.Openat2(root, own, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_IN_ROOT})
	if err != nil {
		return // ระหว่างเปลี่ยนเครือข่ายไฟล์อาจหายชั่วครู่ ใช้ของเดิมไปก่อน
	}
	f := os.NewFile(uintptr(fd), own)
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if old, _ := os.ReadFile(own); err == nil && len(b) > 0 && !bytes.Equal(b, old) {
		os.WriteFile(own, b, 0644)
	}
}

// ---- พูล ----

// idSwap สลับเลขผู้ใช้สองตัว นอกนั้นตรงกัน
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

// mountPool เปิดพูลที่ /data ซึ่งโผล่ที่ /srv/tinynas ด้วย โดยไฟล์ของผู้ใช้ 1000 บนดิสก์เห็นเป็นของผู้ใช้ tinynas
func (h *Host) mountPool(dev string, flags uintptr, opts string) error {
	const stage = "/run/pool"
	os.Mkdir(stage, 0700)
	if err := syscall.Mount(dev, stage, "btrfs", flags, opts); err != nil {
		return err
	}
	defer syscall.Unmount(stage, 0)
	// อ่านอย่างเดียวให้เป็นที่ตัวระบบไฟล์ ไม่ใช่ที่จุดเปิด เพราะจุดเปิดฝั่งเครื่องแก้กลับทีหลังจากในนี้ไม่ได้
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
		return fmt.Errorf("พูลไม่โผล่ที่ %s ของเครื่อง", hostPool) // ถ้าปล่อยไป SMB จะเขียนลงดิสก์ของเครื่องแทน
	}
	return nil
}

// ---- terminal ----

// confineShell ให้ terminal เห็นแค่ NAS และเขียนได้เฉพาะในแชร์: รหัสผู้ดูแล NAS ต้องไม่กลายเป็น root ของทั้งเครื่อง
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
		// เขียนได้เฉพาะในแชร์: nasd เป็น root ของเครื่อง ลิงก์ที่วางดักในโฟลเดอร์ของระบบจะพามันไปเขียนไฟล์ของเครื่องแทน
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

// shellCaps คือสิทธิ์ที่พอสำหรับจัดการไฟล์ของ NAS ไม่มี CAP_DAC_READ_SEARCH
// เพราะใช้เปิดไฟล์ไหนก็ได้ในดิสก์ของเครื่องผ่าน open_by_handle_at
var shellCaps = []uintptr{unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_FOWNER, unix.CAP_FSETID, unix.CAP_KILL, unix.CAP_NET_RAW}

// ---- งานประจำ ----

// hostCare: โปรแกรมอื่นในเครื่องล้างไฟร์วอลล์หรือยึดพอร์ตได้ทุกเมื่อ
func (a *App) hostCare() {
	changed := 0
	for n := 1; ; n++ {
		time.Sleep(5 * time.Second)
		if a.closing.Load() {
			return
		}
		// คนเพิ่งลงหรือถอน Tailscale ในเครื่อง: กฎไฟร์วอลล์และตัวที่ใช้ต้องเปลี่ยนตาม ไม่อย่างนั้น SSH ผ่าน VPN ของเครื่องจะถูกกั้น
		if changed++; hostHasTailscale() == hosted.hostVPN {
			changed = 0
		} else if changed == 2 {
			logf("Tailscale ของเครื่องเปลี่ยนไป เริ่ม TinyNAS ใหม่")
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

// hostStatus เป็น nil ใน TinyNAS OS หน้าเว็บใช้แยกว่าจะแสดงส่วนไหน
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

// hostBlocked คือคำสั่งที่เป็นเรื่องของเครื่อง ไม่ใช่ของ NAS
func hostBlocked(path string) bool {
	return hosted != nil && (path == "/api/net" || !hostUpdatable() && (path == "/api/update" || path == "/api/update/switch"))
}
