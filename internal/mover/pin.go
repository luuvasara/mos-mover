package mover

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// The mover runs as root over folders that containers and users write to. A
// name that is followed again at each use can be turned elsewhere in between,
// by putting a link where a folder was. So every folder is opened once, below
// its disk and through no link at all, and what is in it is named through that
// open folder. A link among the parents is refused even when it stays inside
// the disk: a plan never goes through one, so it appeared since.
//
// os.Root is not used, because it follows links that stay inside it.

const (
	sysOpenat2        = 437 // the same number on amd64 and arm64
	oPath             = 0x200000
	resolveNoSymlinks = 0x04
	resolveBeneath    = 0x08
)

var errLink = errors.New("a folder on the way is a link, or leads off the disk, so nothing was done there; put the real folder back, then run again")

// pins holds the open folders of one batch. It is not shared between workers.
type pins struct {
	roots []string
	dirs  map[string]*os.File
	names map[string]string // descriptor to real path, for messages
}

func pinned(roots ...string) *pins {
	return &pins{roots: roots, dirs: map[string]*os.File{}, names: map[string]string{}}
}

// below adds roots, each once.
func (p *pins) below(roots ...string) {
	for _, r := range roots {
		if !slices.Contains(p.roots, r) {
			p.roots = append(p.roots, r)
		}
	}
}

func fdName(f *os.File) string { return "/proc/self/fd/" + strconv.Itoa(int(f.Fd())) }

// file remembers what an open file is, for messages, and returns a name for it
// that nothing can redirect.
func (p *pins) file(f *os.File, path string) string {
	p.names[fdName(f)] = path
	return fdName(f)
}

// name returns a name for path whose folders cannot be exchanged. The last part
// is not followed by the caller.
func (p *pins) name(path string) (string, error) {
	d, err := p.dir(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return fdName(d) + "/" + filepath.Base(path), nil
}

// dir opens a folder of one of the roots.
func (p *pins) dir(path string) (*os.File, error) {
	if f := p.dirs[path]; f != nil {
		return f, nil
	}
	root := ""
	for _, r := range p.roots {
		if len(r) > len(root) && strings.HasPrefix(path, r) && (len(path) == len(r) || path[len(r)] == '/') {
			root = r
		}
	}
	if root == "" || filepath.Clean(path) != path {
		return nil, fmt.Errorf("%s is not below a disk of a pool", path)
	}
	var f *os.File
	if path == root {
		var err error
		if f, err = os.OpenFile(root, os.O_RDONLY|syscall.O_DIRECTORY, 0); err != nil {
			return nil, err
		}
	} else {
		top, err := p.dir(root)
		if err != nil {
			return nil, err
		}
		if f, err = openBelow(top, path[len(root)+1:], path); err != nil {
			return nil, err
		}
	}
	p.dirs[path] = f
	p.names[fdName(f)] = path
	return f, nil
}

func openBelow(top *os.File, rel, path string) (*os.File, error) {
	name, err := syscall.BytePtrFromString(rel)
	if err != nil {
		return nil, err
	}
	how := struct{ flags, mode, resolve uint64 }{
		flags:   uint64(oPath | syscall.O_DIRECTORY | syscall.O_CLOEXEC),
		resolve: resolveNoSymlinks | resolveBeneath,
	}
	for try := 0; ; try++ {
		fd, _, e := syscall.Syscall6(sysOpenat2, top.Fd(), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&how)), unsafe.Sizeof(how), 0, 0)
		switch {
		case e == 0:
			return os.NewFile(fd, path), nil
		// EAGAIN: something was renamed while the kernel looked.
		case (e == syscall.EAGAIN || e == syscall.EINTR) && try < 100:
		case e == syscall.ELOOP || e == syscall.EXDEV:
			return nil, fmt.Errorf("%s: %w", path, errLink)
		default:
			return nil, &fs.PathError{Op: "open folder", Path: path, Err: e}
		}
	}
}

func (p *pins) close() {
	for _, f := range p.dirs {
		f.Close()
	}
}

var fdPath = regexp.MustCompile(`/proc/self/fd/[0-9]+`)

type told struct {
	msg string
	err error
}

func (t told) Error() string { return t.msg }
func (t told) Unwrap() error { return t.err }

// tell puts the real paths into an error about pinned names.
func (p *pins) tell(err error) error {
	if err == nil || !fdPath.MatchString(err.Error()) {
		return err
	}
	return told{fdPath.ReplaceAllStringFunc(err.Error(), func(s string) string {
		if real := p.names[s]; real != "" {
			return real
		}
		return s
	}), err}
}

// ours says whether what the mover finds in its own folder can be trusted: it
// acts as root on what is written there.
func ours(fi fs.FileInfo, path string) error {
	uid := fi.Sys().(*syscall.Stat_t).Uid
	if int(uid) == os.Geteuid() && fi.Mode().Perm()&0o022 == 0 {
		return nil
	}
	return fmt.Errorf("%s belongs to user %d with mode %04o, so it is not trusted: the mover takes only what belongs to user %d and nobody else can write to. If you did not make it, look at it, then move it away and run again. On a file system without owners (exFAT, NTFS) the mount options set both; mount it so that only root writes, ex. umask=022",
		path, uid, fi.Mode().Perm(), os.Geteuid())
}
