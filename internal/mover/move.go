package mover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
)

var (
	errOpen     = errors.New("in use")
	errChanged  = errors.New("changed while being moved")
	errConflict = errors.New("already exists on the other side; nothing is overwritten")
	errNoSpace  = errors.New("not enough free space")
)

// tmpPrefix marks the files of an unfinished move.
const tmpPrefix = ".mos-mv~"

// journal is written before a move and tells the next run how far a move got.
// It is enough, because the temporary name stays until the source is gone: a
// final name that is the same file as the temporary one is ours.
type journal struct {
	Tmp  string
	Src  []string // all names of one file
	Dst  []string
	Dirs []string // temporary folders that may be left over
	// lossy: a record of an earlier version that may have lost bytes of a name.
	lossy bool
}

// record is a journal as it lies on disk. A file name is any string of bytes,
// and a JSON string cannot hold all of them, so the names are stored as bytes.
// Earlier versions stored strings under the old keys; those are still read.
type record struct {
	Tmp     []byte   `json:"tmp64,omitempty"`
	Src     [][]byte `json:"src64,omitempty"`
	Dst     [][]byte `json:"dst64,omitempty"`
	Dirs    [][]byte `json:"dirs64,omitempty"`
	OldTmp  string   `json:"tmp,omitempty"`
	OldSrc  []string `json:"src,omitempty"`
	OldDst  []string `json:"dst,omitempty"`
	OldDirs []string `json:"dirs,omitempty"`
}

func (j journal) MarshalJSON() ([]byte, error) {
	raw := func(names []string) (b [][]byte) {
		for _, n := range names {
			b = append(b, []byte(n))
		}
		return b
	}
	return json.Marshal(record{Tmp: []byte(j.Tmp), Src: raw(j.Src), Dst: raw(j.Dst), Dirs: raw(j.Dirs)})
}

func (j *journal) UnmarshalJSON(b []byte) error {
	var r record
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if r.OldTmp != "" {
		*j = journal{Tmp: r.OldTmp, Src: r.OldSrc, Dst: r.OldDst, Dirs: r.OldDirs}
		// Every byte that was not UTF-8 became this character.
		j.lossy = strings.ContainsRune(strings.Join(append([]string{j.Tmp}, j.Src...), ""), utf8.RuneError)
		return nil
	}
	names := func(raw [][]byte) (n []string) {
		for _, b := range raw {
			n = append(n, string(b))
		}
		return n
	}
	*j = journal{Tmp: string(r.Tmp), Src: names(r.Src), Dst: names(r.Dst), Dirs: names(r.Dirs)}
	return nil
}

// journalFile is one worker's journal. It stays open for the run, so that a
// record costs one write and one sync.
type journalFile struct {
	f    *os.File
	path string
}

