package mover

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Store is one disk, or a pool that is one file system, as a source or target.
type Store struct {
	Name  string `json:"name"` // the pool
	Path  string `json:"path"`
	Group string `json:"-"` // stores of one group share one writer
	size  uint64
	free  uint64 // less what is already planned for it
}

// Item is one file (with all its hard-linked names) or one empty folder.
type Item struct {
	From *Store   `json:"from"`
	To   *Store   `json:"to"`
	Rels []string `json:"rels"` // below the root of the disk
	Dir  bool     `json:"dir,omitempty"`
	Size int64    `json:"size"`

	floor   uint64
	minFree uint64 // the target pool's minimum free space
	top     string // the folder of the move; it stays
}

// Note is a file that stays where it is, and why.
type Note struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Plan is what a run would do.
type Plan struct {
	Items     []Item   `json:"items"`
	Skipped   []Note   `json:"skipped"`   // on purpose: in use, too new, excluded
	Conflicts []Note   `json:"conflicts"` // the user has to decide
	NoSpace   []Note   `json:"no_space"`
	Warnings  []string `json:"warnings"`
	Files     int      `json:"files"`
	Bytes     int64    `json:"bytes"`
}

// Options is everything a run needs.
type Options struct {
	Settings  Settings
	Host      Host
	Now       time.Time
	Proc      string // /proc
	Sys       string // /sys
	PoolsFile string // MOS's pools.json
	Mnt       string // /mnt
	Branches  string // /var/mergerfs
	Locked    func() // a run calls it once it holds the lock; may be nil
	// NoCommand is why the command after a run must not be started.
	NoCommand error
	recovered bool // the run finished a move an interrupted one began
}

