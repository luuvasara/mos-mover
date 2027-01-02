package mover

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// chunk is how much one kernel copy call may take. Between calls the mover
// looks for a stop request and for someone wanting the file.
const chunk = 8 << 20

const (
	seekData = 3
	seekHole = 4

	fadvSequential = 2
	fadvDontNeed   = 4
)

func fadvise(f *os.File, advice int) {
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, uintptr(advice), 0, 0)
}

// seek asks the file system where data and holes are. Tests make it answer
// wrongly.
var seek = (*os.File).Seek

// segments calls fn for every stretch of src that holds data; holes are
// skipped, so sparse files stay sparse.
func segments(src *os.File, size int64, fn func(off, n int64) error) error {
	for off := int64(0); off < size; {
		data, err := seek(src, off, seekData)
		if errors.Is(err, syscall.ENXIO) {
			return nil // only a hole is left
		} else if err != nil {
			data = off // no hole support: everything is data
		}
		end, err := seek(src, data, seekHole)
		if err != nil || end > size {
			end = size
		}
		if end <= data {
			return nil
		}
		if err := fn(data, end-data); err != nil {
			return err
		}
		off = end
	}
	return nil
}

// copyData fills dst with the content of src. The bytes stay in the kernel
// (sendfile); the two are on different file systems, so there is nothing to
// reflink. between is asked before every chunk.
func copyData(dst, src *os.File, size int64, between func() error) error {
	fadvise(src, fadvSequential)
	err := segments(src, size, func(off, n int64) error {
		// Reserving the space keeps a large file in one piece; not every
		// file system can.
		_ = syscall.Fallocate(int(dst.Fd()), 0, off, n)
		if _, err := dst.Seek(off, io.SeekStart); err != nil {
			return err
		}
		pos := off
		for pos < off+n {
			if err := between(); err != nil {
				return err
			}
			w, err := syscall.Sendfile(int(dst.Fd()), int(src.Fd()), &pos, int(min(chunk, off+n-pos)))
			if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
				continue
			}
			if err != nil {
				return &os.PathError{Op: "copy to", Path: dst.Name(), Err: err}
			}
			if w == 0 {
				return fmt.Errorf("%s: %w", src.Name(), errChanged)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return dst.Truncate(size)
}

// differs reads the source from its first byte to its last with plain reads and
// compares it with the copy. It does not ask where the holes are: a stretch the
// file system wrongly called a hole was not copied, and shows here. Real holes
// read as zeros on both sides. It returns the first position that differs, or
// -1. What was read of a large file is given up at once, as the zeros of holes
// would otherwise fill memory.
func differs(src, dst *os.File, size int64, between func() error) (int64, error) {
	fadvise(src, fadvSequential)
	fadvise(dst, fadvSequential)
	a, b := make([]byte, 1<<20), make([]byte, 1<<20)
	for off := int64(0); off < size; {
		if err := between(); err != nil {
			return 0, err
		}
		n := min(size-off, int64(len(a)))
		if r, err := src.ReadAt(a[:n], off); int64(r) < n {
			if errors.Is(err, io.EOF) {
				return 0, fmt.Errorf("%s: %w", src.Name(), errChanged)
			}
			return 0, err
		}
		if r, err := dst.ReadAt(b[:n], off); int64(r) < n && !errors.Is(err, io.EOF) {
			return 0, err
		} else if int64(r) < n || !bytes.Equal(a[:n], b[:n]) {
			i := int64(0)
			for i < int64(r) && a[i] == b[i] {
				i++
			}
			return off + i, nil
		}
		if size >= chunk {
			drop(src, off, n)
			drop(dst, off, n)
		}
		off += n
	}
	return -1, nil
}

// drop gives up the memory that holds a stretch of f.
func drop(f *os.File, off, n int64) {
	_, _, _ = syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), uintptr(off), uintptr(n), fadvDontNeed, 0, 0)
}

// sumAll hashes the whole content.
func sumAll(f *os.File) ([32]byte, error) {
	h := sha256.New()
	_, err := io.Copy(h, f)
	return [32]byte(h.Sum(nil)), err
}

// mustKeep says whether losing this attribute would lose something the user
// relies on. Others, like a file system's own settings, are copied if possible.
func mustKeep(name string) bool {
	return strings.HasPrefix(name, "user.") || strings.HasPrefix(name, "trusted.") ||
		strings.HasPrefix(name, "system.posix_acl_") || name == "security.capability"
}

// keptXattrs reads the attributes of an open file that a move must not lose.
func keptXattrs(path string) (map[string]string, error) {
	out := map[string]string{}
	names := make([]byte, 64<<10)
	n, err := syscall.Listxattr(path, names)
	if errors.Is(err, syscall.ENOTSUP) {
		return out, nil
	} else if err != nil {
		return nil, fmt.Errorf("%s: list attributes: %w", path, err)
	}
	value := make([]byte, 64<<10)
	for name := range strings.SplitSeq(string(names[:n]), "\x00") {
		if name == "" || !mustKeep(name) {
			continue
		}
		v, err := syscall.Getxattr(path, name, value)
		if err != nil {
			return nil, fmt.Errorf("%s: read %s: %w", path, name, err)
		}
		out[name] = string(value[:v])
	}
	return out, nil
}

// copyXattrs copies extended attributes, which include the ACLs.
func copyXattrs(dst, src string) error {
	// A new file takes on the folder's default ACL. Without this a file that
	// had no ACL would grant more after the move than before.
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		err := syscall.Removexattr(dst, name)
		if err != nil && !errors.Is(err, syscall.ENODATA) && !errors.Is(err, syscall.ENOTSUP) {
			return fmt.Errorf("%s: remove %s: %w", dst, name, err)
		}
	}
	n, err := syscall.Listxattr(src, nil)
	if errors.Is(err, syscall.ENOTSUP) || n == 0 && err == nil {
		return nil
	} else if err != nil {
		return &os.PathError{Op: "listxattr", Path: src, Err: err}
	}
	list := make([]byte, n)
	if n, err = syscall.Listxattr(src, list); err != nil {
		return &os.PathError{Op: "listxattr", Path: src, Err: err}
	}
	for _, name := range strings.Split(strings.TrimRight(string(list[:n]), "\x00"), "\x00") {
		val := make([]byte, 1<<16)
		v, err := syscall.Getxattr(src, name, val)
		if err == nil {
			err = syscall.Setxattr(dst, name, val[:v], 0)
		}
		if err != nil && mustKeep(name) {
			return fmt.Errorf("%s: attribute %s: %w", dst, name, err)
		}
	}
	return nil
}