func openJournal(root string, slot int) (jf *journalFile, err error) {
	at := pinned(root)
	defer at.close()
	defer func() { err = at.tell(err) }()
	dir := filepath.Join(root, StateDir)
	name, err := at.name(dir)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	// The folder may have been there before us, made by anybody.
	d, err := at.dir(dir)
	if err != nil {
		return nil, err
	}
	if fi, err := d.Stat(); err != nil {
		return nil, err
	} else if err := ours(fi, dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("journal%d.json", slot))
	if name, err = at.name(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a file", path)
	}
	if err == nil {
		err = ours(fi, path)
	}
	if err == nil {
		// The names must survive a power cut, not only the content.
		err = errors.Join(f.Truncate(0), syncDir(fdName(d)), syncDir(root))
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &journalFile{f, path}, nil
}

func (jf *journalFile) write(j []journal) error {
	var b []byte
	if j != nil {
		var err error
		if b, err = json.Marshal(j); err != nil {
			return err
		}
	}
	if err := jf.f.Truncate(0); err != nil {
		return err
	}
	if _, err := jf.f.WriteAt(b, 0); err != nil {
		return err
	}
	if j == nil {
		return nil // a stale record is harmless: its temporary file is gone
	}
	return jf.f.Sync()
}

// syncer brings whole file systems to disk. One call covers all files of a
// batch, which is far cheaper than a sync for each. The folder is opened before
// anything is written, so that a failed write is reported to us.
type syncer map[uint64]*os.File

func (s syncer) add(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	dev := uint64(fi.Sys().(*syscall.Stat_t).Dev)
	if s[dev] == nil {
		f, err := os.Open(dir)
		if err != nil {
			return err
		}
		s[dev] = f
	}
	return nil
}

func syncfs(f *os.File) error {
	if _, _, e := syscall.Syscall(sysSyncfs, f.Fd(), 0, 0); e != 0 {
		return &os.PathError{Op: "syncfs", Path: f.Name(), Err: e}
	}
	return nil
}

func (s syncer) sync() error {
	var errs []error
	for _, f := range s {
		errs = append(errs, syncfs(f))
	}
	return errors.Join(errs...)
}

func (s syncer) close() {
	for _, f := range s {
		f.Close()
	}
}

// job is one file, with all its hard-linked names.
type job struct {
	from, to string // roots of the two disks
	rels     []string
	size     int64 // bytes the file takes on disk
	floor    uint64
	minFree  uint64 // the target pool's minimum free space
}

// mover carries what all moves of a run share.
type mover struct {
	host Host
	open map[fileID]bool
	dirs dirMaker
	// step is called before each step that matters after a power cut. Tests
	// use it to stop dead; a real run has none.
	step func(string) error
}

var errKilled = errors.New("killed")

// errStuck: the record of a batch must stay for the next run to finish.
var errStuck = errors.New("could not be finished; the next run finishes it")

func (m *mover) at(name string) error {
	if m.step != nil {
		return m.step(name)
	}
	return nil
}

// pending is one job of a batch.
type pending struct {
	job
	rec     journal
	fi      fs.FileInfo
	in      *os.File // nil for a symlink
	leased  bool
	started bool  // there is something on the target to undo
	at      *pins // the folders the batch works in
	err     error
	made    fileID            // the copy that was verified
	ctime   *syscall.Timespec // of the copy, as last published
}

// there checks that the pools of a move are still mounted. One unmounted since
// the plan leaves a folder in RAM behind.
func (m *mover) there(roots ...string) error {
	for _, root := range roots {
		if ok, err := m.host.Mounted(root); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%s is no longer mounted; mount its pool, then run again", root)
		}
	}
	return nil
}

// prepare checks a job and takes the source. Nothing is written.
// asPlanned refuses a file that gained a name or grew since the plan. Moving it
// would part it from the other name, or fill the target past what is kept free.
func (j job) asPlanned(fi fs.FileInfo) error {
	st := fi.Sys().(*syscall.Stat_t)
	if int(st.Nlink) != len(j.rels) || fi.Mode().IsRegular() && st.Blocks*512 > j.size {
		return errChanged
	}
	return nil
}

