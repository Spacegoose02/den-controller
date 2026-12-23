#!/bin/sh
# Takes back a change to OPNsense's settings unless somebody confirms it in time.
# It runs on the firewall, so it works when a change has cut everybody off.
#
#   undo.sh start <seconds>   save the settings and start the timer
#   undo.sh keep <id>         stop the timer, the change stays
#   undo.sh undo <id>         take the change back now
#   undo.sh status
#   undo.sh boot              take back a change that was open when the firewall went down

DIR=${DEN_UNDO_DIR:-/conf/den-undo}
CONFIG=${DEN_UNDO_CONFIG:-/conf/config.xml}
RELOAD=${DEN_UNDO_RELOAD:-/usr/local/etc/rc.reload_all}
REBOOT=${DEN_UNDO_REBOOT:-/usr/local/etc/rc.reboot}
FAILED=${DEN_UNDO_FAILED:-/tmp/rules.debug.error} # OPNsense leaves this when the firewall refused its rules
BOOTING=${DEN_UNDO_BOOTING:-/var/run/booting}
PENDING=${DEN_UNDO_PENDING:-/var/lib/php/tmp/interfaces.todo} # interface changes that wait for Apply in OPNsense
HERE=$(cd "$(dirname "$0")" && pwd)
SAVED=$DIR/config.xml
OPEN=$DIR/open     # the id of the change that is open; its presence means "take it back"
LEFT=$DIR/left     # seconds left
PID=$DIR/pid
LAST=$DIR/last     # what happened to the last change

umask 077

reply() { printf '{%s}\n' "$1"; exit 0; }
fail() { reply "\"status\":\"failed\",\"message\":\"$1\""; }
log() { logger -t den-undo "$1" 2>/dev/null || true; }
sum() { sha256 -q "$1" 2>/dev/null || sha256sum "$1" | cut -d' ' -f1; }
# flush waits until files are on the disk. FreeBSD's sync(8) only asks for that,
# and a power cut within the next half minute would lose them.
flush() { if [ "$(uname)" = Linux ]; then sync "$@"; else fsync "$@"; fi; } # Linux is only for the tests
put() { printf '%s\n' "$2" > "$1.new" && mv -f "$1.new" "$1"; }
store() { printf '%s\n' "$2" > "$1.new" && flush "$1.new" && mv -f "$1.new" "$1" && flush "$1" "$DIR"; }
# An empty "open" means that none is open, even if its removal gets lost.
finish() { store "$LAST" "$1 $2 $(date +%s)"; store "$OPEN" ""; rm -f "$OPEN" "$LEFT" "$PID"; }

# booting tells whether the firewall is still starting up. OPNsense holds a lock
# on this file until then, and its commands do nothing while they report success.
booting() { [ -e "$BOOTING" ] && ! flock -n -s "$BOOTING" true; }

# take is atomic, so that keep and the timer can't both win.
take() { mkdir "$DIR/closing" 2>/dev/null; }

valid() { [ -s "$1" ] && php -r 'exit(@simplexml_load_file($argv[1])?->getName() === "opnsense" ? 0 : 1);' "$1"; }
intact() { [ -s "$SAVED" ] && [ "$(sum "$SAVED")" = "$(cat "$SAVED.sum" 2>/dev/null)" ]; }

restore() { # id result
	if ! intact; then
		log "The saved settings are damaged, so change $1 can't be taken back"
		finish "$1" damaged
		return 1
	fi
	log "Taking back change $1"
	for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
		booting || break
		sleep 5
	done
	timeout 90 php "$HERE/network.php" "$SAVED" >"$DIR/network.log" 2>&1 || log "Interfaces may need a restart after change $1"
	rm -f "$PENDING"
	# OPNsense's own way keeps its history and tells its services. A plain copy
	# is for settings so broken that OPNsense can't load them.
	php "$HERE/restore.php" "$SAVED" >/dev/null 2>&1 || cp "$SAVED" "$CONFIG"
	flush "$CONFIG"
	if ! "$RELOAD" >"$DIR/reload.log" 2>&1 && sleep 5 && ! "$RELOAD" >>"$DIR/reload.log" 2>&1; then
		# The old settings are in place but not in use. A restart uses them, and
		# "boot" puts them back once more, because the change still counts as open.
		log "Reloading failed, so the firewall restarts to take back change $1"
		"$REBOOT"
		return 1
	fi
	# OPNsense remembers its list of devices for a minute, and refuses to change a VLAN that isn't on it.
	timeout 20 configctl -f interface list assign-opts >/dev/null 2>&1
	finish "$1" "$2"
	log "Change $1 is taken back"
}

