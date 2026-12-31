package mover

import (
	"strings"
	"testing"
)

// policyLab has a mergerfs pool "slow" of three disks with the given create
// policy. disk1 has the folder media/a and little room, disk2 has media and
// much room, disk3 has nothing and the most.
func policyLab(t *testing.T, create, minfree string) *lab {
	l := newLab(t)
	l.write("pools.json", `[{"name":"fast","type":"xfs"},{"name":"slow","type":"mergerfs",
	 "data_devices":[{"slot":1},{"slot":2},{"slot":3}],"config":{"policies":{"create":"`+create+`"},"minfreespace":"`+minfree+`"}}]`)
	l.mkdir("mergerfs/slow/disk3")
	l.host.mounts[l.p("mergerfs/slow/disk3")] = "xfs"
	l.mkdir(disk1 + "a")
	l.mkdir(disk2)
	for disk, free := range map[string]uint64{"disk1": 1 << 30, "disk2": 1 << 38, "disk3": 1 << 39} {
		l.host.free[l.p("mergerfs/slow/"+disk)] = free
	}
	return l
}

func TestCreatePolicyPicksTheDisk(t *testing.T) {
	for _, c := range []struct{ policy, file, disk string }{
		// an existing folder: only the disks that have it
		{"mspmfs", "a/f", "disk1"}, {"epmfs", "a/f", "disk1"}, {"mspmfs", "f", "disk2"}, {"epmfs", "f", "disk2"},
		// a new folder below media: the closest folder above it decides
		{"mspmfs", "new/f", "disk2"}, {"epmfs", "new/f", "disk2"},
		// no regard to folders
		{"mfs", "a/f", "disk3"}, {"pfrd", "a/f", "disk3"}, {"lfs", "a/f", "disk1"}, {"ff", "a/f", "disk1"}, {"lus", "a/f", "disk3"},
		// all is first-found for a create
		{"all", "a/f", "disk1"}, {"all", "f", "disk1"}, {"epall", "f", "disk1"},
	} {
		t.Run(c.policy+" "+c.file, func(t *testing.T) {
			l := policyLab(t, c.policy, "")
			l.write(fast+c.file, "x")
			s := l.move(nil)
			if s.Moved != 1 {
				t.Fatalf("%+v", s)
			}
			l.has("mergerfs/slow/"+c.disk+"/media/"+c.file, "x")
		})
	}
}

// One new folder goes to one disk, as the first file makes it there.
func TestCreatePolicyKeepsAFolderTogether(t *testing.T) {
	l := policyLab(t, "mspmfs", "")
	l.mkdir("mergerfs/slow/disk3/media")
	big := strings.Repeat("x", 1<<20)
	l.host.free[l.p("mergerfs/slow/disk2")] = 1<<39 - 4096
	l.write(fast+"show/1", big)
	l.write(fast+"show/2", big)
	if s := l.move(nil); s.Moved != 2 {
		t.Fatalf("%+v", s)
	}
	l.has("mergerfs/slow/disk3/media/show/1", big)
	l.has("mergerfs/slow/disk3/media/show/2", big)
}

func TestCreatePolicyWithoutRoom(t *testing.T) {
	// The folder's disk is under the pool's minimum free space: msp goes up
	// one folder, ep does not leave the disks that have it.
	l := policyLab(t, "mspmfs", "2G")
	l.write(fast+"a/f", "x")
	if s := l.move(nil); s.Moved != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(disk2+"a/f", "x")

	l = policyLab(t, "epmfs", "2G")
	l.write(fast+"a/f", "x")
	s := l.move(nil)
	if s.Moved != 0 || len(s.NoSpace) != 1 || !strings.Contains(s.NoSpace[0].Reason, "epmfs") || !strings.Contains(s.NoSpace[0].Reason, "2048 MiB") {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"a/f", "x")
}

// The disk fills up between the plan and the copy.
func TestMinFreeIsAskedAgainBeforeTheCopy(t *testing.T) {
	l := policyLab(t, "mfs", "2G")
	l.write(fast+"f", "x")
	s := l.move(func(step string) error {
		if step == "journal" {
			l.host.free[l.p("mergerfs/slow/disk3")] = 1 << 30
		}
		return nil
	})
	if s.Moved != 0 || len(s.NoSpace) != 1 {
		t.Fatalf("%+v", s)
	}
	l.has(fast+"f", "x")
	l.gone("mergerfs/slow/disk3/media/f")
	l.noLeftovers()
}

func TestMinFreeThatCannotBeReadStops(t *testing.T) {
	for _, value := range []string{`"plenty"`, `true`, `{"size":"20G"}`, `["20G"]`} {
		t.Run(value, func(t *testing.T) {
			l := policyLab(t, "mfs", "")
			l.write("pools.json", `[{"name":"fast","type":"xfs"},{"name":"slow","type":"mergerfs",
			 "data_devices":[{"slot":1},{"slot":2},{"slot":3}],"config":{"minfreespace":`+value+`}}]`)
			l.write(fast+"f", "x")
			l.refused("minfreespace")
		})
	}
}