func (m *mover) prepare(j job, slot, n int, at *pins) (p *pending) {
	p = &pending{job: j, at: at}
	src := make([]string, len(j.rels))
	dst := make([]string, len(j.rels))
	for i, r := range j.rels {
		src[i], dst[i] = filepath.Join(j.from, r), filepath.Join(j.to, r)
	}
	tmp := filepath.Join(filepath.Dir(dst[0]), fmt.Sprintf("%s%d-%d-%d", tmpPrefix, os.Getpid(), slot, n))
	p.rec = journal{Tmp: tmp, Src: src, Dst: dst}
	p.err = func() (err error) {
		first, err := at.name(src[0])
		if err != nil {
			return err
		}
		if p.fi, err = os.Lstat(first); err != nil {
			return err
		}
		for _, d := range dst {
			if _, err := at.lstat(d); err == nil {
				return errConflict
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		// A file that is there already is not ours: a record that named it
		// would have it removed with the rest of an unfinished move.
		if _, err := at.lstat(tmp); err == nil {
			return fmt.Errorf("%s is there already, under the name this run gives the copy, probably left by an interrupted run. Nothing was deleted and the file stays where it is. Look at that file, move it away or remove it, then run again", tmp)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, r := range j.rels {
			p.rec.Dirs = append(p.rec.Dirs, m.dirs.temporary(j.from, j.to, filepath.Dir(r), slot)...)
		}
		if p.fi.Mode()&fs.ModeSymlink != 0 {
			return j.asPlanned(p.fi)
		}
		if !p.fi.Mode().IsRegular() {
			return errors.New("not a file, folder or link")
		}
		if m.open[idOf(p.fi)] {
			return errOpen
		}
		// Non-blocking: someone else's lease must not stall the run.
		p.in, err = os.OpenFile(first, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errOpen
		} else if err != nil {
			return err
		}
		held, supported := lease(p.in)
		if supported && !held {
			return errOpen
		}
		p.leased = held
		if p.fi, err = p.in.Stat(); err != nil {
			return err
		}
		return j.asPlanned(p.fi)
	}()
	return p
}

// wanted is asked between chunks: stop on request, and give way at once when
// somebody opens the file, because they wait for us.
func (p *pending) wanted(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.leased && !leaseIntact(p.in) {
		return errOpen
	}
	return nil
}

// unchanged checks that the source is still what was copied.
func (p *pending) unchanged(ctx context.Context) error {
	for _, s := range p.rec.Src {
		now, err := p.at.lstat(s)
		if err != nil || idOf(now) != idOf(p.fi) {
			return errChanged
		}
		// The change time also tells of a new owner, mode or attribute, which
		// the copy does not have.
		if now.Size() != p.fi.Size() || !now.ModTime().Equal(p.fi.ModTime()) || now.Sys().(*syscall.Stat_t).Ctim != p.fi.Sys().(*syscall.Stat_t).Ctim {
			return errChanged
		}
	}
	return p.wanted(ctx)
}

// copy puts the file under its temporary name on the target.
func (m *mover) copy(ctx context.Context, p *pending, slot int, targets syncer) error {
	if err := m.there(p.from, p.to); err != nil {
		return err
	}
	if _, free, _, err := m.host.Usage(p.to); err != nil {
		return err
	} else if free < uint64(p.size)+p.floor || free < p.minFree {
		return errNoSpace
	}
	p.started = true
	for _, r := range p.rels {
		if err := m.dirs.make(p.at, p.from, p.to, filepath.Dir(r), slot); err != nil {
			return err
		}
		d, err := p.at.dir(filepath.Join(p.to, filepath.Dir(r)))
		if err != nil {
			return err
		}
		if err := targets.add(fdName(d)); err != nil {
			return err
		}
	}
	src, err := p.at.name(p.rec.Src[0])
	if err != nil {
		return err
	}
	tmp, err := p.at.name(p.rec.Tmp)
	if err != nil {
		return err
	}
	if p.in == nil {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, tmp); err != nil {
			return err
		}
		if err := setLinkMeta(tmp, p.fi); err != nil {
			return err
		}
		fi, err := os.Lstat(tmp)
		if err != nil {
			return err
		}
		p.made = idOf(fi)
	} else if err := m.copyFile(p.at, tmp, p.rec.Src[0], p.in, p.fi, &p.made, func() error {
		if err := m.at("chunk"); err != nil {
			return err
		}
		return p.wanted(ctx)
	}); err != nil {
		return err
	}
	if err := m.at("copied"); err != nil {
		return err
	}
	if p.in != nil {
		now, err := p.in.Stat()
		if err != nil {
			return err
		}
		if now.Sys().(*syscall.Stat_t).Ctim != p.fi.Sys().(*syscall.Stat_t).Ctim {
			return errChanged
		}
	}
	return p.unchanged(ctx)
}

// publish gives a copy that is on disk its final names.
func (m *mover) publish(ctx context.Context, p *pending) error {
	if err := p.unchanged(ctx); err != nil {
		return err
	}
	tmp, err := p.at.name(p.rec.Tmp)
	if err != nil {
		return err
	}
	for i, d := range p.rec.Dst {
		name, err := p.at.name(d)
		if err != nil {
			return err
		}
		// An edit under an earlier name must not become the new baseline.
		if p.ctime != nil {
			fi, err := os.Lstat(tmp)
			if err != nil {
				return err
			}
			if fi.Sys().(*syscall.Stat_t).Ctim != *p.ctime {
				return errChanged
			}
		}
		// link, unlike rename, fails if the name exists.
		if err := os.Link(tmp, name); errors.Is(err, fs.ErrExist) {
			return errConflict
		} else if err != nil {
			return err
		}
		fi, err := os.Lstat(name)
		if err != nil {
			return err
		}
		// Somebody who can write there can give the temporary name to another
		// file. Only the verified copy may stand in for the source.
		if idOf(fi) != p.made {
			p.started = false
			return errors.Join(fmt.Errorf("%s: another file took the copy's temporary name, so no source was removed", d), os.Remove(name))
		}
		p.ctime = &fi.Sys().(*syscall.Stat_t).Ctim
		if err := m.at(fmt.Sprintf("linked%d", i)); err != nil {
			return err
		}
	}
	return nil
}

// release removes the source, once the final names are on disk.
func (m *mover) release(ctx context.Context, p *pending, sources syncer) error {
	if err := p.unchanged(ctx); err != nil {
		return err
	}
	// The source goes only while every new name still is the verified copy.
	for _, d := range p.rec.Dst {
		fi, err := p.at.lstat(d)
		if err != nil || idOf(fi) != p.made || p.ctime != nil && fi.Sys().(*syscall.Stat_t).Ctim != *p.ctime {
			return errChanged
		}
	}
	names := make([]string, len(p.rec.Src))
	for i, s := range p.rec.Src {
		d, err := p.at.dir(filepath.Dir(s))
		if err != nil {
			return err
		}
		if err := sources.add(fdName(d)); err != nil {
			return err
		}
		names[i] = fdName(d) + "/" + filepath.Base(s)
	}
	for i, s := range p.rec.Src {
		// The name may have been given to another file since the last look.
		now, err := os.Lstat(names[i])
		if err == nil && idOf(now) != idOf(p.fi) {
			err = errChanged
		}
		// A writer may have come between two names.
		if err == nil && p.leased && !leaseIntact(p.in) {
			err = errOpen
		}
		if err == nil {
			err = os.Remove(names[i])
		}
		if err != nil {
			// While every name from here on is there, the ones removed get
			// their names again, and the move is undone as a whole.
			if i > 0 && relink(names[i:], names[:i], idOf(p.fi)) {
				return err
			}
			if i > 0 {
				// Some names are gone already: the copy must stay.
				p.started = false
				return errors.Join(fmt.Errorf("copied, but %s stays: %w", s, err), p.at.remove(p.rec.Tmp))
			}
			return err
		}
		if err := m.at(fmt.Sprintf("removed%d", i)); err != nil {
			return err
		}
	}
	return nil
}

// relink gives the removed names of a file back to it, from one of the names
// still there. It does nothing unless all of those are there and one is the
// file; true means every removed name is back and on disk.
func relink(there, removed []string, file fileID) bool {
	keeper := ""
	for _, n := range there {
		fi, err := os.Lstat(n)
		if err != nil {
			return false
		}
		if idOf(fi) == file {
			keeper = n
		}
	}
	if keeper == "" {
		return false
	}
	for _, n := range removed {
		if err := os.Link(keeper, n); err != nil {
			return false
		}
		if err := syncDir(filepath.Dir(n)); err != nil {
			return false
		}
	}
	return true
}

// restore does the same after an interruption: some names of the source are
// gone, and the others are one file that still is what was copied.
func restore(names []string, copyName string) bool {
	var there, gone []string
	var file fileID
	for _, n := range names {
		if n == "" {
			return false // its folder is gone
		}
		fi, err := os.Lstat(n)
		if errors.Is(err, fs.ErrNotExist) {
			gone = append(gone, n)
			continue
		} else if err != nil || len(there) > 0 && idOf(fi) != file {
			return false
		}
		if same, err := identical(n, copyName, nil); err != nil || !same {
			return false
		}
		there, file = append(there, n), idOf(fi)
	}
	return len(gone) > 0 && relink(there, gone, file)
}

// move moves a batch of files and returns one error, or nil, for each. A source
// is removed only after its copy is on disk, compared, and visible under its
// final names.
func (m *mover) move(ctx context.Context, jobs []job, jf *journalFile, slot int) []error {
	batch := make([]*pending, len(jobs))
	targets, sources := syncer{}, syncer{}
	at := pinned()
	for _, j := range jobs {
		at.below(j.from, j.to)
	}
	defer func() {
		at.close()
		for _, p := range batch {
			if p != nil && p.in != nil {
				p.in.Close() // also gives up the lease
			}
		}
		targets.close()
		sources.close()
	}()
	killed, stuck, unfinished := false, false, false
	// each runs one phase for every job that is still going well.
	each := func(phase func(*pending) error) {
		for _, p := range batch {
			if killed || p.err != nil {
				continue
			}
			p.err = phase(p)
			killed = errors.Is(p.err, errKilled)
		}
	}
	all := func(err error) {
		each(func(*pending) error { return err })
	}

	var records []journal
	for i, j := range jobs {
		batch[i] = m.prepare(j, slot, i, at)
		if batch[i].err == nil {
			records = append(records, batch[i].rec)
		}
	}
	if len(records) > 0 {
		if err := jf.write(records); err != nil {
			all(err)
		} else if err := m.at("journal"); err != nil {
			all(err)
		}
		each(func(p *pending) error { return m.copy(ctx, p, slot, targets) })
		if err := targets.sync(); err != nil {
			all(err)
		}
		each(func(p *pending) error { return m.publish(ctx, p) })
		if err := targets.sync(); err != nil {
			all(err)
		}
		if !killed {
			if err := m.at("synced"); err != nil {
				killed = true
				all(err)
			}
		}
		each(func(p *pending) error { return m.release(ctx, p, sources) })
		// The temporary names go only when the sources are gone for good.
		if err := errors.Join(m.at("removed"), sources.sync()); err != nil {
			stuck = true
			all(err)
		} else {
			each(func(p *pending) error {
				if err := p.at.remove(p.rec.Tmp); err != nil {
					// The record is what names the leftover.
					unfinished = true
					return errors.Join(err, errStuck)
				}
				return nil
			})
		}
	}
	errs := make([]error, len(batch))
	for i, p := range batch {
		if killed && p.err == nil {
			p.err = errKilled
		}
		if p.err != nil && p.started && !killed && !stuck {
			if err := rollback(p.rec, at, p.ctime); err != nil {
				// The record must stay: it is what names the leftover.
				p.err, unfinished = errors.Join(p.err, err, errStuck), true
			}
		}
		if stuck && p.err != nil {
			p.err = errors.Join(p.err, errStuck)
		}
		errs[i] = at.tell(p.err)
	}
	// A power cut cleans nothing up.
	if len(records) > 0 && !killed && !stuck && !unfinished {
		err := targets.sync()
		if err == nil {
			err = jf.write(nil)
		}
		if err != nil {
			for i := range errs {
				errs[i] = errors.Join(errs[i], err)
			}
		}
	}
	return errs
}

// copyFile writes the file open as in, which is src, to the new name tmp.
func (m *mover) copyFile(at *pins, tmp, src string, in *os.File, fi fs.FileInfo, made *fileID, wanted func() error) error {
	out, err := os.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	if st, err := out.Stat(); err != nil {
		return err
	} else {
		*made = idOf(st)
	}
	if err := m.at("created"); err != nil {
		return err
	}
	if err := copyData(out, in, fi.Size(), wanted); err != nil {
		return err
	}
	if err := setMeta(at.file(out, tmp), at.file(in, src), fi); err != nil {
		return err
	}
	if st, err := out.Stat(); err != nil {
		return err
	} else if st.Size() != fi.Size() {
		return fmt.Errorf("%s: the copy has %d bytes instead of %d", tmp, st.Size(), fi.Size())
	}
	if err := m.at("verify"); err != nil {
		return err
	}
	// Read the copy from the disk again, not from memory.
	if err := out.Sync(); err != nil {
		return err
	}
	fadvise(out, fadvDontNeed)
	pos, err := differs(in, out, fi.Size(), wanted)
	if err != nil {
		return err
	}
	if pos >= 0 {
		return fmt.Errorf("%s: the copy differs from the source at byte %d, so the source stays. A disk, cable or memory wrote wrong data, or the file system said a part of the file was empty when it was not", tmp, pos)
	}
	// Do not let a large run fill memory: this also starts the writing. Small
	// files are left to the sync of the whole batch, which writes them
	// together.
	if fi.Size() >= chunk {
		fadvise(out, fadvDontNeed)
		fadvise(in, fadvDontNeed)
	}
	return out.Close()
}

// lstat is Lstat through the pinned folder.
func (p *pins) lstat(path string) (fs.FileInfo, error) {
	name, err := p.name(path)
	if err != nil {
		return nil, err
	}
	return os.Lstat(name)
}

func (p *pins) remove(path string) error {
	name, err := p.name(path)
	if err != nil {
		return err
	}
	return os.Remove(name)
}

func (p *pins) syncDir(path string) error {
	d, err := p.dir(path)
	if err != nil {
		return err
	}
	return syncDir(fdName(d))
}

// rollback removes what an unfinished move put on the target. ctime is that of
// the copy when this run published it; without it the copy is compared with the
// source. A file under its real name that somebody else changed stays.
func rollback(j journal, at *pins, ctime *syscall.Timespec) error {
	for _, d := range j.Dirs {
		_ = at.remove(d) // only ever an empty folder of ours
	}
	tmp, err := at.lstat(j.Tmp)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// The copy goes only while the source still has all its names.
	for _, s := range j.Src {
		if _, err := at.lstat(s); err != nil {
			return nil
		}
	}
	var published []string
	for _, d := range j.Dst {
		if fi, err := at.lstat(d); err == nil && idOf(fi) == idOf(tmp) {
			published = append(published, d)
		}
	}
	changed := false
	if len(published) > 0 {
		if ctime != nil {
			changed = tmp.Sys().(*syscall.Stat_t).Ctim != *ctime
		} else {
			src, err1 := at.name(j.Src[0])
			copyName, err2 := at.name(j.Tmp)
			if err := errors.Join(err1, err2); err != nil {
				return err
			}
			same, err := identical(src, copyName, nil)
			changed = err != nil || !same
		}
	}
	var errs []error
	if !changed {
		for _, d := range published {
			errs = append(errs, at.remove(d), at.syncDir(filepath.Dir(d)))
		}
	}
	// The temporary name is how a later try knows the others: it goes last.
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return at.remove(j.Tmp)
}

// recoverOne finishes or undoes the move a journal describes. It returns the
// sources it had to keep because they differ from the copy, and put is true
// when the move was finished and not undone.
func recoverOne(j journal, open map[fileID]bool, at *pins) (kept []string, put bool, err error) {
	for _, d := range j.Dirs {
		_ = at.remove(d)
	}
	tmp, err := at.lstat(j.Tmp)
	if errors.Is(err, fs.ErrNotExist) {
		// Not started, or finished: the temporary name goes last. A run cut
		// right after that left the record of a finished move.
		return nil, allMoved(j, at), nil
	} else if err != nil {
		return nil, false, err
	}
	for _, d := range j.Dst {
		if fi, err := at.lstat(d); errors.Is(err, fs.ErrNotExist) || err == nil && idOf(fi) != idOf(tmp) {
			return nil, false, rollback(j, at, nil) // no source was removed yet
		} else if err != nil {
			return nil, false, err
		}
	}
	// After a crash without a power cut the copy may still be in memory only.
	d, err := at.dir(filepath.Dir(j.Tmp))
	if err != nil {
		return nil, false, err
	}
	dir, err := os.Open(fdName(d))
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	if err := syncfs(dir); err != nil {
		return nil, false, err
	}
	copyName, err := at.name(j.Tmp)
	if err != nil {
		return nil, false, err
	}
	// A source whose folder is gone is gone; one behind a link stops it all.
	names := make([]string, len(j.Src))
	for i, s := range j.Src {
		if names[i], err = at.name(s); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, false, err
		}
	}
	// Since the crash a program may have opened a source again. While all
	// names are still there the move is undone, unless the copy was changed.
	used := false
	for _, s := range names {
		used = used || s != "" && inUse(s, open)
	}
	// Some names are gone already and another is in use: it cannot be
	// finished, so they come back and all stay together.
	if used && restore(names, copyName) {
		return nil, false, rollback(j, at, nil)
	}
	undo := used
	for _, s := range names {
		if s == "" {
			undo = false
			continue
		}
		same, err := identical(s, copyName, nil)
		undo = undo && err == nil && same
	}
	if undo {
		return nil, false, rollback(j, at, nil)
	}
	var held holding
	defer held.close()
	for i, s := range names {
		if s == "" {
			continue
		}
		same, err := held.identical(s, copyName)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if errors.Is(err, errOpen) {
			same = false
		} else if err != nil {
			return kept, false, err
		}
		if same {
			recoveryCompared(s)
		}
		// A name made since the crash, outside the move, would be parted from
		// these.
		if same && moreNames(s, names) {
			same = false
		}
		if !same || open[held.id] || !held.intact(s) {
			// The lease would keep the comparison out.
			held.close()
			if same && restore(names, copyName) {
				return kept, false, rollback(j, at, nil)
			}
			kept = append(kept, j.Src[i])
			continue
		}
		if err := errors.Join(os.Remove(s), syncDir(filepath.Dir(s))); err != nil {
			return kept, false, err
		}
	}
	return kept, true, at.remove(j.Tmp)
}

// allMoved says that every source of a move is gone and every final name is
// there.
func allMoved(j journal, at *pins) bool {
	for _, s := range j.Src {
		if _, err := at.lstat(s); !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	for _, d := range j.Dst {
		if _, err := at.lstat(d); err != nil {
			return false
		}
	}
	return true
}

// moreNames says whether a file has names besides the ones of its move.
func moreNames(path string, names []string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return true
	}
	ours := 0
	for _, n := range names {
		if o, err := os.Lstat(n); n != "" && err == nil && idOf(o) == idOf(fi) {
			ours++
		}
	}
	return int(fi.Sys().(*syscall.Stat_t).Nlink) > ours
}

// recoveryCompared is where a test steps in.
var recoveryCompared = func(string) {}

// holding is a source held open under a lease, from before it is compared until
// its names are gone. The names of one move are hard links, so one is enough.
type holding struct {
	f      *os.File
	id     fileID
	leased bool
	ctime  syscall.Timespec // as it was when the comparison began
}

func (h *holding) identical(src, copy string) (bool, error) {
	fi, err := os.Lstat(src)
	if err != nil {
		return false, err
	}
	if fi.Mode().IsRegular() && (h.f == nil || idOf(fi) != h.id) {
		h.close()
		f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return false, errOpen // another program's lease, or unreadable
		}
		h.f, h.id = f, idOf(fi)
		held, supported := lease(f)
		if supported && !held {
			h.close() // the next name must ask again
			return false, errOpen
		}
		h.leased = held
	}
	h.id = idOf(fi)
	h.ctime = fi.Sys().(*syscall.Stat_t).Ctim
	return identical(src, copy, h.f)
}

