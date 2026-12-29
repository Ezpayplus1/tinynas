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

// Keeping plugins apart from the system.
//
// nasd starts itself again in new namespaces, leaves only the allowed folders, drops root rights, then becomes the plugin's program
//   - sees only /app (the package, read-only), /data (its own), and the /shares and /share it was given
//   - sees only its own processes, and has no network at all unless it asked
//   - memory and process count are limited. Going over kills only the plugin, never file storage

const (
	sandboxArg0 = "tinynas-plugin"
	sandboxRoot = "/tmp" // only in the plugin's mount namespace
	cgroupRoot  = "/sys/fs/cgroup"
)

type sandboxBind struct {
	Src, Dst string
	Write    bool
}

type sandboxSpec struct {
	ID       string
	Dir      string // in the pool: pkg, data, tmp
	Exec     []string
	Network  bool
	UID      int
	Filter   bool // someone else's kernel: block the syscalls that TinyNAS OS leaves out of its kernel
	MemoryMB int
	Binds    []sandboxBind
	Config   json.RawMessage
	Docker   string // empty, own or host, see docker.go
}

func (s sandboxSpec) cgroup() string { return cgroupRoot + "/plugin." + s.ID }
func (s sandboxSpec) runDir() string { return filepath.Join(pluginRunDir, s.ID, "run") }

// memory never lets one plugin use more than half the machine, even if the package asks for more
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

// command prepares everything on the system's side. If the memory limit can't be set, the plugin isn't started
func (s sandboxSpec) command() (cmd *exec.Cmd, cleanup func(), err error) {
	cg := s.cgroup()
	removeCgroup(cg)
	limits := map[string]string{"memory.max": strconv.FormatUint(s.memory(), 10), "memory.oom.group": "1", "pids.max": "512"}
	if s.Docker == dockerOwn { // when memory is full only kill the container that uses most, and give file storage the CPU first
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

// ---- this part runs in the child process ----

func sandboxMain() {
	runtime.LockOSThread() // rights belong to a thread, so drop them and exec from the same one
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
		return fmt.Errorf("%s: is a link", src)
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

// layout makes the folders and files every kind of box has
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

// switchRoot takes everything of the system out of this view, then swaps the root (pivot_root doesn't work with an initramfs)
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

	os.WriteFile("/proc/self/oom_score_adj", []byte("500"), 0644) // when memory runs out, plugins go first
	unix.Setpriority(unix.PRIO_PROCESS, 0, 5)
	unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{})
	for c := uintptr(0); c < 64; c++ {
		unix.Prctl(unix.PR_CAPBSET_DROP, c, 0, 0, 0)
	}
	if err := errors.Join(unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0), syscall.Setgroups([]int{}), syscall.Setgid(s.UID), syscall.Setuid(s.UID)); err != nil {
		return err
	}
	syscall.Umask(0007) // files in shares must have the same mode as those made by SMB
	if s.Filter {
		if err := filterSyscalls(); err != nil {
			return fmt.Errorf("seccomp: %w", err)
		}
	}
	p := "/app/" + s.Exec[0]
	return fmt.Errorf("%s: %w", p, syscall.Exec(p, append([]string{p}, s.Exec[1:]...), os.Environ()))
}

// denied are syscalls plugins and the terminal have no reason to use, and the most common way into kernel holes
var denied = []uint32{
	unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER, unix.SYS_BPF, unix.SYS_USERFAULTFD, unix.SYS_PERF_EVENT_OPEN,
	unix.SYS_KEYCTL, unix.SYS_ADD_KEY, unix.SYS_REQUEST_KEY, unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV,
	unix.SYS_UNSHARE, unix.SYS_SETNS, unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_OPEN_TREE, unix.SYS_MOVE_MOUNT,
	unix.SYS_FSOPEN, unix.SYS_FSCONFIG, unix.SYS_FSMOUNT, unix.SYS_FSPICK, unix.SYS_MOUNT_SETATTR, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_MODIFY_LDT,
	unix.SYS_INIT_MODULE, unix.SYS_FINIT_MODULE, unix.SYS_DELETE_MODULE, unix.SYS_KEXEC_LOAD, unix.SYS_KEXEC_FILE_LOAD, unix.SYS_REBOOT,
	unix.SYS_SWAPON, unix.SYS_SWAPOFF, unix.SYS_ACCT, unix.SYS_QUOTACTL,
}

const newNamespaces = unix.CLONE_NEWNS | unix.CLONE_NEWCGROUP | unix.CLONE_NEWUTS | unix.CLONE_NEWIPC | unix.CLONE_NEWUSER | unix.CLONE_NEWPID | unix.CLONE_NEWNET

// seccompFilter builds the BPF program: the list above, clone with new namespaces, other ABIs (32-bit and x32), and sockets other than unix, IP and netlink
func seccompFilter() []unix.SockFilter {
	const (
		load, jeq, jge, ret = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, unix.BPF_RET | unix.BPF_K
		no                  = unix.SECCOMP_RET_ERRNO
	)
	// offsets in struct seccomp_data: nr = 0, arch = 4, args[0] = 16
	f := []unix.SockFilter{
		{Code: load, K: 4}, {Code: jeq, K: unix.AUDIT_ARCH_X86_64, Jt: 1}, {Code: ret, K: no | uint32(unix.EPERM)},
		{Code: load, K: 0}, {Code: jge, K: 0x40000000, Jf: 1}, {Code: ret, K: no | uint32(unix.EPERM)},
	}
	for _, n := range denied {
		f = append(f, unix.SockFilter{Code: jeq, K: n, Jf: 1}, unix.SockFilter{Code: ret, K: no | uint32(unix.EPERM)})
	}
	// clone can make namespaces like unshare. clone3 has its flags in memory, where a filter can't look. After ENOSYS programs use clone
	f = append(f, unix.SockFilter{Code: jeq, K: unix.SYS_CLONE3, Jf: 1}, unix.SockFilter{Code: ret, K: no | uint32(unix.ENOSYS)},
		unix.SockFilter{Code: jeq, K: unix.SYS_CLONE, Jf: 4}, unix.SockFilter{Code: load, K: 16}, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, K: newNamespaces, Jf: 1},
		unix.SockFilter{Code: ret, K: no | uint32(unix.EPERM)}, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	f = append(f, unix.SockFilter{Code: jeq, K: unix.SYS_SOCKET, Jt: 1}, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW}, unix.SockFilter{Code: load, K: 16})
	for _, d := range []uint32{unix.AF_UNIX, unix.AF_INET, unix.AF_INET6, unix.AF_NETLINK} {
		f = append(f, unix.SockFilter{Code: jeq, K: d, Jf: 1}, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	}
	return append(f, unix.SockFilter{Code: ret, K: no | uint32(unix.EAFNOSUPPORT)})
}

// filterSyscalls works on this thread and on programs it runs. It can't be taken off
func filterSyscalls() error {
	f := seccompFilter()
	prog := unix.SockFprog{Len: uint16(len(f)), Filter: &f[0]}
	return unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&prog)), 0, 0)
}
