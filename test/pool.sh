#!/bin/bash
# Runs inside the container of test-pool.sh: the built program against a real
# mergerfs pool of three disks (tmpfs) of different sizes, one nearly full, with
# the paths MOS uses. Nothing of the host is touched.
set -u
[ -f /.dockerenv ] || { echo "run this in a container: ./test-pool.sh" >&2; exit 2; }
M=/usr/bin/plugins/mos-mover F=/mnt/fast/media P=/mnt/slow B=/var/mergerfs/slow C=/boot/optional/plugins/mover
pass=0 fail=0
ok() { pass=$((pass + 1)); echo "PASS $*"; }
ko() { fail=$((fail + 1)); echo "FAIL $*"; }
is() { if [ -n "$2" ] && [ "$2" = "$3" ]; then ok "$1 ($2)"; else ko "$1: got '$2', want '$3'"; fi; }

down() {
	for d in $P /mnt/fast $B/disk1 $B/disk2 $B/disk3; do
		if mountpoint -q $d; then umount -l $d; fi
	done
}
# up POLICY: fresh disks. disk1 100 MB with media/a, disk2 300 MB (100 used) with
# media, disk3 200 MB with 10 MB left, under the pool's minfreespace of 20 MB.
up() {
	down
	mkdir -p $P /mnt/fast $B/disk1 $B/disk2 $B/disk3 /boot/config $C
	mount -t tmpfs -o size=900m tmpfs /mnt/fast
	mount -t tmpfs -o size=100m tmpfs $B/disk1
	mount -t tmpfs -o size=300m tmpfs $B/disk2
	mount -t tmpfs -o size=200m tmpfs $B/disk3
	mkdir -p $B/disk1/media/a $B/disk2/media $F
	head -c 5M /dev/zero >$B/disk1/used
	head -c 100M /dev/zero >$B/disk2/used
	head -c 190M /dev/zero >$B/disk3/used
	mergerfs -o "defaults,allow_other,use_ino,cache.files=off,dropcacheonclose=true,category.create=$1,category.search=ff,minfreespace=20M" \
		$B/disk1:$B/disk2:$B/disk3 $P
	for _ in $(seq 50); do mountpoint -q $P && break; sleep 0.1; done
	mountpoint -q $P || { ko "mergerfs does not mount"; exit 1; }
	jq -n --arg p "$1" '[{name:"fast",type:"xfs"},{name:"slow",type:"mergerfs",data_devices:[{slot:1},{slot:2},{slot:3}],
		parity_devices:[],config:{policies:{create:$p,search:"ff"},minfreespace:"20M"}}]' >/boot/config/pools.json
	settings '{}'
}
settings() { jq -n --argjson more "$1" '{moves:[{from:"fast",to:"slow",folder:"media"}],keep_free_gib:0} + $more' >$C/settings.json; }
run() {
	timeout 120 $M plan --brief >/tmp/plan.json && timeout 300 $M run >/tmp/run.json 2>/tmp/run.err
}
# where FILE: the disks of the pool that have media/FILE
where() {
	local d
	for d in disk1 disk2 disk3; do
		if [ -e "$B/$d/media/$1" ] || [ -L "$B/$d/media/$1" ]; then printf '%s ' $d; fi
	done
}

echo "== the disk chosen, against what mergerfs itself chooses"
mergerfs --version | head -n 1
for policy in mspmfs epmfs mfs ff lfs lus all epall; do
	for file in a/f f new/f; do
		up $policy
		mkdir -p "$(dirname $P/media/$file)" && echo x >$P/media/$file
		want=$(where $file)
		up $policy
		mkdir -p "$(dirname $F/$file)" && echo x >$F/$file
		run || ko "$policy $file: $(cat /tmp/run.err)"
		is "$policy media/$file goes where mergerfs would put it" "$(where $file)" "$want"
	done
done

# describe ROOT: one line for each thing below ROOT: type, mode, owner, time,
# link target, content, attributes and ACL
describe() {
	(cd "$1" && find . -mindepth 1 -print0 | sort -z | while IFS= read -r -d '' p; do
		printf '%s|%s' "$p" "$(stat -c '%F|%a|%u:%g|%y' "$p")"
		if [ -L "$p" ]; then printf '|%s' "$(readlink "$p")"; fi
		if [ -f "$p" ] && [ ! -L "$p" ]; then printf '|%s|%s' "$(stat -c %s "$p")" "$(sha256sum <"$p")"; fi
		if [ ! -L "$p" ]; then printf '|%s|%s' "$(getfattr -d -m '^(user|trusted)\.' -- "$p" 2>&1 | grep '=' | sort | tr '\n' ' ')" "$(getfacl -cpE "$p" | tr '\n' ' ')"; fi
		echo
	done)
}

