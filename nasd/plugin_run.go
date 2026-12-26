package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// การแยกปลั๊กอินออกจากระบบ
//
// nasd เปิดตัวเองซ้ำใน namespace ใหม่ จัดโฟลเดอร์ให้เหลือเฉพาะที่อนุญาต ทิ้งสิทธิ์ root แล้วจึงกลายเป็นโปรแกรมของปลั๊กอิน
//   - เห็นไฟล์แค่ /app (แพ็กเกจ อ่านอย่างเดียว), /data (ของตัวเอง), /shares และ /share ที่ได้รับ
//   - เห็นโปรเซสแค่ของตัวเอง และไม่มีเครือข่ายเลยถ้าไม่ได้ขอ
//   - แรมและจำนวนโปรเซสมีเพดาน เกินแล้วตัวมันเองถูกฆ่า ไม่กระทบการเก็บไฟล์

const (
	sandboxArg0 = "tinynas-plugin"
	sandboxRoot = "/tmp" // ใน mount namespace ของปลั๊กอินเท่านั้น
	cgroupRoot  = "/sys/fs/cgroup"
)

type sandboxBind struct {
	Src, Dst string
	Write    bool
}

type sandboxSpec struct {
	ID       string
	Dir      string // ในพูล: pkg, data, tmp
	Exec     []string
	Network  bool
	UID      int
	Filter   bool // เคอร์เนลของคนอื่น: ปิด syscall ที่ TinyNAS OS ตัดออกจากเคอร์เนลไปแล้ว
	MemoryMB int
	Binds    []sandboxBind
	Config   json.RawMessage
	Docker   string // ว่าง, own หรือ host ดู docker.go
}

func (s sandboxSpec) cgroup() string { return cgroupRoot + "/plugin." + s.ID }
func (s sandboxSpec) runDir() string { return filepath.Join(pluginRunDir, s.ID, "run") }

// memory ไม่ให้ปลั๊กอินตัวเดียวกินเกินครึ่งเครื่อง แม้แพ็กเกจจะขอมากกว่านั้น
func (s sandboxSpec) memory() uint64 {
	want := uint64(s.MemoryMB) << 20
	if _, total := memory(); total > 0 {
		if s.Docker == dockerOwn {
			return dockerMemory(total)
		}
		want = min(want, total/2)
	}
	return want
}

func setupCgroups() {
	if err := syscall.Mount("cgroup2", cgroupRoot, "cgroup2", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
		logf("cgroup: %v", err)
		return
	}
	if err := os.WriteFile(cgroupRoot+"/cgroup.subtree_control", []byte("+memory +pids"), 0644); err != nil {
		logf("cgroup: %v", err)
	}
}

func cgroupOOM(dir string) bool {
	for _, l := range strings.Split(sysStr(dir, "memory.events"), "\n") {
		if n, ok := strings.CutPrefix(l, "oom_kill "); ok && n != "0" {
			return true
		}
	}
	return false
}

// command เตรียมทุกอย่างฝั่งระบบ ถ้าตั้งเพดานแรมไม่ได้จะไม่เปิดปลั๊กอิน
func (s sandboxSpec) command() (cmd *exec.Cmd, cleanup func(), err error) {
	cg := s.cgroup()
	removeCgroup(cg)
	limits := map[string]string{"memory.max": strconv.FormatUint(s.memory(), 10), "memory.oom.group": "1", "pids.max": "512"}
	if s.Docker == dockerOwn { // แรมเต็มแล้วฆ่าแค่คอนเทนเนอร์ที่กินมากที่สุด และให้ซีพียูกับการเก็บไฟล์ก่อน
		if err := os.WriteFile(cgroupRoot+"/cgroup.subtree_control", []byte("+cpu +cpuset +io"), 0644); err != nil {
			return nil, nil, err
		}
		limits["memory.oom.group"], limits["pids.max"], limits["cpu.weight"] = "0", "16384", "50"
	}
	if err := os.Mkdir(cg, 0755); err != nil {
		return nil, nil, err
	}
	for f, v := range limits {
		if err := os.WriteFile(filepath.Join(cg, f), []byte(v), 0644); err != nil {
			return nil, nil, err
		}
	}
	dir, err := os.Open(cg)
	if err != nil {
		return nil, nil, err
	}
	os.RemoveAll(s.Dir + "/tmp")
	os.RemoveAll(s.runDir())
	os.MkdirAll(filepath.Dir(s.runDir()), 0700)
	for _, d := range []string{s.Dir + "/tmp", s.runDir()} {
		err = errors.Join(err, os.Mkdir(d, 0700), os.Chown(d, nasID, nasID))
	}
	if f, e := os.OpenFile("/etc/resolv.conf", os.O_CREATE|os.O_RDONLY, 0644); e == nil {
		f.Chmod(0644)
		f.Close()
	}
	s.UID, s.Filter = nasID, hosted != nil
	b, e := json.Marshal(s)
	r, w, e2 := os.Pipe()
	if err = errors.Join(err, e, e2); err != nil {
		dir.Close()
		return nil, nil, err
	}
	go func() { w.Write(b); w.Close() }()
	cmd = exec.Command("/proc/self/exe")
	cmd.Args = []string{sandboxArg0}
	cmd.ExtraFiles = []*os.File{r}
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/app/bin", "HOME=/data", "TMPDIR=/tmp", "LANG=C.UTF-8", "TINYNAS_CONFIG=/etc/tinynas.json",
		"TINYNAS_SOCKET=/run/http.sock", "TINYNAS_STATUS=/run/status.json",
	}
	if s.Docker != dockerOwn {
		cmd.Env = append(cmd.Env, "GOGC=50", fmt.Sprintf("GOMEMLIMIT=%dMiB", s.memory()>>20*8/10))
	}
	flags := uintptr(syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC)
	if !s.Network {
		flags |= syscall.CLONE_NEWNET
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: flags, UseCgroupFD: true, CgroupFD: int(dir.Fd()), Setsid: true}
	return cmd, func() {
		r.Close()
		dir.Close()
		removeCgroup(cg)
	}, nil
}

