package mover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Summary is the result of a run.
type Summary struct {
	Planned    int      `json:"planned"`
	Moved      int      `json:"moved"`
	Bytes      int64    `json:"bytes"`
	Recovered  []string `json:"recovered,omitempty"`
	Skipped    []Note   `json:"skipped,omitempty"`
	Conflicts  []Note   `json:"conflicts,omitempty"`
	NoSpace    []Note   `json:"no_space,omitempty"`
	Failed     []Note   `json:"failed,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	Seconds    float64  `json:"seconds"`
	Stopped    bool     `json:"stopped,omitempty"`
	StopReason string   `json:"stop_reason,omitempty"`
	TotalBytes int64    `json:"total_bytes"`
	// After is the command that ran at the end of the run.
	After *CommandResult `json:"after_run,omitempty"`
}

// Status is written while a run is going on.
type Status struct {
	Running bool      `json:"running"`
	PID     int       `json:"pid"`
	Command string    `json:"command"`
	Started time.Time `json:"started"`
	Summary Summary   `json:"summary"`
}

// Runtime is where a run keeps its lock and status. It is in RAM on MOS.
type Runtime string

// Lock keeps two runs apart, scheduled and started by hand alike.
func (r Runtime) Lock() (release func(), err error) {
	if err := os.MkdirAll(string(r), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(string(r), "lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	// Status and Stop take the lock for a moment to see whether a run has it.
	for try := 0; err != nil && try < 20; try++ {
		time.Sleep(10 * time.Millisecond)
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err != nil {
		f.Close()
		return nil, errors.New("another mover run, or its command after the run, is going on, and two at once could move the same file; wait for it to finish, or press Stop")
	}
	return func() { f.Close() }, nil
}

func (r Runtime) statusFile() string { return filepath.Join(string(r), "status.json") }

func (r Runtime) write(s Status) {
	b, err := json.Marshal(s)
	if err != nil {
		return
	}
	// Only information: a failure to write it does not stop a run.
	tmp := r.statusFile() + ".new"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, r.statusFile())
	}
}

// Status reads the last run. Running is checked against the lock, so a run that
// was killed does not look alive.
func (r Runtime) Status() (Status, error) {
	s, err := r.read()
	if err != nil || !s.Running {
		return s, err
	}
	release, err := r.Lock()
	if err != nil {
		return s, nil // it runs
	}
	defer release()
	// It may have ended after the first look: what it wrote last counts.
	s, err = r.read()
	s.Running = false
	return s, err
}

func (r Runtime) read() (Status, error) {
	var s Status
	b, err := os.ReadFile(r.statusFile())
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	} else if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, err
	}
	return s, nil
}

// Recover finishes or undoes the moves an interrupted run left behind. A record
// it cannot trust is neither acted on nor removed.
// put says that a move was finished: files are on the target that the
// interrupted run never counted.
func Recover(roots []string, proc, sys string) (done []string, put bool, err error) {
	open := openFiles(proc, sys)
	var errs []error
	for _, root := range roots {
		at := pinned(roots...)
		d, p, err := recoverDisk(at, root, open)
		at.close()
		done, put = append(done, d...), put || p
		errs = append(errs, at.tell(err))
	}
	return done, put, errors.Join(errs...)
}

// trusted gives the records of one journal, if the mover itself can have
// written it.
func trusted(at *pins, file string, roots []string) ([]journal, error) {
	name, err := at.name(file)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s is a link, not a journal of the mover; look at it, then remove it and run again", file)
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file; look at it, then remove it and run again", file)
	}
	if err := ours(fi, file); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var records []journal
	// An empty or half-written record was never acted on: the record reaches
	// the disk before the move starts.
	if json.Unmarshal(b, &records) != nil {
		return nil, nil
	}
	inside := func(paths ...string) bool {
		for _, p := range paths {
			ok := false
			for _, r := range roots {
				rel, below := strings.CutPrefix(p, r+"/")
				ok = ok || below && filepath.Clean(p) == p && rel != StateDir && !strings.HasPrefix(rel, StateDir+"/")
			}
			if !ok {
				return false
			}
		}
		return true
	}
	for _, j := range records {
		if len(j.Src) == 0 || len(j.Dst) == 0 || !inside(append(append(append([]string{j.Tmp}, j.Src...), j.Dst...), j.Dirs...)...) {
			return nil, fmt.Errorf("%s names %s and %s, which are not both on mounted pools; mount the pool that is missing, then run again. If every pool is mounted, the file is not one of the mover's: look at it, then remove it", file, j.Src, j.Dst)
		}
		odd := !strings.HasPrefix(filepath.Base(j.Tmp), tmpPrefix) || filepath.Dir(j.Tmp) != filepath.Dir(j.Dst[0])
		for _, d := range j.Dirs {
			odd = odd || !strings.HasPrefix(filepath.Base(d), tmpPrefix+"dir-")
		}
		if odd {
			return nil, fmt.Errorf("%s names temporary files the mover does not make (%s), so nothing in it was done; look at it, then remove it and run again", file, j.Tmp)
		}
		// A name of an earlier version's record is used only when it is there
		// as written.
		for _, s := range j.Src {
			if !j.lossy {
				break
			}
			if _, err := at.lstat(s); err != nil {
				return nil, fmt.Errorf("%s was written by an earlier version, which could not record a file name that is not UTF-8 (%s), so the interrupted move can be neither finished nor undone, and nothing was changed. Look in %s for files whose names start with %s: remove one only after you have seen that the file is complete under its own name on the source or the target pool. Then remove %s and run again", file, s, filepath.Dir(j.Tmp), tmpPrefix, file)
			}
		}
	}
	return records, nil
}

func recoverDisk(at *pins, root string, open map[fileID]bool) (done []string, put bool, err error) {
	dir := filepath.Join(root, StateDir)
	fi, err := at.lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	if !fi.IsDir() {
		return nil, false, fmt.Errorf("%s is a link or a file, not the mover's folder; look at it, then remove it and run again", dir)
	}
	d, err := at.dir(dir)
	if err != nil {
		return nil, false, err
	}
	if fi, err = d.Stat(); err != nil {
		return nil, false, err
	}
	if err := ours(fi, dir); err != nil {
		return nil, false, err
	}
	entries, err := os.ReadDir(fdName(d))
	if err != nil {
		return nil, false, err
	}
	var errs []error
	for _, e := range entries {
		if ok, _ := filepath.Match("journal*.json", e.Name()); !ok {
			continue
		}
		file := filepath.Join(dir, e.Name())
		records, err := trusted(at, file, at.roots)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		failed := false
		for _, j := range records {
			_, statErr := at.lstat(j.Tmp)
			kept, finished, err := recoverOne(j, open, at)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", file, err))
				failed = true
				continue
			}
			put = put || finished
			for _, k := range kept {
				done = append(done, k+" was kept: it differs from its copy, or a program has it open")
			}
			if statErr == nil {
				done = append(done, "finished or undone: "+strings.Join(j.Src, ", "))
			}
		}
		if failed {
			continue // keep the record for the next try
		}
		if err := at.remove(file); err != nil {
			errs = append(errs, err)
		}
	}
	_ = at.remove(dir) // only if empty
	return done, put, errors.Join(errs...)
}

// maxWorkers limits how many pools are written at once.
const maxWorkers = 4

// run carries out a plan. Every group of targets gets its own writers.
type run struct {
	o       *Options
	m       *mover
	rt      Runtime
	mu      sync.Mutex
	status  Status
	sources map[string]string // folders that may have become empty, and their disks
}

// execute moves the items of a plan. A failed file does not stop the others;
// a stop request does.
func execute(ctx context.Context, o *Options, rt Runtime, command string, plan *Plan, step func(string) error) *Summary {
	r := &run{o: o, rt: rt, sources: map[string]string{},
		m: &mover{host: o.Host, open: openFiles(o.Proc, o.Sys), step: step}}
	start := time.Now()
	r.status = Status{Running: true, PID: os.Getpid(), Command: command, Started: start, Summary: Summary{
		Planned: len(plan.Items), TotalBytes: plan.Bytes, Skipped: plan.Skipped, Conflicts: plan.Conflicts,
		NoSpace: plan.NoSpace, Warnings: plan.Warnings}}
	rt.write(r.status)

	queues := map[string][]Item{}
	var order []string
	for _, it := range plan.Items {
		g := it.To.Group
		if queues[g] == nil {
			order = append(order, g)
		}
		queues[g] = append(queues[g], it)
	}
	limit := make(chan struct{}, maxWorkers)
	var wg sync.WaitGroup
	slot := 0
	for _, g := range order {
		items := make(chan Item, len(queues[g]))
		for _, it := range queues[g] {
			items <- it
		}
		close(items)
		// One writer per target pool: two would make its disks seek.
		slot++
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			r.worker(ctx, slot, items, limit)
		}(slot)
	}
	wg.Wait()
	r.tidy(plan)

	s := &r.status.Summary
	s.Seconds = time.Since(start).Seconds()
	if s.Stopped = ctx.Err() != nil; s.Stopped {
		s.StopReason = stopReason(ctx)
	}
	r.after(ctx)
	r.status.Running = false
	rt.write(r.status)
	return s
}

// A batch shares its syncs. It is kept small enough that a program waiting to
// open one of its files does not wait long.
const (
	batchFiles = 512
	batchBytes = 256 << 20
)

func (r *run) worker(ctx context.Context, slot int, items <-chan Item, limit chan struct{}) {
	journals := map[string]*journalFile{}
	defer func() {
		for root, jf := range journals {
			jf.f.Close()
			at := pinned(root)
			if fi, err := at.lstat(jf.path); err == nil && fi.Size() == 0 {
				_ = at.remove(jf.path)
				_ = at.remove(filepath.Join(root, StateDir))
			}
			at.close()
		}
	}()
	var next *Item // read, but it did not fit the last batch
	for {
		var batch []Item
		var size int64
		for len(batch) < batchFiles {
			if next == nil {
				it, ok := <-items
				if !ok {
					break
				}
				next = &it
			}
			if len(batch) > 0 && (next.Dir || batch[0].Dir || size+next.Size > batchBytes || next.From != batch[0].From) {
				break
			}
			batch, size, next = append(batch, *next), size+next.Size, nil
		}
		if len(batch) == 0 || ctx.Err() != nil {
			return
		}
		select {
		case limit <- struct{}{}:
		case <-ctx.Done():
			return
		}
		errs := r.batch(ctx, slot, batch, journals)
		<-limit
		for i, it := range batch {
			r.record(it, errs[i])
		}
		for _, err := range errs {
			if errors.Is(err, errKilled) || errors.Is(err, errStuck) {
				return
			}
		}
	}
}

// batch moves files, or makes one empty folder.
func (r *run) batch(ctx context.Context, slot int, batch []Item, journals map[string]*journalFile) []error {
	if it := batch[0]; it.Dir {
		if err := r.m.there(it.From.Path, it.To.Path); err != nil {
			return []error{err}
		}
		at := pinned(it.From.Path, it.To.Path)
		defer at.close()
		return []error{at.tell(r.m.dirs.make(at, it.From.Path, it.To.Path, it.Rels[0], slot))}
	}
	// The record lies on the source disk.
	root := batch[0].From.Path
	jf := journals[root]
	if jf == nil {
		var err error
		if jf, err = openJournal(root, slot); err != nil {
			errs := make([]error, len(batch))
			for i := range errs {
				errs[i] = err
			}
			return errs
		}
		journals[root] = jf
	}
	jobs := make([]job, len(batch))
	for i, it := range batch {
		jobs[i] = job{from: it.From.Path, to: it.To.Path, rels: it.Rels, size: it.Size, floor: it.floor, minFree: it.minFree}
	}
	return r.m.move(ctx, jobs, jf, slot)
}

func (r *run) record(it Item, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := &r.status.Summary
	full := filepath.Join(it.From.Path, it.Rels[0])
	note := func(notes *[]Note) {
		reason := err.Error()
		if !it.Dir {
			reason = linked(it.Rels, reason)
		}
		*notes = append(*notes, Note{full, reason})
	}
	switch {
	case err == nil:
		s.Moved++
		s.Bytes += it.Size
		for _, rel := range it.Rels {
			if !it.Dir {
				rel = filepath.Dir(rel)
			}
			// The folder of the move stays.
			for ; rel != it.top && rel != "."; rel = filepath.Dir(rel) {
				r.sources[filepath.Join(it.From.Path, rel)] = it.From.Path
			}
		}
	case errors.Is(err, errOpen), errors.Is(err, errChanged):
		note(&s.Skipped)
	case errors.Is(err, errConflict):
		note(&s.Conflicts)
	case errors.Is(err, errNoSpace), errors.Is(err, syscall.ENOSPC):
		note(&s.NoSpace)
	case errors.Is(err, context.Canceled):
	default:
		note(&s.Failed)
	}
	r.rt.write(r.status)
}

// tidy removes the source folders the moves emptied and restores the times of
// the new ones.
func (r *run) tidy(plan *Plan) {
	var dirs []string
	for d := range r.sources {
		dirs = append(dirs, d)
	}
	for _, d := range sortedUnique(dirs) {
		at := pinned(r.sources[d])
		_ = at.remove(d) // fails while anything is left in it
		at.close()
	}
	if err := r.m.dirs.times(); err != nil {
		r.status.Summary.Warnings = append(r.status.Summary.Warnings, err.Error())
	}
}

// Run recovers, plans and carries out one run.
func Run(ctx context.Context, o Options, rt Runtime) (*Summary, error) {
	return move(ctx, o, rt, nil)
}

func move(ctx context.Context, o Options, rt Runtime, step func(string) error) (*Summary, error) {
	release, err := rt.Lock()
	if err != nil {
		return nil, err
	}
	defer release()
	// Before Locked: a Stop asked for from then on is for this run.
	ctx, end := rt.watch(ctx, utmpFile)
	defer end()
	if o.Locked != nil {
		o.Locked()
	}
	o.defaults()
	roots, err := o.roots()
	if err != nil {
		return nil, err
	}
	done, put, err := Recover(roots, o.Proc, o.Sys)
	if err != nil {
		return nil, fmt.Errorf("an earlier run cannot be cleaned up, so nothing new moves: %w", err)
	}
	plan, err := MovePlan(o)
	if err != nil {
		return nil, err
	}
	o.recovered = put
	s := execute(ctx, &o, rt, "mover", plan, step)
	if len(done) > 0 {
		s.Recovered = done
		// The status on disk is what the page reads.
		if st, err := rt.Status(); err == nil {
			st.Summary.Recovered = done
			rt.write(st)
		}
	}
	return s, nil
}

// roots lists every disk where an earlier run may have left a record, whatever
// the settings say now.
func (o *Options) roots() ([]string, error) {
	pools, err := o.Pools()
	if err != nil {
		return nil, err
	}
	mounts, err := o.Host.Mounts()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range pools {
		for _, d := range p.Dirs {
			if _, ok := mounts[d]; ok {
				out = append(out, d)
			}
		}
	}
	return out, nil
}

// ParityBusy says whether a NonRAID pool of a move is being checked or rebuilt.
func ParityBusy(o Options) (bool, error) {
	o.defaults()
	pools, err := o.Pools()
	if err != nil {
		return false, err
	}
	uses := false
	for _, p := range pools {
		for _, m := range o.Settings.Moves {
			uses = uses || p.Type == "nonraid" && (m.From == p.Name || m.To == p.Name)
		}
	}
	if !uses {
		return false, nil
	}
	b, err := os.ReadFile(filepath.Join(o.Proc, "nmdstat"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "mdResyncPos="); ok && v != "0" {
			return true, nil
		}
	}
	return false, nil
}