// intact says that nobody has asked for the file, and that nothing about it
// was changed, since the comparison of src began.
func (h *holding) intact(src string) bool {
	fi, err := os.Lstat(src)
	return err == nil && idOf(fi) == h.id && fi.Sys().(*syscall.Stat_t).Ctim == h.ctime && (!h.leased || leaseIntact(h.f))
}

func (h *holding) close() {
	if h.f != nil {
		h.f.Close()
		h.f, h.leased = nil, false
	}
}

// inUse says that another program has the file open.
func inUse(path string, open map[fileID]bool) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if open[idOf(fi)] {
		return true
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return true // a lease of another program, or unreadable: leave it
	}
	defer f.Close()
	held, supported := lease(f)
	return supported && !held
}

// identical compares type, owner, rights, size, attributes and content of two
// names. held, when given, is a already open: opening it again would break the
// lease on it.
func identical(a, b string, held *os.File) (bool, error) {
	ai, err := os.Lstat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Lstat(b)
	if err != nil {
		return false, err
	}
	as, bs := ai.Sys().(*syscall.Stat_t), bi.Sys().(*syscall.Stat_t)
	if ai.Mode() != bi.Mode() || as.Uid != bs.Uid || as.Gid != bs.Gid {
		return false, nil
	}
	if ai.Mode()&fs.ModeSymlink != 0 {
		x, err1 := os.Readlink(a)
		y, err2 := os.Readlink(b)
		return x == y, errors.Join(err1, err2)
	}
	if ai.Size() != bi.Size() || !ai.ModTime().Equal(bi.ModTime()) {
		return false, nil
	}
	var sums [2][32]byte
	var attrs [2]map[string]string
	for i, p := range []string{a, b} {
		f := held
		if i == 1 || f == nil {
			if f, err = os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0); err != nil {
				return false, err
			}
			defer f.Close()
		} else if _, err := f.Seek(0, io.SeekStart); err != nil {
			return false, err
		}
		if attrs[i], err = keptXattrs(fdName(f)); err != nil {
			return false, err
		}
		// Whole content: the two may have their holes in different places.
		if sums[i], err = sumAll(f); err != nil {
			return false, err
		}
	}
	return sums[0] == sums[1] && maps.Equal(attrs[0], attrs[1]), nil
}