// ---- ส่วนที่รันในโปรเซสลูก ----

func sandboxMain() {
	runtime.LockOSThread() // สิทธิ์เป็นของเธรด ต้องทิ้งและ exec จากเธรดเดียวกัน
	fmt.Fprintln(os.Stderr, "sandbox:", enterSandbox())
	os.Exit(70)
}

func bindInto(src, dst string, flags uintptr) error {
	fd, err := unix.Open(src, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		err = os.MkdirAll(dst, 0755)
	case unix.S_IFLNK:
		return fmt.Errorf("%s: เป็นลิงก์", src)
	default:
		err = os.WriteFile(dst, nil, 0644)
	}
	if err != nil {
		return err
	}
	if err := unix.Mount("/proc/self/fd/"+strconv.Itoa(fd), dst, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind %s: %w", dst, err)
	}
	if err := unix.Mount("", dst, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_NOSUID|flags, ""); err != nil {
		return fmt.Errorf("remount %s: %w", dst, err)
	}
	return nil
}

func mountPoints(info string) (out []string) {
	for _, l := range strings.Split(info, "\n") {
		if f := strings.Fields(l); len(f) > 4 {
			out = append(out, f[4])
		}
	}
	return
}

// layout สร้างโฟลเดอร์และไฟล์ที่กล่องทุกแบบมีเหมือนกัน
func (s sandboxSpec) layout(more ...string) error {
	for _, d := range append([]string{"/etc/ssl/certs", "/proc", "/shares", "/share"}, more...) {
		if err := os.MkdirAll(sandboxRoot+d, 0755); err != nil {
			return err
		}
	}
	for p, b := range map[string][]byte{"/etc/tinynas.json": s.Config, "/etc/hosts": []byte("127.0.0.1 localhost tinynas\n"),
		"/etc/passwd": fmt.Appendf(nil, "nas:x:%d:%d::/data:/bin/false\n", s.UID, s.UID), "/etc/group": fmt.Appendf(nil, "nas:x:%d:\n", s.UID)} {
		if err := os.WriteFile(sandboxRoot+p, b, 0644); err != nil {
			return err
		}
	}
	return nil
}

func (s sandboxSpec) common() (err error) {
	for _, f := range []string{"/etc/resolv.conf", "/etc/ssl/certs/ca-certificates.crt"} {
		err = errors.Join(err, bindInto(f, sandboxRoot+f, unix.MS_RDONLY|unix.MS_NODEV|unix.MS_NOEXEC))
	}
	return
}

// switchRoot ถอดทุกอย่างของระบบออกจากมุมมองนี้ แล้วสลับราก (pivot_root ใช้กับ initramfs ไม่ได้)
func switchRoot() error {
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	points := mountPoints(string(info))
	slices.Reverse(points)
	for _, p := range points {
		if p == "/" || p == sandboxRoot || strings.HasPrefix(p, sandboxRoot+"/") {
			continue
		}
		if err := unix.Unmount(p, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("unmount %s: %w", p, err)
		}
	}
	return errors.Join(unix.Chdir(sandboxRoot), unix.Mount(".", "/", "", unix.MS_MOVE, ""), unix.Chroot("."), unix.Chdir("/"))
}