echo "== one run over a mixed folder"
up mspmfs
mkdir -p $F/a $F/show/season $F/empty $F/links/one $F/links/two
head -c 30M /dev/urandom >$F/a/big
head -c 1M /dev/urandom >$F/show/season/e1
head -c 1M /dev/urandom >$F/show/season/e2
echo rights >$F/show/rights
chown 1234:2345 $F/show/rights $F/show
chmod 2750 $F/show
chmod 4640 $F/show/rights
setfattr -n user.note -v kept $F/show/rights
setfattr -n user.folder -v kept $F/show
setfacl -m u:4321:rw,g:5432:r $F/show/rights
setfacl -d -m u:4321:rwx $F/show
touch -d '2019-02-03 04:05:06.123456789 UTC' $F/show/rights
touch -d '2018-01-01 00:00:00 UTC' $F/show
truncate -s 40M $F/sparse
ln -s show/rights $F/link
head -c 2M /dev/urandom >$F/links/one/file
ln $F/links/one/file $F/links/one/again
ln $F/links/one/file $F/links/two/other
echo mine >$F/a/differs
echo theirs >$B/disk2/media/a-differs
mkdir -p $B/disk2/media/a && echo theirs >$B/disk2/media/a/differs
echo open >$F/open
sleep 600 9<$F/open &
holder=$!
head -c 250M /dev/urandom >$F/toobig
describe $F >/tmp/before
theirs=$(sha256sum <$B/disk2/media/a/differs)
run || ko "the run failed: $(cat /tmp/run.err /tmp/run.json)"
is "nothing failed" "$(jq '.failed | length' /tmp/run.json)" 0
# every entry of before is, unchanged, on exactly one side
for d in /tmp/s1 /tmp/s2 /tmp/s3 /tmp/s4; do : >$d; done
describe $F >/tmp/s4
i=1
for d in disk1 disk2 disk3; do
	describe $B/$d/media >/tmp/s$i
	i=$((i + 1))
done
lost=0 doubled=0 changed=0
while IFS= read -r line; do
	name=${line%%|*}
	case $line in *'|directory|'*) continue ;; esac
	n=0 same=0
	for d in /tmp/s1 /tmp/s2 /tmp/s3 /tmp/s4; do
		got=$(awk -F'|' -v n="$name" '$1 == n' $d)
		[ -n "$got" ] || continue
		n=$((n + 1))
		[ "$got" = "$line" ] && same=1
	done
	[ $n -gt 0 ] || { lost=$((lost + 1)); echo "  lost: $name"; }
	[ $same = 1 ] || { changed=$((changed + 1)); echo "  changed: $line"; }
	if [ $n -gt 1 ] && [ "$name" != ./a/differs ]; then doubled=$((doubled + 1)); echo "  twice: $name"; fi
done </tmp/before
is "entries checked" "$(grep -vc '|directory|' /tmp/before)" "$(find $F $B/disk*/media -mindepth 1 ! -type d ! -path '*/a-differs' | sed 's,.*/media/,,' | sort -u | wc -l)"
is "nothing lost" $lost 0
is "nothing there twice" $doubled 0
is "owner, mode, times, content, attributes and ACL kept" $changed 0
is "moved folder keeps owner, mode, time and attributes" "$(awk -F'|' '$1 == "./show"' /tmp/s1 /tmp/s2)" "$(awk -F'|' '$1 == "./show"' /tmp/before)"
is "the empty folder moved" "$(where empty | wc -w)" 1
is "the sparse file stays sparse" "$([ "$(du -k $B/disk*/media/sparse | cut -f1)" -lt 100 ] && echo yes)" yes
is "nothing went to the nearly full disk" "$(find $B/disk3 -type f | wc -l)" 1
is "the differing file is left on the fast side" "$(cat $F/a/differs)" mine
is "and the other one as it was" "$(sha256sum <$B/disk2/media/a/differs)" "$theirs"
is "and it is reported" "$(jq -r '.conflicts[].path' /tmp/run.json)" $F/a/differs
is "the open file stays" "$(cat $F/open) $(where open | wc -w)" "open 0"
is "and it is reported" "$(jq -r '[.skipped[].path] | index("'$F'/open") != null' /tmp/run.json)" true
is "the file without room stays, reported" "$(jq -r '.no_space[].path' /tmp/run.json)" $F/toobig
disk=$(where links/one/file)
is "the three names are on one disk" "$(echo "$disk" | wc -w) $(where links/one/again) $(where links/two/other)" "1 $disk $disk"
is "and are one file" "$(stat -c '%i %h' $B/${disk% }/media/links/one/file $B/${disk% }/media/links/one/again $B/${disk% }/media/links/two/other | sort -u | awk '{print NR, $2}')" "1 3"
is "seen as one file through the pool" "$(stat -c %i $P/media/links/one/file $P/media/links/one/again $P/media/links/two/other | sort -u | wc -l)" 1
is "no work files are left" "$(find /mnt/fast $B -name '.mos-m*' | wc -l)" 0
kill $holder
wait $holder
run || ko "the second run failed"
is "the closed file moves at the next run" "$(where open | wc -w)" 1

