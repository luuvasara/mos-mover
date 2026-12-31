<img src="images/mover.png" alt="Mover icon" width="96" align="right">

# mos-mover

A plugin for [MOS](https://docs.mos-official.net/), the Modular Operating System for servers and homelabs. It is a mover for a NAS (network-attached storage): it moves folders from one storage pool to another, ex. from a fast SSD cache pool to a slower pool of hard disks, by schedule or by hand.

## Install

Open Settings, System Configuration, MOS Hub Settings and add [mos-templates](https://github.com/luuvasara/mos-templates), the list of our plugins and app templates: `https://github.com/luuvasara/mos-templates`. Then install "Mover" from the hub. Nothing moves until you add a move.

To build the package yourself: `./build.sh` (needs git and Docker) writes `dist/mover-*.deb`. `./test.sh` runs the tests.

## Use

1. Open the plugin page and add a move: source pool, target pool, folder. Folder `media` from pool `fast` to pool `slow` moves `/mnt/fast/media/...` to `/mnt/slow/media/...`.
2. Press "Save and show the plan". It lists what would move and changes no file on your pools.
3. Press "Move now", or switch "Run on a schedule" on (default off, then every night at 03:40).

Each move can keep newer files, start only above a fill level, stop at a lower one (oldest files go first) and leave out paths. The page explains each field and its default.

A program that should find a file before and after the move needs one path for both places, ex. a MOS virtual pool over `/mnt/fast/media` and `/mnt/slow/media`. The move itself still names the two real pools.

To run a script of your own before a move, ex. one that stops the program writing to the folder, leave "Run on a schedule" off and add a job on MOS's cron page that runs your script and then `/usr/bin/plugins/mos-mover run --notify`; [mos-userscripts](https://github.com/luuvasara/mos-userscripts) brings scripts over from Unraid's User Scripts.

From a terminal: `mos-mover plan`, `run`, `start`, `stop`, `status`, `pools`.
`mos-mover run` exits 1 when a file failed to move; conflicts, open files and a full target exit 0.

## What it does to your files

- A source is removed only after its copy is on disk, was read back, has the same checksum and has its name.
- A file that is already on the target is never overwritten, identical or not: both stay and are listed.
- A file that a program has open is skipped. A file opened or changed while it is being moved stays, and its copy is removed. A copy that somebody wrote to under its new name is kept, so both stay.
- After a power cut or a killed run, the next run first finishes or undoes what was started. A half-made copy never has the file's name.
- Kept: owner, group, mode, access and modification time, extended attributes including ACLs, hard links inside the folder, sparse files, symbolic links, empty folders.
- Skipped, with the reason shown: files that gained a name or grew since the run looked at them, files with a hard link outside the folder, sockets and device files, other file systems mounted inside the folder.
- Work files of another mover of the same kind (names like `.array-mover` and `.array-mv~...`) are left where they are: that mover looks for them there.
- Folders that a move empties are removed; the folder of the move stays.
- A folder that was replaced by a link is not gone through: the files in it stay and are listed as failed.
- The record of an unfinished run is acted on only if it is owned by root, writable by nobody else and names files on your pools. Otherwise the run stops, says which file and why, and leaves it.
- A run refuses until the plan of the saved moves has been shown once, while a pool of a move is not mounted, and while another run is going on.

## Limits

- A change made to a source in the instant between the last check and its removal is lost. A second hard link made to a file during a run can become a separate file.
- On a file system without file leases, a program that opens a file while it is being moved is not noticed.
- A program that writes to a file without keeping it open, such as an NFS client, may not be seen as using it. Set "Leave files changed in the last (hours)" for such a folder.
- On a file system without owners (exFAT, NTFS) the mount options decide who may write. If others than root can write the mover's own folder, nothing moves from that pool.
- On a mergerfs pool with SnapRAID parity, sync SnapRAID after a run: until then a failed disk may not be rebuilt in full.
- File flags set with `chattr`, attributes of symbolic links and creation times are not copied.
- Do not use it on the folders of Docker, LXC or virtual machines: it does not stop them.
- It moves folders inside pools: no virtual pools, no whole disk or pool. ZFS pools are untested.
- "Move now" and scheduled runs look again as they start, so files that became ready since the shown plan move too.
- The page waits at most 60 seconds for a plan. For a very large folder run `mos-mover plan --brief` in a terminal: that plan counts for scheduled runs and `mos-mover start`, while "Move now" needs a plan shown on the page.

## Uninstall

Removing the plugin in MOS removes its settings and its cron job, and asks a run that is going on to stop. Moved files stay where they are. After a power cut or a killed run, let one more run finish before you remove the plugin: only a run cleans up what was started.

## Tested

On MOS 0.6.4 (amd64) in a virtual machine, from a single-disk pool to a mergerfs pool of one disk: install of the package, plan and run through the calls the page makes, a scheduled run, a killed run, Stop, an unmounted target pool, a restart and uninstall. Not yet tried: arm64, ZFS and NonRAID pools, mergerfs pools of several disks, the buttons of the page in a browser.

GPL-2.0, see `LICENSE`.
