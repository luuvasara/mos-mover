package mover

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Pool is a pool of MOS, as far as the mover needs it.
type Pool struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// Root is what MOS mounts at /mnt/NAME.
	Root string `json:"-"`
	// Dirs hold the files: the disks of a mergerfs or NonRAID pool, else Root.
	Dirs []string `json:"-"`
	// Parity: the pool has parity disks (SnapRAID or NonRAID).
	Parity bool `json:"-"`
	// Create is the create policy of a pool of several disks, and MinFree the
	// free space below which mergerfs gives a disk no new file.
	Create  string `json:"-"`
	MinFree uint64 `json:"-"`
}

func (p Pool) union() bool { return p.Type == "mergerfs" || p.Type == "nonraid" }

// Pools reads MOS's pool list. ZFS pools are not in it: MOS finds those from
// the mounted file systems, and so do we.
func (o *Options) Pools() ([]Pool, error) {
	var list []struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Data []struct {
			Slot json.Number `json:"slot"`
		} `json:"data_devices"`
		Parity []json.RawMessage `json:"parity_devices"`
		Config struct {
			Policies struct {
				Create string `json:"create"`
			} `json:"policies"`
			MinFree any `json:"minfreespace"`
		} `json:"config"`
	}
	b, err := os.ReadFile(o.PoolsFile)
	if err == nil {
		err = json.Unmarshal(b, &list)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("MOS's pool list %s cannot be read, so nothing moves: %w", o.PoolsFile, err)
	}
	var out []Pool
	listed := map[string]bool{}
	for _, x := range list {
		if !poolName.MatchString(x.Name) {
			continue
		}
		p := Pool{Name: x.Name, Type: x.Type, Root: filepath.Join(o.Mnt, x.Name), Parity: len(x.Parity) > 0}
		if p.union() {
			// What MOS mounts a pool with when it names no policy.
			p.Create = cmp.Or(x.Config.Policies.Create, "mspmfs")
			if p.MinFree, err = sizeOf(x.Config.MinFree); err != nil {
				return nil, fmt.Errorf("pool %s: %w, so nothing moves. Correct the minimum free space of the pool on the Pools page, ex. 20G", x.Name, err)
			}
			for _, d := range x.Data {
				p.Dirs = append(p.Dirs, filepath.Join(o.Branches, x.Name, "disk"+d.Slot.String()))
			}
		} else {
			p.Dirs = []string{p.Root}
		}
		listed[p.Name] = true
		out = append(out, p)
	}
	mounts, err := o.Host.Mounts()
	if err != nil {
		return nil, err
	}
	for point, fstype := range mounts {
		name, ok := strings.CutPrefix(point, o.Mnt+"/")
		if ok && fstype == "zfs" && poolName.MatchString(name) && !listed[name] {
			out = append(out, Pool{Name: name, Type: "zfs", Root: point, Dirs: []string{point}})
		}
	}
	return out, nil
}

// sizeOf reads a minfreespace as mergerfs takes it: bytes, or a number with
// B, K, M, G or T.
func sizeOf(v any) (uint64, error) {
	s := ""
	switch x := v.(type) {
	case nil:
		return 0, nil
	case string:
		s = strings.ToUpper(strings.TrimSpace(x))
	case float64:
		s = strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return 0, fmt.Errorf("its minfreespace %v cannot be read", v)
	}
	if s == "" {
		return 0, nil
	}
	unit := uint64(1)
	if i := strings.IndexByte("BKMGT", s[len(s)-1]); i >= 0 {
		unit, s = 1<<(10*i), s[:len(s)-1]
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n > (1<<62)/unit {
		return 0, fmt.Errorf("its minfreespace %v cannot be read", v)
	}
	return n * unit, nil
}

// missing names the first folder of the pool that should be a mount and is not.
func (p Pool) missing(mounts map[string]string) string {
	if len(p.Dirs) == 0 {
		return p.Root
	}
	for _, d := range append([]string{p.Root}, p.Dirs...) {
		if _, ok := mounts[d]; !ok {
			return d
		}
	}
	return ""
}

// Mounted says whether the pool and all its disks are mounted.
func (o *Options) Mounted(p Pool) bool {
	mounts, err := o.Host.Mounts()
	return err == nil && p.missing(mounts) == ""
}