func enterSandbox() error {
	var s sandboxSpec
	f := os.NewFile(3, "spec")
	if err := json.NewDecoder(f).Decode(&s); err != nil {
		return err
	}
	f.Close()
	syscall.Umask(0022)
	if s.Docker == dockerOwn {
		return enterDocker(s)
	}
	const ro, noexec, nodev = unix.MS_RDONLY, unix.MS_NOEXEC, unix.MS_NODEV
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return err
	}
	if err := unix.Mount("plugin", sandboxRoot, "tmpfs", unix.MS_NOSUID|nodev|noexec, "size=1m,mode=755"); err != nil {
		return err
	}
	in := func(p string) string { return sandboxRoot + p }
	if err := s.layout("/dev"); err != nil {
		return err
	}
	err := errors.Join(
		bindInto(s.Dir+"/pkg", in("/app"), ro|nodev),
		bindInto(s.Dir+"/data", in("/data"), nodev|noexec),
		bindInto(s.Dir+"/tmp", in("/tmp"), nodev|noexec),
		bindInto(s.runDir(), in("/run"), nodev|noexec),
		s.common(),
		unix.Mount("proc", in("/proc"), "proc", unix.MS_NOSUID|nodev|noexec, ""))
	for _, d := range []string{"null", "zero", "random", "urandom"} {
		err = errors.Join(err, bindInto("/dev/"+d, in("/dev/"+d), noexec))
	}
	for _, b := range s.Binds {
		flags := uintptr(nodev | noexec)
		if !b.Write {
			flags |= ro
		}
		err = errors.Join(err, bindInto(b.Src, in(b.Dst), flags))
	}
	if err != nil {
		return err
	}
	if err := errors.Join(switchRoot(), unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_NOSUID|ro|nodev|noexec, "")); err != nil {
		return fmt.Errorf("root: %w", err)
	}

	os.WriteFile("/proc/self/oom_score_adj", []byte("500"), 0644) // แรมไม่พอเมื่อไร ปลั๊กอินไปก่อน
	unix.Setpriority(unix.PRIO_PROCESS, 0, 5)
	unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{})
	for c := uintptr(0); c < 64; c++ {
		unix.Prctl(unix.PR_CAPBSET_DROP, c, 0, 0, 0)
	}
	if err := errors.Join(unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0), syscall.Setgroups([]int{}), syscall.Setgid(s.UID), syscall.Setuid(s.UID)); err != nil {
		return err
	}
	syscall.Umask(0007) // ไฟล์ในแชร์ต้องมีสิทธิ์แบบเดียวกับที่ SMB สร้าง
	if s.Filter {
		if err := filterSyscalls(); err != nil {
			return fmt.Errorf("seccomp: %w", err)
		}
	}
	p := "/app/" + s.Exec[0]
	return fmt.Errorf("%s: %w", p, syscall.Exec(p, append([]string{p}, s.Exec[1:]...), os.Environ()))
}

// denied คือ syscall ที่ปลั๊กอินและ terminal ไม่มีเหตุให้ใช้ และเป็นทางเข้าช่องโหว่ของเคอร์เนลบ่อยที่สุด
var denied = []uint32{
	unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER, unix.SYS_BPF, unix.SYS_USERFAULTFD, unix.SYS_PERF_EVENT_OPEN,
	unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV,
	unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_OPEN_TREE, unix.SYS_MOVE_MOUNT,
	unix.SYS_FSOPEN, unix.SYS_FSCONFIG, unix.SYS_FSMOUNT, unix.SYS_FSPICK, unix.SYS_MOUNT_SETATTR, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_MODIFY_LDT,
	unix.SYS_INIT_MODULE, unix.SYS_FINIT_MODULE, unix.SYS_DELETE_MODULE, unix.SYS_KEXEC_LOAD, unix.SYS_KEXEC_FILE_LOAD, unix.SYS_REBOOT,
	unix.SYS_SWAPON, unix.SYS_SWAPOFF, unix.SYS_ACCT, unix.SYS_QUOTACTL,
}

// seccompFilter สร้างโปรแกรม BPF: ข้อห้ามข้างบน, ABI อื่น (32 บิต และ x32) และ socket นอกจาก unix, IP และ netlink
func seccompFilter() []unix.SockFilter {
	const (
		load, jeq, jge, ret = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, unix.BPF_RET | unix.BPF_K
		no                  = unix.SECCOMP_RET_ERRNO
	)
	// เลขที่อยู่ใน struct seccomp_data: nr = 0, arch = 4, args[0] = 16
	f := []unix.SockFilter{
		{Code: load, K: 4}, {Code: jeq, K: unix.AUDIT_ARCH_X86_64, Jt: 1}, {Code: ret, K: no | uint32(unix.EPERM)},
		{Code: load, K: 0}, {Code: jge, K: 0x40000000, Jf: 1}, {Code: ret, K: no | uint32(unix.EPERM)},
	}
	for _, n := range denied {
		f = append(f, unix.SockFilter{Code: jeq, K: n, Jf: 1}, unix.SockFilter{Code: ret, K: no | uint32(unix.EPERM)})
	}
	f = append(f, unix.SockFilter{Code: jeq, K: unix.SYS_SOCKET, Jt: 1}, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW}, unix.SockFilter{Code: load, K: 16})
	for _, d := range []uint32{unix.AF_UNIX, unix.AF_INET, unix.AF_INET6, unix.AF_NETLINK} {
		f = append(f, unix.SockFilter{Code: jeq, K: d, Jf: 1}, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	}
	return append(f, unix.SockFilter{Code: ret, K: no | uint32(unix.EAFNOSUPPORT)})
}

// filterSyscalls มีผลกับเธรดนี้และโปรแกรมที่ exec ต่อจากเธรดนี้ ถอดออกไม่ได้
func filterSyscalls() error {
	f := seccompFilter()
	prog := unix.SockFprog{Len: uint16(len(f)), Filter: &f[0]}
	return unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0)
}
