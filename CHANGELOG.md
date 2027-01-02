# Changelog

## Unreleased

- A run that was killed or lost power while it moved a file whose name is not UTF-8 could not be finished or undone, although the report said it was: a half copy stayed on the target. Names are now recorded byte for byte. A record left by an earlier version with such a name stops the run, which says where to look.
- A file that already had the temporary name a run was about to use was removed. Now it stays, the file to be moved stays too, and the report says so.

## 2027.102.2

- The page showed too low numbers for a run that had ended the moment the page asked for it. It reads the result again once the run is over.

## 2027.102.1

- Before a source is removed, the whole file is read from its first byte to its last and compared with the whole copy. Until now only the parts that the file system reported as holding data were compared: a part it wrongly reported as empty was neither copied nor noticed. Copies of sparse files stay sparse. A run of files with large empty parts takes longer.
- Two moves that would put the same name on one pool are no longer both carried out, as the pool would show only one of the two files: the second stays and is listed with the conflicts.

## 2027.101.1

- Your settings stay when the plugin is installed over itself: the package no longer brings a settings file, the defaults are in the program.
- The package takes its homepage, author and support link from the hub entry.

## 2026.1231.3

- On a pool of several disks each file now goes to the disk that the pool's create policy would choose, ex. with `mspmfs` (MOS's default) to a disk that already has its folder, and no longer simply to the disk with most free space. The pool's minimum free space counts too.
- A command can be run after a run, ex. a SnapRAID sync. Off by default, with a time limit, started without a shell; its end code and last lines are on the page.
- A file with several names (hard links) is no longer left split over two disks when a program opens or replaces one of them while the names are being removed, or has it open at the run after a power cut: the removed names come back and all stay.
- Where a file with several names stays, the report lists the names it has in the folder (five at most, then how many more).
- The settings are laid out one a line, name left and field right.

## 2026.1231.2

- Words in tinted boxes are written in the text colour, so that they can be read in the light theme too (orange on light orange was 2.1:1). The tint and the icon keep the colour.
- The Plugins page shows the plugin's picture, the one the hub shows, instead of a one-colour symbol.

## 0.1.1

- Unfinished work of another mover of the same kind, ex. a folder `.array-mover` and files starting with `.array-mv~`, is now left where it is, so that that mover still finds it.
- Help buttons: the explanation now shows when the button is reached with the keyboard; Tab goes on and Escape closes it.
- Help buttons on touch screens: a tap elsewhere now closes the explanation also in WebKit, the engine of Safari.
- Help buttons: a mouse on a touch screen now gets the explanation when it moves over the button.

## 0.1.0

- First version.
