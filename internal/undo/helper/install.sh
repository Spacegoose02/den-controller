#!/bin/sh
# Puts the helper in place on the firewall. Run it as root in this folder.
set -e
cd "$(dirname "$0")"
O=/usr/local/opnsense
put() { mkdir -p "${3%/*}"; install -o root -g wheel -m "$1" "$2" "$3"; }
put 755 undo.sh $O/scripts/den/undo.sh
put 644 restore.php $O/scripts/den/restore.php
put 644 actions_denundo.conf $O/service/conf/actions.d/actions_denundo.conf
put 644 ServiceController.php $O/mvc/app/controllers/Den/Denundo/Api/ServiceController.php
put 644 ACL.xml $O/mvc/app/models/Den/Denundo/ACL/ACL.xml
put 755 01-den-undo /usr/local/etc/rc.syshook.d/early/01-den-undo
service configd restart
rm -f /var/lib/php/tmp/opnsense_acl_cache.json /tmp/opnsense_acl_cache.json
configctl denundo status
