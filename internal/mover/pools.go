package mover

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
