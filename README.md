<img src="images/mover.png" alt="Mover icon" width="96" align="right">

# mos-mover

A plugin for [MOS](https://docs.mos-official.net/), the Modular Operating System for servers and homelabs. It is a mover for a NAS (network-attached storage): it moves folders from one storage pool to another, ex. from a fast SSD cache pool to a slower pool of hard disks, by schedule or by hand.

## Why this plugin

MOS 0.6.4 has no mover between pools. With a fast SSD pool beside large hard disks, new files land on the SSD and stay there until it is full or you move them by hand. This plugin was made so that the SSD takes the new files and the hard disks keep the old ones, without you doing it.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-1-dark.png">
  <img src="images/screenshot-1.png" alt="Mover page with a plan: the files that would move and where to, one conflict and a file that stays, with the reason">
</picture>

*The plan shows what would move, and why something stays, before anything moves.*

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-2-dark.png">
  <img src="images/screenshot-2.png" alt="Settings of one move: from pool, to pool, folder, age and the fill level that starts it">
</picture>

*A move is one folder from one pool to another, with limits for age and fill level.*

## Install

Open Settings, System Configuration, MOS Hub Settings and add [mos-templates](https://github.com/luuvasara/mos-templates), the list of our plugins and app templates: `https://github.com/luuvasara/mos-templates`. Then install "Mover" from the hub. Nothing moves until you add a move.

To build the package yourself: `./build.sh` (needs git and Docker) writes `dist/mover-*.deb`. `./test.sh` runs the tests.

## Use

1. Open the plugin page and add a move: source pool, target pool, folder. Folder `media` from pool `fast` to pool `slow` moves `/mnt/fast/media/...` to `/mnt/slow/media/...`.
2. Press "Save and show the plan". It lists what would move and changes no file on your pools.
3. Press "Move now", or switch "Run on a schedule" on (default off, then every night at 03:40).

Each move can keep newer files, start only above a fill level, stop at a lower one (oldest files go first) and leave out paths. The page explains each field and its default.

Where the target pool has several disks, a file goes to the disk the pool's create policy would choose: with the `ep...` and `msp...` policies to a disk that already has its folder, otherwise by the policy's rule (`ff` and `all` the first, `lfs` the least free, `lus` the least used, the others the most free; `pfrd` and `rand` are chance in mergerfs, the mover takes the most free). A disk with less free than the pool's minimum free space gets nothing.

"After a run" can start one command when a run moved files, ex. `/usr/local/bin/mos-snapraid slow sync` for a SnapRAID sync of the pool `slow`. It runs as root, is started without a shell (no quotes, pipes or `;`: put such lines into a script and start it with bash, ex. `/bin/bash /boot/optional/scripts/after-mover.sh`; a file on the boot stick cannot be started by itself), has a time limit, and by default does not run after a run with failed files or one that moved nothing; a stopped run never starts it. `mos-snapraid` only starts the sync and returns at once, so its end code says that it started, and a later run is not held back while the sync goes on: give the schedule enough time between runs.

A program that should find a file before and after the move needs one path for both places, ex. a MOS virtual pool over `/mnt/fast/media` and `/mnt/slow/media`. The move itself still names the two real pools.

To run a script of your own before a move, ex. one that stops the program writing to the folder, leave "Run on a schedule" off and add a job on MOS's cron page that runs your script and then `/usr/bin/plugins/mos-mover run --notify`; [mos-userscripts](https://github.com/luuvasara/mos-userscripts) brings scripts over from Unraid's User Scripts.

From a terminal: `mos-mover plan`, `run`, `start`, `stop`, `status`, `pools`.
`mos-mover run` exits 1 when a file failed to move; conflicts, open files and a full target exit 0.

## What it does to your files

- A source is removed only after its copy is on disk, was read back, equals the whole source byte for byte (empty parts of sparse files included) and has its name.
- A file that is already on the target is never overwritten, identical or not: both stay and are listed. The same goes for a name that an earlier move of the same run takes to that pool.
- A file that a program has open is skipped. A file opened or changed while it is being moved stays, and its copy is removed. A copy that somebody wrote to under its new name is kept, so both stay.
- After a power cut or a killed run, the next run first finishes or undoes what was started. A half-made copy never has the file's name. File names that are not UTF-8, ex. from an old NAS, are recorded byte for byte. If an earlier version left a record with such a name, the run stops and says which folder to look in, as that record does not hold the name.
- A file that already has the temporary name a run would use (`.mos-mv~...`) is never overwritten or removed: the file to be moved stays and is listed with the failures.
- A file with several names (hard links) moves only as a whole: all names to one disk, copied once. If one name is outside the folder, excluded, in use, present on the target, or there is no room, all of them stay and the report lists the names in the folder (five at most, then how many more).
- Kept: owner, group, mode, access and modification time, extended attributes including ACLs, hard links inside the folder, sparse files, symbolic links, empty folders.
- Skipped, with the reason shown: files that gained a name or grew since the run looked at them, files with a hard link outside the folder, sockets and device files, other file systems mounted inside the folder.
- Work files of another mover of the same kind (names like `.array-mover` and `.array-mv~...`) are left where they are: that mover looks for them there.
- Folders that a move empties are removed; the folder of the move stays.
- A folder that was replaced by a link is not gone through: the files in it stay and are listed as failed.
- The record of an unfinished run is acted on only if it is owned by root, writable by nobody else and names files on your pools. Otherwise the run stops, says which file and why, and leaves it.
- A run refuses until the plan of the saved moves has been shown once, while a pool of a move is not mounted, and while another run is going on.

## Limits

- If the power fails while the names of a hard-linked file are being removed, and one of those left is written to before the next run, the written one stays on the source pool and the others are on the target.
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

`./test-pool.sh` runs the program in a container against mergerfs 2.42.0 (MOS's package) with three disks in memory: the disk chosen compared with mergerfs's own choice, hard links, killed runs and the command after a run.

On MOS 0.6.4 (amd64) in a virtual machine, version 2026.1231.3 from a btrfs disk to a mergerfs pool of two xfs disks with SnapRAID parity: install and update through MOS, runs started through the calls the page makes, the disk chosen, hard links, a file kept open, the pool's minimum free space, a SnapRAID sync after a run, a command that fails, a scheduled run, a restart and removal. A killed run, Stop and an unmounted target pool were tried there with version 0.1.0 and a pool of one disk. Not yet tried: arm64, ZFS and NonRAID pools, the buttons of the page in a browser on a running MOS.

GPL-2.0, see `LICENSE`.