mkdir -p "$DIR" || fail "The firewall can't write to $DIR"
now=$(cat "$OPEN" 2>/dev/null)

case "$1" in
start)
	case "$2" in ''|*[!0-9]*) fail "Give the time in seconds" ;; esac
	[ "$2" -ge 30 ] && [ "$2" -le 600 ] || fail "The time must be 30 to 600 seconds"
	mkdir "$DIR/starting" 2>/dev/null || fail "Another change is just starting"
	trap 'rmdir "$DIR/starting"' EXIT
	! booting || fail "The firewall is still starting up, so try again in a minute"
	[ -z "$(cat "$OPEN" 2>/dev/null)" ] || fail "Another change is still open"
	# Taking back the change would drop these.
	[ ! -s "$PENDING" ] || fail "Interface changes are waiting in OPNsense: press Apply there first"
	valid "$CONFIG" || fail "The firewall's settings can't be read"
	rm -rf "$DIR/closing"
	cp "$CONFIG" "$SAVED" && cmp -s "$CONFIG" "$SAVED" && flush "$SAVED" && store "$SAVED.sum" "$(sum "$SAVED")" || fail "The settings couldn't be saved"
	valid "$SAVED" && intact || fail "The settings couldn't be saved"
	id=$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')
	rm -f "$PID"
	# From here on, a power cut takes the change back.
	put "$LEFT" "$2" && store "$OPEN" "$id" || { store "$OPEN" ""; fail "The settings couldn't be saved"; }
	daemon -f "$HERE/undo.sh" wait "$id" "$2"
	# No timer, no change.
	for _ in 1 2 3 4 5; do
		p=$(cat "$PID" 2>/dev/null) && kill -0 "$p" 2>/dev/null && reply "\"status\":\"started\",\"id\":\"$id\",\"seconds\":$2"
		sleep 1
	done
	store "$OPEN" ""
	fail "The timer didn't start"
	;;
wait) # id seconds
	put "$PID" $$
	n=$3
	while [ "$n" -gt 0 ]; do
		sleep 1
		n=$((n - 1))
		[ "$(cat "$OPEN" 2>/dev/null)" = "$2" ] || exit 0
		put "$LEFT" "$n"
	done
	take || exit 0
	restore "$2" expired
	;;
keep)
	[ -n "$now" ] && [ "$now" = "$2" ] || fail "This change is no longer open"
	take || fail "Too late: the change is being taken back"
	flush "$CONFIG"
	finish "$now" kept
	log "Change $now stays"
	reply '"status":"kept"'
	;;
undo)
	[ -n "$now" ] && [ "$now" = "$2" ] || fail "This change is no longer open"
	take || fail "The change is already being taken back"
	daemon -f "$HERE/undo.sh" restore "$now"
	reply '"status":"undoing"'
	;;
restore)
	[ -n "$now" ] && [ "$now" = "$2" ] && restore "$now" undone
	;;
boot)
	# Nothing has read the settings yet, and OPNsense's tools aren't ready.
	rm -rf "$DIR/starting" "$DIR/closing" "$LEFT" "$PID"
	[ -n "$now" ] || exit 0
	rm -f "$PENDING"
	if intact; then cp "$SAVED" "$CONFIG" && flush "$CONFIG" && finish "$now" restarted; else finish "$now" damaged; fi
	;;
status)
	open=false
	[ -n "$now" ] && open=true
	ready=false
	valid "$CONFIG" && [ -x "$RELOAD" ] && [ -f "$HERE/restore.php" ] && ready=true
	loaded=true
	[ ! -e "$FAILED" ] || loaded=false
	pending=false
	[ ! -s "$PENDING" ] || pending=true
	system=$(opnsense-version -v 2>/dev/null | tr -cd '0-9A-Za-z._-')
	# After a power cut, files that weren't flushed can be empty.
	left=$(cat "$LEFT" 2>/dev/null)
	case "$left" in ''|*[!0-9]*) left=0 ;; esac
	set -- $(cat "$LAST" 2>/dev/null)
	case "$3" in ''|*[!0-9]*) set -- "" "" 0 ;; esac
	reply "\"status\":\"ok\",\"version\":3,\"system\":\"$system\",\"pending\":$pending,\"ready\":$ready,\"loaded\":$loaded,\"open\":$open,\"id\":\"$now\",\"left\":$left,\"last\":{\"id\":\"$1\",\"result\":\"$2\",\"at\":$3}"
	;;
*) fail "Unknown command" ;;
esac