func (o *Options) defaults() {
	if o.Host == nil {
		o.Host = Linux{}
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	for dst, v := range map[*string]string{&o.Proc: "/proc", &o.Sys: "/sys", &o.PoolsFile: "/boot/config/pools.json", &o.Mnt: "/mnt", &o.Branches: "/var/mergerfs"} {
		if *dst == "" {
			*dst = v
		}
	}
}

type planner struct {
	o      *Options
	plan   *Plan
	pools  []Pool
	mounts map[string]string
	stores map[string]*Store
	open   map[fileID]bool
	freed  map[string]uint64 // bytes already planned to leave each pool
	// planned are the folders the items so far will make on the targets.
	planned map[string]bool
	taken   map[string]bool // names of planned items; true is a folder
}

// pool checks that a pool is really there and can be written.
func (p *planner) pool(name string) (Pool, []*Store, error) {
	i := slices.IndexFunc(p.pools, func(x Pool) bool { return x.Name == name })
	if i < 0 {
		return Pool{}, nil, fmt.Errorf("MOS has no pool named %q, or it is a ZFS pool that is not mounted at %s/%s; choose an existing pool on the Mover page", name, p.o.Mnt, name)
	}
	pool := p.pools[i]
	if at := pool.missing(p.mounts); at != "" {
		return pool, nil, fmt.Errorf("pool %s is not mounted (%s is missing), so nothing moves: files written there would be lost at the next start. Mount the pool on the Pools page, then run again", name, at)
	}
	var out []*Store
	for _, dir := range pool.Dirs {
		s := p.stores[dir]
		if s == nil {
			size, free, readOnly, err := p.o.Host.Usage(dir)
			if err != nil {
				return pool, nil, fmt.Errorf("%s: %w", dir, err)
			}
			if readOnly {
				return pool, nil, fmt.Errorf("pool %s is mounted read-only (%s), so no file can be moved; mount it for writing, then run again", name, dir)
			}
			s = &Store{Name: name, Path: dir, Group: name, size: size, free: free}
			p.stores[dir] = s
		}
		out = append(out, s)
	}
	return pool, out, nil
}

// checkFolder refuses a folder that leads somewhere else, and says whether it
// is there at all.
func checkFolder(root, folder string) (bool, error) {
	at := root
	for _, part := range strings.Split(folder, "/") {
		at = filepath.Join(at, part)
		fi, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if !fi.IsDir() {
			return false, fmt.Errorf("%s is a link or a file, not a folder; give the real folder, as a link could lead outside the pool", at)
		}
	}
	return true, nil
}

// found is one file or empty folder below a source.
type found struct {
	from *Store
	rels []string
	info fs.FileInfo
}

// otherMover matches the work folder and the half-copied files of another mover built like
// this one, ex. .array-mover and .array-mv~12-0-1. That mover finishes or removes them itself;
// moved to another pool they would be out of its sight and stay there as broken copies.
var otherMover = regexp.MustCompile(`^\.[a-z]+-(mover$|mv~)`)

// walk lists what a folder holds, one entry per file even if it has several
// names. A file that vanishes while we look is not an error.
func (p *planner) walk(from *Store, top string) ([]*found, error) {
	var out []*found
	byID := map[fileID]*found{}
	start := filepath.Join(from.Path, top)
	err := filepath.WalkDir(start, func(full string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		if d.Name() == StateDir || strings.HasPrefix(d.Name(), tmpPrefix) || otherMover.MatchString(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if _, mounted := p.mounts[full]; mounted && full != start {
			p.plan.Skipped = append(p.plan.Skipped, Note{full, "another file system is mounted here, ex. a ZFS dataset or a remote share; add a move for that folder itself if it should move"})
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from.Path, full) // full is below from.Path
		if d.IsDir() {
			// Folders with content come along with their files.
			entries, err := os.ReadDir(full)
			if errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipDir
			} else if err != nil {
				return err
			}
			if len(entries) == 0 && rel != top {
				out = append(out, &found{from, []string{rel}, info})
			}
			return nil
		}
		if f := byID[idOf(info)]; f != nil {
			f.rels = append(f.rels, rel)
			return nil
		}
		f := &found{from, []string{rel}, info}
		byID[idOf(info)] = f
		out = append(out, f)
		return nil
	})
	return out, err
}

// excluded matches the patterns on the path inside the pool. A pattern that
// matches a folder covers what is in it.
func excluded(patterns []string, rel string) bool {
	for _, pat := range patterns {
		pat = strings.TrimSuffix(pat, "/")
		for r := rel; r != "."; r = filepath.Dir(r) {
			if ok, _ := path.Match(pat, r); ok {
				return true
			}
		}
	}
	return false
}

// move adds what one line of the settings would move.
func (p *planner) move(m Move) error {
	src, from, err := p.pool(m.From)
	if err != nil {
		return err
	}
	dst, to, err := p.pool(m.To)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%s from %s to %s", m.Folder, m.From, m.To)
	present := false
	for _, s := range from {
		ok, err := checkFolder(s.Path, m.Folder)
		if err != nil {
			return err
		}
		present = present || ok
	}
	for _, s := range to {
		if _, err := checkFolder(s.Path, m.Folder); err != nil {
			return err
		}
	}
	if !present {
		p.plan.Warnings = append(p.plan.Warnings, fmt.Sprintf("%s: there is no folder %s on pool %s, so nothing moves", label, m.Folder, m.From))
		return nil
	}
	var size, used uint64
	for _, s := range from {
		size += s.size
		used += s.size - min(s.free, s.size)
	}
	// A move that stops at a level counts what earlier moves take from the pool.
	left := used - min(p.freed[m.From], used)
	if percent := used * 100 / max(size, 1); m.Start > 0 && percent < uint64(m.Start) {
		p.plan.Warnings = append(p.plan.Warnings, fmt.Sprintf("%s: %s is %d%% full, under the start level of %d%%, so nothing moves", label, m.From, percent, m.Start))
		return nil
	}
	for _, pool := range []Pool{src, dst} {
		if pool.Type == "mergerfs" && pool.Parity {
			p.plan.Warnings = append(p.plan.Warnings, fmt.Sprintf("%s: pool %s has SnapRAID parity, which does not follow the move; sync SnapRAID after the run, or a failed disk may not be rebuilt in full", label, pool.Name))
		}
	}
	var list []*found
	seen := map[string]bool{}
	twice := map[string]bool{}
	for _, s := range from {
		f, err := p.walk(s, m.Folder)
		if err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		for _, x := range f {
			if !x.info.IsDir() {
				for _, rel := range x.rels {
					twice[rel] = twice[rel] || seen[rel]
					seen[rel] = true
				}
			}
		}
		list = append(list, f...)
	}
	if m.Stop > 0 {
		slices.SortStableFunc(list, func(a, b *found) int { return a.info.ModTime().Compare(b.info.ModTime()) })
	}
	floor := uint64(p.o.Settings.KeepFree) << 30
next:
	for _, f := range list {
		full := filepath.Join(f.from.Path, f.rels[0])
		note := func(notes *[]Note, reason string) { *notes = append(*notes, Note{full, linked(f.rels, reason)}) }
		it := Item{From: f.from, Rels: f.rels, Dir: f.info.IsDir(), floor: floor, top: m.Folder}
		if !it.Dir {
			mode := f.info.Mode()
			st := f.info.Sys().(*syscall.Stat_t)
			switch {
			case slices.ContainsFunc(f.rels, func(rel string) bool { return twice[rel] }):
				note(&p.plan.Conflicts, "exists on more than one disk of "+m.From+"; keep the one you want and remove the other")
				continue
			case !mode.IsRegular() && mode&fs.ModeSymlink == 0:
				note(&p.plan.Skipped, "a socket, pipe or device, which is not copied")
				continue
			case uint64(len(f.rels)) < uint64(st.Nlink):
				note(&p.plan.Skipped, fmt.Sprintf("has a hard link outside this folder, which a move would break: %d of its %d names are below %s. Move a folder that holds all of them", len(f.rels), st.Nlink, m.Folder))
				continue
			case p.open[idOf(f.info)]:
				note(&p.plan.Skipped, "in use by a program; it moves at a later run")
				continue
			}
			it.Size = st.Blocks * 512
		}
		for _, t := range to {
			for _, rel := range f.rels {
				fi, err := os.Lstat(filepath.Join(t.Path, rel))
				if errors.Is(err, fs.ErrNotExist) {
					continue
				} else if err != nil {
					note(&p.plan.Conflicts, err.Error())
					continue next
				}
				if !it.Dir || !fi.IsDir() {
					note(&p.plan.Conflicts, "also exists on "+m.To+"; nothing is overwritten, so keep the one you want and remove the other")
					continue next
				}
			}
		}
		if p.clash(to, f.rels, it.Dir) {
			note(&p.plan.Conflicts, "an earlier move of this run puts the same name on "+m.To+", and only one of the two would show there, so this one stays; keep the one you want and remove the other")
			continue
		}
		for _, rel := range f.rels {
			if excluded(m.Exclude, rel) {
				note(&p.plan.Skipped, "excluded by a pattern of this move")
				continue next
			}
		}
		if m.MinAge > 0 && p.o.Now.Sub(f.info.ModTime()) < time.Duration(m.MinAge)*time.Hour {
			note(&p.plan.Skipped, fmt.Sprintf("changed less than %d hours ago", m.MinAge))
			continue
		}
		if m.Stop > 0 && left*100 <= size*uint64(m.Stop) {
			note(&p.plan.Skipped, fmt.Sprintf("%s is down to %d%%, the level where this move stops", m.From, m.Stop))
			continue
		}
		if it.Dir {
			// A folder that is already on a target disk is there.
			if slices.ContainsFunc(to, func(t *Store) bool {
				_, err := os.Lstat(filepath.Join(t.Path, f.rels[0]))
				return err == nil
			}) {
				continue
			}
		}
		it.minFree = dst.MinFree
		it.To = p.choose(dst, to, filepath.Dir(f.rels[0]), uint64(it.Size), floor)
		if it.To == nil {
			note(&p.plan.NoSpace, noRoom(dst, p.o.Settings.KeepFree))
			continue
		}
		for _, rel := range f.rels {
			if !it.Dir {
				rel = filepath.Dir(rel)
			}
			for ; rel != "."; rel = filepath.Dir(rel) {
				p.planned[filepath.Join(it.To.Path, rel)] = true
			}
		}
		p.take(it.To.Path, f.rels, it.Dir)
		it.To.free -= uint64(it.Size)
		left -= min(uint64(it.Size), left)
		p.freed[m.From] += uint64(it.Size)
		p.plan.Items = append(p.plan.Items, it)
		p.plan.Files++
		p.plan.Bytes += it.Size
	}
	return nil
}

// clash says whether an earlier item of this run takes one of these names on one
// of these disks: as a file, or, for a file, as a folder, or by making a file of
// one of its folders.
func (p *planner) clash(disks []*Store, rels []string, dir bool) bool {
	for _, t := range disks {
		for _, rel := range rels {
			if isDir, ok := p.taken[filepath.Join(t.Path, rel)]; ok && !(dir && isDir) {
				return true
			}
			for up := filepath.Dir(rel); up != "."; up = filepath.Dir(up) {
				if isDir, ok := p.taken[filepath.Join(t.Path, up)]; ok && !isDir {
					return true
				}
			}
		}
	}
	return false
}

// take notes the names an item of the plan will have on its disk.
func (p *planner) take(disk string, rels []string, dir bool) {
	for _, rel := range rels {
		p.taken[filepath.Join(disk, rel)] = dir
		for up := filepath.Dir(rel); up != "."; up = filepath.Dir(up) {
			p.taken[filepath.Join(disk, up)] = true
		}
	}
}

// MovePlan lists what a run would move now. It changes nothing.
func MovePlan(o Options) (*Plan, error) {
	o.defaults()
	if err := o.Settings.Check(); err != nil {
		return nil, err
	}
	pools, err := o.Pools()
	if err != nil {
		return nil, err
	}
	mounts, err := o.Host.Mounts()
	if err != nil {
		return nil, err
	}
	p := &planner{o: &o, plan: &Plan{}, pools: pools, mounts: mounts, stores: map[string]*Store{}, open: openFiles(o.Proc, o.Sys), freed: map[string]uint64{}, planned: map[string]bool{}, taken: map[string]bool{}}
	if len(o.Settings.Moves) == 0 {
		p.plan.Warnings = append(p.plan.Warnings, "No move is set up, so nothing moves. Add one on the Mover page, ex. folder media from pool fast to pool slow")
	}
	for i, m := range o.Settings.Moves {
		if err := p.move(m); err != nil {
			return nil, fmt.Errorf("move %d: %w", i+1, err)
		}
	}
	return p.plan, nil
}

// sortedUnique is used for the folders to tidy up, deepest first.
func sortedUnique(dirs []string) []string {
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	slices.Reverse(dirs)
	return dirs
}
