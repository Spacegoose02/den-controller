#!/bin/sh
# Den Controller's update script. Its SSH key can run this and nothing else.
# It installs the updates that this server already trusts, or restarts it.
PATH=/usr/sbin:/usr/bin:/sbin:/bin
LC_ALL=C DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none NEEDRESTART_MODE=l
export PATH LC_ALL DEBIAN_FRONTEND APT_LISTCHANGES_FRONTEND NEEDRESTART_MODE
DIR=/var/lib/den-update
RUN=/run/den-update.sh
UNIT=den-update

busy() { systemctl is-active --quiet $UNIT.service; }

value() { [ -f "$DIR/state" ] && sed -n "s/^$1=//p" "$DIR/state" | tail -n 1; }

apt() { apt-get -q -o DPkg::Lock::Timeout=300 "$@"; }

# One line for each update: package|installed|new|1 for a security fix.
plan() {
	apt -s dist-upgrade | awk '
		/^Remv / { print "remove=" $2 }
		/^Inst / {
			from = ""; i = 3
			if ($3 ~ /^\[/) { from = substr($3, 2, length($3) - 2); i = 4 }
			print "pkg=" $2 "|" from "|" substr($i, 2) "|" (from != "" && $0 ~ /-[Ss]ecurity/ ? 1 : 0)
		}'
}

# The newest installed kernel, unless Proxmox was told to stay on another one.
kernel() {
	now=$(uname -r)
	pin=$(cat /etc/kernel/proxmox-boot-pin 2>/dev/null)
	[ -n "$pin" ] && [ "$pin" = "$now" ] && return 1
	new=$(ls /boot/vmlinuz-* 2>/dev/null | sed 's|.*/vmlinuz-||' | sort -V | tail -n 1)
	[ -e /run/reboot-required ] || { [ -n "$new" ] && [ "$new" != "$now" ]; }
}

free() { df -Pk "$1" 2>/dev/null | awk 'NR == 2 { print $4 }'; }

status() {
	state=$(value state)
	if busy; then state=running; elif [ "$state" = running ]; then
		state=failed; lost=1
	fi
	echo "boot=$(cat /proc/sys/kernel/random/boot_id)"
	echo "state=${state:-idle}"
	echo "id=$(value id)"
	echo "count=$(value count)"
	if [ "$lost" = 1 ]; then echo "message=it was cut off before it finished"; else echo "message=$(value message)"; fi
	kernel && echo "restart=1"
	[ -n "$(ls /var/lib/ceph/osd 2>/dev/null)" ] && echo "ceph=1"
	[ -f "$DIR/log" ] && tail -c 6000 "$DIR/log" | tr -d '\r' | sed 's/^/log=/'
}

finish() {
	printf 'id=%s\nstate=%s\ncount=%s\nmessage=%s\n' "$id" "$1" "$count" "$2" >"$DIR/state.new"
	mv "$DIR/state.new" "$DIR/state"
	exit
}

work() {
	mode=$1 id=$2 count=0
	umask 077
	exec >"$DIR/log" 2>&1 </dev/null
	[ -z "$(dpkg --audit)" ] || finish failed "an earlier installation is unfinished. Run dpkg --configure -a on the server"
	apt -o APT::Update::Error-Mode=any update || finish failed "not every package source answered, and a partly known list could break the server. Check its package sources"
	plan >"$DIR/plan" || finish failed "apt couldn't work out the updates"
	gone=$(sed -n 's/^remove=//p' "$DIR/plan" | head -n 5 | tr '\n' ' ')
	[ -z "$gone" ] || [ "$mode" = security ] || finish failed "it would remove ${gone% }. Do this one by hand"
	[ "$(free /var/cache/apt)" -ge 2000000 ] && [ "$(free /usr)" -ge 2000000 ] || finish failed "less than 2 GB is free"
	[ "$(free /boot)" -ge 200000 ] || finish failed "less than 200 MB is free on /boot. Remove old kernels first"
	if [ "$mode" = security ]; then
		list=$(sed -n 's/^pkg=\([^|]*\)|.*|1$/\1/p' "$DIR/plan")
	else
		list=$(sed -n 's/^pkg=\([^|]*\)|.*/\1/p' "$DIR/plan")
	fi
	[ -n "$list" ] || finish done "nothing to install"
	count=$(echo "$list" | wc -l)
	# A changed settings file stays as the owner left it.
	set -- -y --no-remove -o Dpkg::Use-Pty=0 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold
	if [ "$mode" = security ]; then
		apt-mark showauto | sort >"$DIR/auto"
		apt "$@" --only-upgrade install $list
		ok=$?
		# Naming a package marks it as wanted by hand. Undo that.
		back=$(apt-mark showmanual | sort | comm -12 - "$DIR/auto")
		[ -z "$back" ] || apt-mark auto $back >/dev/null
	else
		apt "$@" dist-upgrade
		ok=$?
	fi
	[ $ok = 0 ] || finish failed "apt stopped with an error. Look at the end of its log"
	[ -z "$(dpkg --audit)" ] || finish failed "a package isn't fully set up. Run dpkg --configure -a on the server"
	apt clean
	finish done "installed"
}

begin() {
	mode=$1 id=$2
	case $id in '' | *[!0-9]*) echo "error=bad request"; return ;; esac
	if busy; then echo "error=an update is already running"; return; fi
	mkdir -p "$DIR" && chmod 700 "$DIR" && cat "$0" >"$RUN" && chmod 700 "$RUN" || { echo "error=the disk can't be written to"; return; }
	printf 'id=%s\nstate=running\n' "$id" >"$DIR/state"
	: >"$DIR/log"
	# On its own, so that it goes on when this connection or the controller stops.
	if systemd-run --quiet --collect --unit=$UNIT /bin/sh $RUN work "$mode" "$id"; then echo "started=$id"; else
		printf 'id=%s\nstate=failed\nmessage=systemd could not start it\n' "$id" >"$DIR/state"
		echo "error=systemd couldn't start it"
	fi
}

restart() {
	if busy || pgrep -x 'apt|apt-get|dpkg' >/dev/null; then echo "error=packages are being installed"; return; fi
	if systemd-run --quiet --collect --on-active=2 systemctl reboot; then echo "restarting=1"; else echo "error=systemd couldn't restart it"; fi
}

main() {
	if [ "$1" = work ]; then work "$2" "$3"; fi
	echo "den-update=1"
	case $SSH_ORIGINAL_COMMAND in
	status) status ;;
	list) status | grep -v '^log='; plan 2>/dev/null; echo "listed=1" ;;
	nodes) cat /etc/pve/priv/den-update.nodes 2>/dev/null ;;
	"install security "*) begin security "${SSH_ORIGINAL_COMMAND#install security }" ;;
	"install all "*) begin all "${SSH_ORIGINAL_COMMAND#install all }" ;;
	restart) restart ;;
	esac
}

main "$@"
exit
