package mover

import (
	"bufio"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Host answers what the mover cannot find out in a test.
type Host interface {
	// Mounted says whether path is the root of a mounted file system.
	Mounted(path string) (bool, error)
	// Mounts gives the file system type of every mount point.
	Mounts() (map[string]string, error)
	// Usage gives size and free bytes of the file system holding path.
	Usage(path string) (size, free uint64, readOnly bool, err error)
}

// Linux is the real host.
type Linux struct{}

// Mounted looks path up in the mount table. An unmounted disk leaves an empty
// folder in RAM behind; files moved there would be gone at the next boot.
func (l Linux) Mounted(path string) (bool, error) {
	mounts, err := l.Mounts()
	_, ok := mounts[path]
	return ok, err
}

// Mounts implements Host.
func (Linux) Mounts() (map[string]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return mountTable(f)
}

func mountTable(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		sep := slices.Index(f, "-")
		if sep > 4 && sep+1 < len(f) {
			out[unescape(f[4])] = f[sep+1] // a later mount hides an earlier one
		}
	}
	return out, sc.Err()
}

// unescape undoes the octal escapes of the mount table.
func unescape(s string) string {
	for i := 0; i+3 < len(s); i++ {
		if s[i] == '\\' {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				s = s[:i] + string([]byte{byte(n)}) + s[i+4:]
			}
		}
	}
	return s
}

// Usage implements Host.
func (Linux) Usage(path string) (uint64, uint64, bool, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, false, err
	}
	bs := uint64(st.Frsize)
	const stReadOnly = 1
	return st.Blocks * bs, st.Bavail * bs, st.Flags&stReadOnly != 0, nil
}

type fileID struct{ dev, ino uint64 }

func idOf(fi os.FileInfo) fileID {
	st := fi.Sys().(*syscall.Stat_t)
	return fileID{uint64(st.Dev), st.Ino}
}

// openFiles collects every file some process has open or mapped, and the
// backing files of loop devices, in one pass. Files are compared by device and
// inode, so bind mounts and other paths to the same file count.
func openFiles(proc, sys string) map[fileID]bool {
	open := map[fileID]bool{}
	add := func(path string) {
		var st syscall.Stat_t
		if syscall.Stat(path, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFREG {
			open[fileID{uint64(st.Dev), st.Ino}] = true
		}
	}
	self := strconv.Itoa(os.Getpid())
	pids, _ := os.ReadDir(proc)
	for _, p := range pids {
		if _, err := strconv.Atoi(p.Name()); err != nil || p.Name() == self {
			continue
		}
		dir := filepath.Join(proc, p.Name())
		fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
		for _, fd := range fds {
			add(filepath.Join(dir, "fd", fd.Name()))
		}
		maps, _ := os.ReadDir(filepath.Join(dir, "map_files"))
		for _, m := range maps {
			add(filepath.Join(dir, "map_files", m.Name()))
		}
	}
	loops, _ := filepath.Glob(filepath.Join(sys, "block/loop*/loop/backing_file"))
	for _, l := range loops {
		if b, err := os.ReadFile(l); err == nil {
			add(strings.TrimSuffix(string(b), "\n"))
		}
	}
	return open
}

const (
	fSetLease = 1024
	fGetLease = 1025
)

// lease takes a write lease. The kernel grants it only when nobody else has
// the file open, and while it is held anyone who opens the file waits, so no
// write can slip in between the last comparison and the removal.
// supported is false where the file system or our rights do not allow leases.
func lease(f *os.File) (held, supported bool) {
	// The kernel sends SIGIO when somebody wants the file; we ask instead.
	signal.Ignore(syscall.SIGIO)
	_, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), fSetLease, syscall.F_WRLCK)
	switch e {
	case 0:
		return true, true
	case syscall.EAGAIN:
		return false, true
	}
	return false, false
}

// leaseIntact says that nobody has tried to open the file since lease.
func leaseIntact(f *os.File) bool {
	r, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), fGetLease, 0)
	return e == 0 && r == syscall.F_WRLCK
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