// dirMaker creates target folders with the source's owner, mode and times.
type dirMaker struct {
	mu   sync.Mutex
	made map[string]madeDir // folders created in this run
}

type madeDir struct {
	root  string
	mtime syscall.Timespec
}

// parts lists rel and its parents, outermost first.
func parts(rel string) []string {
	var out []string
	for ; rel != "." && rel != "/" && rel != ""; rel = filepath.Dir(rel) {
		out = append(out, rel)
	}
	slices.Reverse(out)
	return out
}

func dirTmp(path string, slot int) string {
	return filepath.Join(filepath.Dir(path), fmt.Sprintf("%sdir-%d-%d", tmpPrefix, os.Getpid(), slot))
}

// temporary names the temporary folders make could leave behind.
func (d *dirMaker) temporary(from, to, rel string, slot int) []string {
	var out []string
	for _, r := range parts(rel) {
		p := filepath.Join(to, r)
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			out = append(out, dirTmp(p, slot))
		}
	}
	return out
}

// make creates rel below to. A folder appears complete: it gets its owner and
// mode under a temporary name first.
func (d *dirMaker) make(at *pins, from, to, rel string, slot int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range parts(rel) {
		path, src := filepath.Join(to, r), filepath.Join(from, r)
		name, err := at.name(path)
		if err != nil {
			return err
		}
		if fi, err := os.Lstat(name); err == nil {
			if fi.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("%s: %w", path, errLink)
			}
			if !fi.IsDir() {
				return fmt.Errorf("%s is not a folder: %w", path, errConflict)
			}
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		like, err := at.dir(src)
		if err != nil {
			return err
		}
		fi, err := like.Stat()
		if err != nil {
			return err
		}
		tmp := dirTmp(path, slot)
		tmpName, err := at.name(tmp)
		if err != nil {
			return err
		}
		if err := os.Mkdir(tmpName, 0o700); err != nil {
			return err
		}
		if err := setDirMeta(at, tmpName, tmp, src, like, fi); err != nil {
			return errors.Join(err, os.Remove(tmpName))
		}
		if err := os.Rename(tmpName, name); err != nil {
			return errors.Join(err, os.Remove(tmpName))
		}
		if err := syncDir(filepath.Dir(name)); err != nil {
			return err
		}
		if d.made == nil {
			d.made = map[string]madeDir{}
		}
		d.made[path] = madeDir{to, fi.Sys().(*syscall.Stat_t).Mtim}
	}
	return nil
}

func setDirMeta(at *pins, tmpName, tmp, src string, like *os.File, fi fs.FileInfo) error {
	out, err := os.OpenFile(tmpName, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer out.Close()
	// like was opened for its path only, which attributes cannot be read from.
	in, err := os.Open(fdName(like))
	if err != nil {
		return err
	}
	defer in.Close()
	return setMeta(at.file(out, tmp), at.file(in, src), fi)
}

// times sets the folders' change times again, after files were put in them.
func (d *dirMaker) times() error {
	var errs []error
	for p, m := range d.made {
		at := pinned(m.root)
		name, err := at.name(p)
		if err == nil {
			err = setTimes(name, m.mtime, m.mtime)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, at.tell(err))
		}
		at.close()
	}
	return errors.Join(errs...)
}