echo "== kill -9 in the middle"
whole() { # every file has its whole content under its name on a side
	local f sum bad=0 d found
	while read -r sum f; do
		found=0
		for d in /mnt/fast/media $B/disk1/media $B/disk2/media $B/disk3/media; do
			if [ -f "$d/$f" ]; then
				if [ "$(sha256sum <"$d/$f" | cut -d' ' -f1)" = "$sum" ]; then found=1; else
					bad=$((bad + 1))
					echo "  not whole: $d/$f"
				fi
			fi
		done
		[ $found = 1 ] || {
			bad=$((bad + 1))
			echo "  lost: $f"
		}
	done </tmp/sums
	echo $bad
}
killed=0
for after in 1 2 3 4; do
	up mfs
	mkdir -p $F/k
	for i in 1 2 3 4 5 6; do head -c 30M /dev/urandom >$F/k/$i; done
	ln $F/k/1 $F/k/1b
	ln $F/k/6 $F/k/6b
	(cd $F && find k -type f -print0 | sort -z | xargs -0 sha256sum) >/tmp/sums
	timeout 120 $M plan --brief >/tmp/plan.json
	$M run >/tmp/run.json 2>/tmp/run.err &
	run_pid=$!
	# wait for the copy number "after" to be under way, then kill
	end=$((SECONDS + 60))
	while [ $SECONDS -lt $end ]; do
		[ "$(find $B -name '.mos-mv~*' -type f -size +1M | wc -l)" -ge $after ] && break
		kill -0 $run_pid 2>/tmp/kill.log || break
	done
	if kill -9 $run_pid 2>/tmp/kill.log; then killed=$((killed + 1)); fi
	wait $run_pid
	echo "  kill at copy $after: $(find $B -name '.mos-mv~*' -type f | wc -l) work files, $(find $F -type f | wc -l) of 8 names still on the fast side"
	is "kill $after: every file whole on a side" "$(whole)" 0
	run || ko "kill $after: the next run failed: $(cat /tmp/run.err /tmp/run.json)"
	is "kill $after: after the next run every file is whole" "$(whole)" 0
	is "kill $after: and on the pool only" "$(find $F -type f | wc -l) $(find $B -path '*/media/k/*' -type f | wc -l)" "0 8"
	is "kill $after: hard links are one file" "$(stat -c %i $P/media/k/1 $P/media/k/1b $P/media/k/6 $P/media/k/6b | uniq | wc -l)" 2
	is "kill $after: no work files are left" "$(find /mnt/fast $B -name '.mos-m*' | wc -l)" 0
done
# more files than one batch holds: killed when the first sources are gone, with
# the rest still waiting
up mfs
mkdir -p $F/k
head -c 100K /dev/urandom >/tmp/seed
for i in $(seq 1000 2199); do { echo $i; cat /tmp/seed; } >$F/k/$i; done
(cd $F && find k -type f -print0 | sort -z | xargs -0 sha256sum) >/tmp/sums
timeout 120 $M plan --brief >/tmp/plan.json
$M run >/tmp/run.json 2>/tmp/run.err &
run_pid=$!
end=$((SECONDS + 60))
while [ $SECONDS -lt $end ]; do
	[ -e $F/k/1000 ] || break
	kill -0 $run_pid 2>/tmp/kill.log || break
done
kill -9 $run_pid 2>/tmp/kill.log
hit=$?
wait $run_pid
is "the run between batches was still going and died of the kill" "$hit $?" "0 137"
left=$(find $F -type f -name '[0-9]*' ! -name '.*' | wc -l)
echo "  kill after the first batch: $left of 1200 files still on the fast side"
is "killed between batches" "$([ "$left" -gt 0 ] && [ "$left" -lt 1200 ] && echo yes || echo "$left left")" yes
is "every file whole on a side" "$(whole)" 0
run || ko "the next run failed: $(cat /tmp/run.err)"
is "after the next run every file is whole" "$(whole)" 0
is "and on the pool only, once" "$(find $F -type f | wc -l) $(find $B -path '*/media/k/*' -type f | wc -l)" "0 1200"
is "no work files are left" "$(find /mnt/fast $B -name '.mos-m*' | wc -l)" 0

is "the runs really were killed" "$([ $killed -ge 2 ] && echo yes || echo "only $killed")" yes

echo "== a command after the run"
up mspmfs
printf '#!/bin/sh\nls /mnt/slow/media >/tmp/seen\necho synced\n' >/tmp/hook
chmod 755 /tmp/hook
settings '{"after_run":{"enabled":true,"command":"/tmp/hook"}}'
chmod 644 $C/settings.json
echo x >$F/f
run || ko "the run with a command failed: $(cat /tmp/run.err)"
is "the command ran with the file already on the pool" "$(grep -x f /tmp/seen)" f
is "its result is in the status" "$($M status | jq -c '.summary.after_run | [.code, .output]')" '[0,"synced\n"]'
rm /tmp/seen
run || ko "the empty run failed"
is "not after a run that moved nothing" "$([ -e /tmp/seen ] && echo ran || echo not)" not
down
echo "$pass PASS, $fail FAIL"
[ $fail = 0 ]
