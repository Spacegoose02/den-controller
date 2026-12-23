package undo

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"strings"
)

var (
	//go:embed openwrt/den-switch
	wrtHelper string
	//go:embed openwrt/den-switch.init
	wrtService string
)

// OpenWrtCommands puts the undo helper for switch ports and VLANs on an OpenWrt
// device, and makes a login that can use only that, when root pastes it into a
// terminal. The helper is plain text, because OpenWrt can't unpack much and so
// that anyone can read what they paste. It must not hold tabs, which the shell
// there takes as a request to complete a word.
func OpenWrtCommands() string {
	var b strings.Builder
	files := []struct{ path, text string }{
		{"/usr/libexec/rpcd/den-switch", wrtHelper},
		{"/etc/init.d/den-switch", wrtService},
		{"/usr/share/rpcd/acl.d/den-switch.json", wrtRights},
	}
	b.WriteString("d=$(mktemp -d); mkdir -p /usr/libexec/rpcd /usr/share/rpcd/acl.d\n")
	var sums strings.Builder
	for i, f := range files {
		fmt.Fprintf(&b, "cat > $d/%d <<'END_OF_FILE'\n%sEND_OF_FILE\n", i, f.text)
		fmt.Fprintf(&sums, "%x  %d\n", sha256.Sum256([]byte(f.text)), i)
	}
	fmt.Fprintf(&b, "cat > $d/sums <<'END_OF_FILE'\n%sEND_OF_FILE\n", sums.String())
	b.WriteString(`install_den() {
cd $d && sha256sum -c sums >/dev/null 2>&1 || { echo "Part of the text got lost, so nothing was installed. Paste the commands again."; return; }
[ -x /usr/bin/ucode ] && ucode -e 'require("fs"); require("uci"); require("ubus")' 2>/dev/null || { echo "This OpenWrt lacks ucode with its fs, uci and ubus modules, so nothing was installed. It needs version 22.03 or newer."; return; }
[ ! -e /etc/den-switch/open ] || { echo "A change is still open, so nothing was installed. Paste the commands again in two minutes."; return; }
`)
	for i, f := range files {
		mode := "755"
		if strings.HasSuffix(f.path, ".json") {
			mode = "644"
		}
		fmt.Fprintf(&b, "cat $d/%d > %s && chmod %s %s || return\n", i, f.path, mode, f.path)
	}
	b.WriteString(`mkdir -p /etc/den-switch && chmod 700 /etc/den-switch
/etc/init.d/den-switch enable
for f in /usr/libexec/rpcd/den-switch /etc/init.d/den-switch /etc/rc.d/S11den-switch /usr/share/rpcd/acl.d/den-switch.json; do
grep -qx $f /etc/sysupgrade.conf || echo $f >> /etc/sysupgrade.conf
done
p=$(head -c 32 /dev/urandom | sha256sum | cut -c1-40)
uci -q delete rpcd.dencontrol
uci set rpcd.dencontrol=login
uci set rpcd.dencontrol.username=den-control
uci set rpcd.dencontrol.password="$(uhttpd -m $p)"
uci add_list rpcd.dencontrol.write=den-switch
uci commit rpcd
service rpcd restart
echo "User name: den-control"
echo "Password: $p"
}
install_den; cd; rm -rf $d
`)
	return b.String()
}

const wrtRights = `{"den-switch":{"description":"Switch ports and VLANs for Den Controller","write":{"ubus":{
"den-switch":["state","try","keep","undo"]}}}}
`
