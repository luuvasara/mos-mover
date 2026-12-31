package mover

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The mover writes to the disks of a pool itself, so it chooses the disk as the
// pool's create policy would have (mergerfs, "policies"):
//
//   - ep..: only disks that already have the file's folder. Where no disk has
//     it yet, the closest folder above it that one does have decides.
//   - msp..: the same, but when none of those has room, the disks that have the
//     folder above, and so on up.
//   - all others: every disk.
//
// Among those: ff and all the first, lfs the least free, lus the least used,
// others the most free. pfrd and rand are chance in mergerfs; most free is taken, so
// that a plan says what a run does.

// choose picks the target for an item of need bytes whose parent folder is
// dir. It returns nil when no disk that the policy allows has room.
func (p *planner) choose(pool Pool, targets []*Store, dir string, need, keep uint64) *Store {
	fits := func(t *Store) bool { return t.free >= need+keep && t.free >= pool.MinFree }
	policy := pool.Create
	rank := policy
	kind := ""
	for _, prefix := range []string{"msp", "ep"} {
		if r, ok := strings.CutPrefix(policy, prefix); ok {
			kind, rank = prefix, r
			break
		}
	}
	var candidates []*Store
	if kind == "" {
		candidates = fitting(targets, fits)
	} else {
		for d := dir; ; d = filepath.Dir(d) {
			have := fitting(targets, func(t *Store) bool { return p.hasDir(t, d) })
			candidates = fitting(have, fits)
			if d == "." || len(candidates) > 0 || kind == "ep" && len(have) > 0 {
				break
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	better := func(a, b *Store) bool {
		switch rank {
		case "ff", "all":
			return false
		case "lfs":
			return a.free < b.free
		case "lus":
			return a.size-min(a.free, a.size) < b.size-min(b.free, b.size)
		}
		return a.free > b.free
	}
	best := candidates[0]
	for _, t := range candidates[1:] {
		if better(t, best) {
			best = t
		}
	}
	return best
}

func fitting(targets []*Store, ok func(*Store) bool) []*Store {
	return slices.DeleteFunc(slices.Clone(targets), func(t *Store) bool { return !ok(t) })
}

// hasDir says whether a disk has the folder, or will have it by this plan.
func (p *planner) hasDir(t *Store, dir string) bool {
	if dir == "." || p.planned[filepath.Join(t.Path, dir)] {
		return true
	}
	fi, err := os.Lstat(filepath.Join(t.Path, dir))
	return err == nil && fi.IsDir()
}

// noRoom says why no disk was chosen.
func noRoom(pool Pool, keepGiB int) string {
	s := fmt.Sprintf("no disk of %s has room for it and the %d GiB that are kept free", pool.Name, keepGiB)
	if pool.MinFree > 0 {
		s += fmt.Sprintf("; the pool also gives no new file to a disk with less than %d MiB free (its minimum free space)", pool.MinFree>>20)
	}
	if strings.HasPrefix(pool.Create, "ep") {
		s += fmt.Sprintf("; its create policy %s only uses disks that already have the folder", pool.Create)
	}
	return s
}

// linked adds to the reason for leaving a file its other names, which stay or
// go with it.
func linked(rels []string, reason string) string {
	if len(rels) < 2 {
		return reason
	}
	const most = 5
	names := strings.Join(rels[:min(len(rels), most)], ", ")
	if n := len(rels) - most; n > 0 {
		names += fmt.Sprintf(" and %d more", n)
	}
	return fmt.Sprintf("%s. It has several names (hard links), which stay together: %s", reason, names)
}