// setTimes sets access and change time without following a symlink.
func setTimes(path string, atime, mtime syscall.Timespec) error {
	const noFollow = 0x100
	return utimes(path, atime, mtime, noFollow)
}

func utimes(path string, atime, mtime syscall.Timespec, flags uintptr) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	ts := [2]syscall.Timespec{atime, mtime}
	const atFDCWD = -100
	cwd := atFDCWD
	_, _, e := syscall.Syscall6(syscall.SYS_UTIMENSAT, uintptr(cwd), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&ts)), flags, 0, 0)
	if e != 0 {
		return &os.PathError{Op: "set time of", Path: path, Err: e}
	}
	return nil
}

// setMeta gives dst the owner, mode, attributes and times of src. Both are the
// names of open files (fdName), so no link can be put in their place; a link
// itself is given its owner and times by setLinkMeta.
func setMeta(dst, src string, fi fs.FileInfo) error {
	st := fi.Sys().(*syscall.Stat_t)
	// Owner first: changing it clears set-id bits and file capabilities.
	if err := os.Chown(dst, int(st.Uid), int(st.Gid)); err != nil {
		return err
	}
	if err := copyXattrs(dst, src); err != nil {
		return err
	}
	// The mode last: removing an ACL changes the group bits.
	if err := syscall.Chmod(dst, st.Mode&0o7777); err != nil {
		return &os.PathError{Op: "chmod", Path: dst, Err: err}
	}
	return utimes(dst, st.Atim, st.Mtim, 0)
}

func setLinkMeta(dst string, fi fs.FileInfo) error {
	st := fi.Sys().(*syscall.Stat_t)
	if err := os.Lchown(dst, int(st.Uid), int(st.Gid)); err != nil {
		return err
	}
	return setTimes(dst, st.Atim, st.Mtim)
}
