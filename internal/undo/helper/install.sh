#!/bin/sh
# Puts the helper in place on the firewall. Run it as root.
#
#   install.sh          install or update
#   install.sh remove   take everything away again
set -e
cd "$(dirname "$0")"
O=/usr/local/opnsense
put() { mkdir -p "${3%/*}"; install -o root -g wheel -m "$1" "$2" "$3"; }

if [ -s /conf/den-undo/open ] && [ -n "$(cat /conf/den-undo/open)" ]; then
	echo "A change is still open. Try again when it is kept or taken back." >&2
	exit 1
fi
if [ "$1" = remove ]; then
	rm -rf $O/scripts/den $O/service/conf/actions.d/actions_denundo.conf $O/mvc/app/controllers/Den/Denundo \
		$O/mvc/app/models/Den/Denundo /usr/local/etc/rc.syshook.d/early/01-den-undo /conf/den-undo
else
	put 755 undo.sh $O/scripts/den/undo.sh
	put 755 install.sh $O/scripts/den/install.sh
	put 644 restore.php $O/scripts/den/restore.php
	put 644 network.php $O/scripts/den/network.php
	put 644 actions_denundo.conf $O/service/conf/actions.d/actions_denundo.conf
	put 644 ServiceController.php $O/mvc/app/controllers/Den/Denundo/Api/ServiceController.php
	put 644 ACL.xml $O/mvc/app/models/Den/Denundo/ACL/ACL.xml
	put 755 01-den-undo /usr/local/etc/rc.syshook.d/early/01-den-undo
fi
service configd restart
rm -f /var/lib/php/tmp/opnsense_acl_cache.json /tmp/opnsense_acl_cache.json
[ "$1" = remove ] || configctl denundo status
