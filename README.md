# Den Controller

![Den Controller](docs/brand/banner.png)

One control panel for a home lab: servers, containers, virtual machines, storage, game servers and printers, on a desktop
or a phone.

It watches Unraid, Proxmox VE, Procyon, Ringtail, Technitium DNS, OPNsense, OpenWrt and Omada with read-only
credentials, and AdGuard Home and printers with none. If you turn on controls for a system, it can also start, stop,
restart and update what runs there, change its DNS names and blocking, change network gear, or cancel print jobs.

- Status, load, containers, virtual machines, disks and problems for every server on one page
- Internet connections, networks, switch ports and Wi-Fi of your network gear
- Alerts on your phone for a server that is down, a failing disk, high temperatures, full storage or a power cut
- History of load, temperatures, storage and UPS status, for a day up to a year
- Every available update in one place: servers, packages, containers, apps and plugins
- Ink and toner levels, paper jams and the print queue of any printer that supports IPP or AirPrint
- Logs of every server, container and app, live and searchable, with passwords and tokens hidden
- Saved SSH connections with a terminal in the browser, and saved SMB connections to browse shares and download files
- Start, stop and restart containers, apps, virtual machines and game servers, with a question before anything goes down
- A safe shutdown: game servers, virtual machines and containers, then the array, then the servers, by hand or in a power cut
- Pause ad blocking, change local names, and block or allow domains on Technitium DNS and AdGuard Home, with undo
- Block and unblock Wi-Fi devices on Omada
- An assistant that looks at your systems and suggests what to do, with a model at home or Claude, and an MCP server for
  other AI apps
- Sign-in with a passkey, or with a password plus an authenticator app. It lasts a day, or until you close the browser
- Credentials stored encrypted, and an activity log that shows when an older entry was edited
- 58 themes: nuclear, retro, cyberpunk, modern and more
- Apps for Windows, Linux and Android, or install it from the browser

## Install

The controller is one container. It is published on port 8430, because Ringtail uses 8420, and serves https with its own
certificate until you give it a better one. At first start its log shows a **setup code**, which the setup page asks
for.

Don't forward its port on your router. To reach it from outside, use a VPN such as WireGuard or Tailscale.

### On Procyon

1. Add an app, choose **Multi-container (compose)**, and paste [`compose.yaml`](compose.yaml).
2. Open `https://<server>:8430`, accept the certificate warning, and enter the setup code from the app's log.

To use passkeys, give it a name with Procyon's own reverse proxy:

1. In the compose file, publish the port as `"127.0.0.1:8430:8420"`, so the proxy is the only way in, and set

   ```yaml
   DEN_URL: https://den.home.arpa        # the name you'll use
   DEN_HTTP: "1"                         # the proxy handles https
   DEN_TRUSTED_PROXIES: 172.16.0.0/12    # Docker's own networks, where the proxy's requests come from
   ```

   Keep `127.0.0.1` there. If others can reach the port directly, they may be able to pass for any address, which weakens
   the limit on wrong passwords and puts wrong addresses in the activity log.

2. On Procyon's **Proxy** page, turn on HTTPS and add that hostname for port 8430.
3. Point the name at the server in your router, Pi-hole or AdGuard Home.

With a domain you own, use a name under it and Procyon gets a Let's Encrypt certificate. With a home-only name such as
`den.home.arpa`, Procyon signs the certificate itself, and each device has to trust Procyon's certificate authority once.

Procyon runs as root, so whoever controls Procyon can read everything in this container, stored credentials included.
That is true of any host.

### On Unraid

In Unraid's terminal:

```sh
docker run -d --name den-controller --restart unless-stopped \
  -p 8430:8420 --user 99:100 --read-only --cap-drop ALL --security-opt no-new-privileges \
  -v /mnt/user/appdata/den-controller/data:/data \
  -v /mnt/user/appdata/den-controller/keys:/keys \
  ghcr.io/spacegoose02/den-controller:latest
docker logs den-controller
```

Create the two folders first and give them to `99:100`:

```sh
mkdir -p /mnt/user/appdata/den-controller/{data,keys}
chown -R 99:100 /mnt/user/appdata/den-controller
```

The container stops with an explanation if it can't write to them.

A controller hosted on Unraid goes offline when the array stops, because Docker stops with it.

## Apps

[Download the app](https://github.com/Spacegoose02/den-controller/releases/latest) for Windows, Linux or Android. It asks
for the controller's address once, and then opens it in a window of its own.

The apps use the Chrome, Edge or similar browser that is already installed, so the passkeys you have there keep working.
A separate web view wouldn't do: on Linux those have no passkeys at all, and on Android they only work at addresses that
Google can reach.

- **Windows** warns about the installer, because it isn't signed. Choose **More info**, then **Run anyway**.
- **Linux** has `.deb`, `.rpm` and `.tar.gz` files, for `amd64` and `arm64`. With only Firefox, the controller opens in a
  normal tab.
- **Android** drops the browser's address bar once Chrome has read `/.well-known/assetlinks.json` from the controller.
  If a proxy in front of it asks for a sign-in first, let that path through.
- To use another address, hold the app's icon on Android, right-click it on Linux, or open **Change the controller's
  address** in the Windows start menu.

## Updates

The Updates page lists what has a newer version. It looks every hour with the read-only credentials. Updates come in
four groups, and nothing installs across groups:

- **Security:** packages that a server marks as security fixes. Procyon servers mark them, and Proxmox nodes once
  [server access](#servers) is set up.
- **System:** operating systems, firmware and the other server packages.
- **Docker:** containers and apps. You choose which ones to update.
- **Plugins:** add-ons for Unraid, Procyon and other systems.

Each system reports what it knows, and the page says what a system couldn't tell:

| System | What it shows | Good to know |
|---|---|---|
| Procyon | Apps, plugins, Procyon itself and the server's packages | Package updates need a Procyon release after v0.6.2. **Check now** makes Procyon ask the image registries again |
| Omada | Firmware of every device | New versions of the Omada controller itself aren't visible |
| OpenWrt | OpenWrt itself | Single packages aren't listed, because OpenWrt advises against upgrading them one by one |
| OPNsense | Whether OPNsense's last look found any | A read-only key can't see the list, or make OPNsense look again. Add a firmware check under System → Settings → Cron |
| Proxmox VE | Packages on every node | Older versions show a read-only token only Proxmox's own packages. Updates inside guests aren't visible |
| Technitium DNS | Technitium itself and its DNS apps | |
| AdGuard Home | Nothing | It shows its version only to its full login |
| Unraid | Unraid itself, containers and plugins | Containers and plugins come from Unraid's own checks, which you turn on under Settings → Notifications |
| Ringtail, printers | Nothing | They don't tell the controller about updates. Look on their own page |

For Unraid itself, the controller asks Unraid's release server (`releases.unraid.net`) and sends only the installed
version. For OpenWrt it reads the list of releases from `downloads.openwrt.org`, and sends nothing about the device.

With [controls](#controls) on, you can install some of them from the same page. It asks first, and updates on the same
system go one after another:

| What | How it's installed | If it goes wrong |
|---|---|---|
| Procyon apps | Procyon's own updater. The token needs the access "Start, stop and update", in Procyon releases after v0.6.2 | Procyon goes back to the old version by itself |
| Unraid containers | The same script as the button on Unraid's Docker page | The page says so. Going back is up to you, so keep backups |

Unraid itself, OPNsense, plugins and Procyon itself are updated on their own pages, because no narrow credential covers
them. The controller doesn't update its own container.

### Servers

The controller can install package updates on Proxmox VE nodes and on Procyon's server. Under **Server access** on the
Updates page, it makes an SSH key and shows commands to paste once as root. A Proxmox cluster needs that on one node only.
The key can look at the updates that wait, install them, and restart the server. It can't do anything else, which the
controller proves before each use. Like the shutdown key, it works while the vault is locked, so that updates can run at
night.

- **Security** installs only the packages that Debian marks as security fixes. **System** installs everything.
- Servers go one after another. The one that runs the controller goes last. If one fails, the rest stays as it is.
- An update that would remove a package isn't installed, and neither is anything when a package source doesn't answer or
  the disk is nearly full. Settings files that you changed stay as they are.
- A server restarts only if you allow it and its update needs it. The controller then waits until it is back and runs
  what it ran before. It never restarts a cluster node while another one is offline, or a server with Ceph disks.
- The installation goes on by itself if the controller stops, and the controller picks it up again when it is back.

### Schedule

Security, System and Docker each have their own schedule, and all of them are off until you turn them on. You choose the
days, the time, what to leave out, and whether servers may restart. Your phone hears how it went.

Scheduled container updates need the vault. If it is locked at that time, they run when you unlock it.

## Network gear

The controller looks at network gear, and can change some of it: [OPNsense](#changing-opnsense),
[OpenWrt switch ports](#changing-openwrt-switch-ports) and [who may use Omada's Wi-Fi](#blocking-wi-fi-devices-with-omada).
Adding a system shows how to make its credential.

| System | What it shows | Credential |
|---|---|---|
| OPNsense | Memory, disk, interfaces, traffic, OPNsense's own warnings, and gateways if you allow it | An API key of a user with **Lobby: Dashboard**, **Reporting: Traffic** and **System: Status** |
| OpenWrt | Memory, internet connections, networks, switch ports, Wi-Fi and how many devices use it | A login that can read only these. The commands that make it are on the page. Add each device separately |
| Omada | Every device of every site, internet connections, and how many clients there are | An Open API app with the **Viewer** role |

- **OPNsense gateways:** seeing whether they are online needs the privilege **System: Gateways**, which can also change
  them unless the user has **System: Deny config write** as well. A key can't show whether it has that second one, so the
  controller asks you to confirm.
- **Omada:** an app can't read its own role. To find out, the controller asks for changes that can't happen, such as
  restarting a device that doesn't exist, and accepts the app only if the Omada controller refuses each one for lack of
  permission. The Omada log may show these refusals.
- **OpenWrt:** switches that still use `swconfig` don't share their ports.

### Changing OPNsense

With [controls](#controls) on, the firewall's page can add addresses to its lists and remove them, and turn your rules
and port forwards on and off if you allow that. OPNsense calls such a
list an alias, and the controller shows those of the types Host(s) and Network(s). Rules that use a list follow it.
OPNsense goes by the first rule that fits, so a rule that blocks a list belongs above the ones that allow everything.

A change to a firewall can cut everybody off, the controller included, and OPNsense has no undo for that. So the setup
puts a small helper on the firewall, and every change goes like this:

1. The helper saves the firewall's settings and starts a timer of 90 seconds.
2. The controller makes the change and asks you whether everything still works.
3. If you press **Keep it**, the change stays. If you press **Undo now** or do nothing, the helper puts the old settings
   back. It runs on the firewall itself, so it needs no connection to anything. A firewall that loses power in between
   starts with the old settings.

An undo puts back all of the firewall's settings. If somebody changes something else in OPNsense during those 90 seconds,
that is undone too. A change also puts to use whatever somebody saved in OPNsense before without pressing **Apply**.
Interface changes are the exception: while some are waiting there, the controller changes nothing.

If you allow it, the page can also add a VLAN with its own address, change the address of an interface, turn an interface
on and off, and remove a VLAN. This needs OPNsense 26.7.10 or newer. A new VLAN has no rules and no DHCP yet, so set those
up in OPNsense. Interfaces that get their address from outside, such as most WAN connections, can only be changed there.
Undoing a change to interfaces reloads all of them, so connections can drop for some seconds.

The helper is in [`internal/undo/helper`](internal/undo/helper). To take it off the firewall, run
`sh /usr/local/opnsense/scripts/den/install.sh remove` there as root. A fresh installation of OPNsense doesn't have it, so
paste the commands again after one.

### Changing OpenWrt switch ports

With [controls](#controls) on, an OpenWrt device's page can divide its ports into VLANs, add and remove VLANs, and choose
which ones each port carries. It needs OpenWrt 22.03 or newer and a switch that OpenWrt shows as separate ports (DSA).
On older switches with `swconfig`, use LuCI.

OpenWrt can take back a change by itself, but forgets to after a power cut. So the setup puts a small helper on the
device. It works like the one for [OPNsense](#changing-opnsense): you have 90 seconds to press **Keep it**. If you don't,
or if the device loses power in between, the old network settings come back.

- The device can be out of reach for some seconds while it loads a change.
- **Set up VLANs** moves every port and network of a bridge to VLAN 1, so all of them can still reach each other.
- An undo puts back all of the device's network settings, also what somebody else changed during those 90 seconds.
- If the same VLAN runs over several switches, change each of them. The controller doesn't do that for you.

The helper is in [`internal/undo/openwrt`](internal/undo/openwrt). To take it off a device, run this there as root:

```sh
/etc/init.d/den-switch disable
rm -rf /etc/den-switch /etc/init.d/den-switch /usr/libexec/rpcd/den-switch /usr/share/rpcd/acl.d/den-switch.json
sed -i '/den-switch/d' /etc/sysupgrade.conf
uci delete rpcd.dencontrol; uci commit rpcd; service rpcd restart; sync
```

### Blocking Wi-Fi devices with Omada

With [controls](#controls) on, the Omada controller's page lists who is on your Wi-Fi, and who was in the last 30 days.
You can block a device and let it back in. A block stays until you or somebody in Omada ends it.

- The controller doesn't block the device you are using, or its own server, as far as it can recognize them by their
  address. Through a proxy it needs `DEN_TRUSTED_PROXIES` for that. Without `DEN_URL` it may not know its own server's.
- Devices behind a cable aren't listed, because they are often servers. One that was blocked in Omada is, so that you can
  unblock it.
- Phones can use a private Wi-Fi address. One that changes it comes back as a new device.
- Turning Wi-Fi networks on and off isn't here. Omada has no right for only that, so the credential could change every
  network setting. Switch ports aren't here either, because Omada can't take back a change that cuts it off.

## Logs

The Logs page shows what a server, container or app writes down. It follows along live, finds text, and can show only
warnings and errors. It uses the read-only credentials and stores nothing.

| System | What it shows | Good to know |
|---|---|---|
| Procyon | The system log, the kernel, Procyon itself, failed services, and each app and container | Procyon sends about 12 KB at a time. Search looks further back |
| Proxmox VE | Every node's tasks, and what Proxmox did with each guest | A node's system log needs one more right, `Sys.Syslog`, in a role of its own on path `/`. Logs inside guests aren't visible |
| Ringtail | Each game server's console, and its last 10 crashes | Ringtail keeps the last 1000 console lines, and starts empty when it restarts |
| Unraid | The files in `/var/log`, and each container | Unraid's API leaves out what a container writes to its error output |

The controller hides passwords, tokens, keys and one-time codes, its own setup code included, before a log leaves it.
It recognizes them by their name or shape, so one can still slip through. Read a log before you share it.

## Health and alerts

The Health page shows every system's state, its open alerts and its history. Systems are checked every 30 seconds. The
controller keeps five-minute readings for a week and hourly ones for a year.

| System | Disk health | Temperatures | UPS |
|---|---|---|---|
| Unraid | Array errors, and the SMART warnings in Unraid's own notifications. Archive one in Unraid to clear it here | Disks. Processor with Unraid API 4.37.6 or newer | Yes, if Unraid's UPS settings are on |
| Procyon | SMART and the pool | Disks | Yes |
| Proxmox VE | SMART every 6 hours, because reading it wakes a sleeping disk. ZFS pools at every check | Not reported by Proxmox | Not reported by Proxmox |
| OPNsense | Not reported | Processor, if OPNsense has a sensor for it | Not reported |
| OpenWrt, Omada | Not reported | Not reported | Not reported |

To get alerts on your phone, open **Health → Notifications**. There are two ways, and you can use both:

- **Your browser or the app.** Open the controller on the phone, over https with a certificate the phone trusts, and turn
  notifications on. On an iPhone, add the controller to the Home Screen first. Messages are encrypted for that one
  device, so Google, Apple or Mozilla, who deliver them, can't read them.
- **[ntfy](https://ntfy.sh)**, on the public server or your own. The ntfy server can read the messages, so there is a
  setting that leaves out names and details.

The phone can be anywhere, but the controller needs to reach the internet to send. It can't tell you that its own server
is down, or that your internet connection is: those alerts arrive once it is back.

A problem has to show in two checks before it becomes an alert, except for a power cut. A printer that is switched off
shows on the page, but does not reach the phone unless you ask for all other problems. You choose what reaches the
phone, and can snooze an alert or mute a system while you work on it.

## Controls

Controls are off until you turn them on for a system, on that system's page. They use a second credential, apart from
the read-only one, and the controller refuses one that can do much more than it needs:

| System | What the control credential may do |
|---|---|
| Procyon | A token with the access "Start, stop and update", or "Start and stop" to leave out updates |
| Unraid | An API key with the Viewer role, plus Update for Docker and VMs, and for Array if it may start and stop the array. Unraid has nothing narrower |
| Proxmox VE | An API token with `VM.PowerMgmt` and `VM.Audit` only |
| OPNsense | An API key of a second user with **Den Controller: Undo** and **Firewall: Alias: Edit**. To also turn rules on and off it needs **Firewall: Rules**, and for port forwards **Firewall: NAT: Destination NAT**. For interfaces it needs both **Interfaces: VLAN** and **Interfaces: Assign network ports**. These allow more than the controller does, such as writing new rules, because OPNsense has nothing narrower. See [Changing OPNsense](#changing-opnsense) |
| Ringtail | An API token that can control servers, best from a separate account with Operate access. It could also send console commands and make backups, because Ringtail has nothing narrower, but the controller doesn't do that |
| OpenWrt | A login that can use only the undo helper, which changes VLANs and nothing else. The commands that make it are on the page. See [Changing OpenWrt switch ports](#changing-openwrt-switch-ports) |
| Omada | An Open API app with a role that has **Modify** for Clients and nothing else. It could also rename devices or limit their speed, but the controller doesn't do that. See [Blocking Wi-Fi devices with Omada](#blocking-wi-fi-devices-with-omada) |
| Printers | No credential, only a name to show the printer. Cancel jobs, and on printers that support it, pause, resume, and blink or beep |
| Technitium DNS | A token whose user may change Allowed, Blocked, Cache, the zones you choose and, for pausing, Settings |
| AdGuard Home | Its full login, because it has no other kind |

These credentials are encrypted with a **vault passphrase** that isn't stored anywhere. The vault opens for a day
when you enter it, or until you sign out or close the browser. The controller notices a closed browser when you next
sign in with it, so sign out if you want it locked at once. If you lose the passphrase, the control credentials are gone
and you have to make new ones.

Virtual machines are asked to shut down cleanly and are never forced off. Every action and its result goes in the
activity log. The controller has no buttons for its own container, as long as that is called `den-controller`, because
nothing could start it again from here.

## Shutdown

The Shutdown page stops things in a safe order and shows each step:

1. Check every credential and server. If one fails, nothing is stopped.
2. Stop game servers, virtual machines, containers, and then databases, and wait until each has stopped.
3. Stop the Unraid array, and wait until Unraid reports it.
4. Shut the servers down one by one. The server that runs the controller goes last.

You see the steps before you agree to them. If a step fails, the rest stays on. **Start again what was stopped** brings
back the array and everything the last run stopped, in reverse order.

Firewalls, DNS servers and reverse proxies keep running until their server goes down, because the next steps may need
them. The controller recognizes the common ones by name, and you can change the list.

**Shutdown access.** No API here can power a server off, so each server gets its own SSH key. The page shows one line to
run on the server, which adds the key with a fixed command: it can shut the server down and nothing else. The controller
tests this, and refuses a key that can run anything more. That is why this key may stay available while the vault is
locked.

**Power cuts.** This is off until you turn it on. It watches a UPS that Unraid or Procyon reports, and shuts the servers
down when the battery reaches your limit in two readings in a row. Nobody is there to unlock the vault, so it uses only
the shutdown keys: each server stops its own guests and array, within its own time limits. If a server fails, it goes on
with the next one, and if the power returns, the rest stays on. A UPS that can't be read never causes a shutdown.

- Time a full shutdown by hand first, and start well before the battery runs out.
- Keep each server's own UPS shutdown on as a fallback, set lower than the controller's.
- Check the time limits on the servers. Unraid forces a shutdown when **Settings → Disk Settings → Shutdown time-out**
  runs out, and Proxmox stops guests that take longer than their shutdown timeout.
- The network switch needs battery power too.
- Give shutdown access an IP address, because names may stop working during a shutdown.

**Alerts.** Your phone hears how a shutdown ended, when one begins in a power cut, and when shutdown access stops working.
What a shutdown takes down stays quiet until it is back, or for 12 hours at most. Then you hear about it if it is still
down. The controller can't send anything while its own server is off.

A server that carries the controller's own server as a virtual machine is left out, if that virtual machine has the
server's name.

## Connections

The Connect page keeps logins for your servers. All of them are encrypted with the vault passphrase, including the ones
that only read, because the controller can't check what an SSH or SMB user may do. Each login is tried once before it
is saved, and only ever goes to the server and user it was entered for.

**SSH** opens a terminal in the browser.

- The controller can make a key for you. You add its public half to the server, and the private half never leaves the
  controller. Your own private key or a password works too.
- You accept a server's host key once. If it ever changes, the controller refuses to sign in until you accept the new
  one.
- Opening a terminal needs the vault passphrase, which you enter once a day.
- A terminal ends when you leave its page, sign out, lock the vault by hand or remove the connection, and when your
  sign-in ends after a day.
- The activity log records when a terminal was open and to which server, but not what was typed in it.

**SMB** browses the shares on a server and downloads files, and the log records each download. The controller never
changes, adds or deletes files. Give it a user with read-only access. The connection is always signed, so guest access
doesn't work.

A reverse proxy in front of the controller has to pass WebSockets on, or terminals won't connect.

## Printers

Add a printer by its address, usually `https://192.168.1.x:631`, or `http://` if it has no https. It needs no password.
The controller speaks IPP, the standard behind AirPrint, so HP, Brother, Canon, Epson and others work the same way. What
you see depends on what the printer tells: some don't give exact ink levels or their queue. Settings such as Wi-Fi and
paper trays stay on the printer's own page.

Some printers cancel only jobs that were sent under the same user name as the one you enter for controls.

## DNS servers

With controls on, the page of a Technitium DNS or AdGuard Home server can pause blocking for up to an hour, change local
names (A, AAAA and CNAME), block or allow domains, and clear the cache. It opens only while the vault is open.

- A pause always ends by itself.
- The controller reads the server again after every change and says so if the change doesn't show.
- The last 10 changes to a server can be undone until the controller restarts.
- It won't change or block the name in `DEN_URL`, so a mistake can't lock you out of the controller.
- It never changes upstream servers, DHCP or other settings.

**Turning on controls for Technitium.** Sign in once as a Technitium administrator, and the controller makes a user named
`den-change`, gives it only the rights it needs, on every zone too, and makes its token. It signs the administrator out
afterwards and never stores that password. Choose **Set up again** after you add a zone. You can also do all of it by hand.

Watching works like this:

- **Technitium DNS** uses a token of a user without rights to change anything. Every 30 seconds the controller asks
  Technitium to look up `localhost` and `example.com`. The check for a read-only token also tries to change a record that
  doesn't exist in each zone the user can see, because Technitium doesn't list rights on single zones.
- **AdGuard Home** has no read-only login, so the controller uses none. It asks for `use-application-dns.net`, which
  AdGuard Home answers itself, and `example.com`. DNS has to be on port 53 at the same address as the web page.

## Assistant

The Assistant page has a chat that can look at your systems, updates, storage, logs and activity, answer questions and make
recommendations. It is off until you choose a model there:

- **My own model server:** Ollama, LM Studio, llama.cpp or any service with an OpenAI-compatible API, at an address such
  as `http://192.168.1.10:11434`. The model has to support tools. Give it a context size of at least 16,000 tokens: Ollama's
  default can be smaller, and then the model forgets its instructions.
- **Claude:** with an API key from the [Claude Console](https://platform.claude.com), billed to your own account. Some
  models, such as Claude Opus 5.6, need an account that allows Anthropic to keep requests for 30 days.

An AI never changes anything by itself. It can suggest to start, stop or restart something, and you approve or dismiss
that in the app, with the vault passphrase as usual. Updates stay with you, on the Updates page. This matters because text on your systems, such as a container's name
or a line in a log, can be written to mislead an AI. An AI sees the names, state and problems of your systems, and the logs
it reads, with what looks secret hidden. Logs can still name devices and people. The addresses you connected the systems
with and all stored credentials are left out. Chats are kept in memory only, until you sign out.

### Other AI apps (MCP)

Under **Set up** on the same page, make a token for each AI app that speaks the
[Model Context Protocol](https://modelcontextprotocol.io) over HTTP. The address is the controller's own, with `/mcp` after
it. For Claude Code:

```sh
claude mcp add --transport http den-controller https://den.home.arpa/mcp --header "Authorization: Bearer <token>"
```

An app can only look, or also suggest actions, which then wait on the Assistant page. The app has to trust the
controller's certificate. With the controller's self-made one, copy `self-signed.crt` from the keys folder and set
`NODE_EXTRA_CA_CERTS` to it for apps built on Node, such as Claude Code. Apps that run in somebody's cloud can't reach a
controller at home.

## Settings

| Variable | Default | What it does |
|---|---|---|
| `DEN_URL` | | The address you open. Passkeys need https and a real name, not an IP address |
| `DEN_HTTP` | | `1` serves plain http, for use behind a proxy that handles https |
| `DEN_TRUSTED_PROXIES` | | Addresses or ranges whose `X-Forwarded-For` is believed |
| `DEN_TLS_CERT`, `DEN_TLS_KEY` | | Your own certificate. Renewed files are picked up without a restart |
| `DEN_AUDIT_COPY` | | A syslog server that gets a copy of every activity entry, such as `udp://192.168.1.10:514` |
| `DEN_LISTEN` | `:8420` | Address to listen on |
| `DEN_DATA`, `DEN_KEYS` | `/data`, `/keys` | Where the database and the encryption key live |

**Back up `/data` and `/keys` separately.** The database without the key gives up no credentials.

## Develop

Go 1.27 and Node 24. The web app is built into the server, so build it first.

```sh
cd web && npm ci && npm run build && cd ..
go test ./...
DEN_DATA=./data DEN_KEYS=./keys DEN_HTTP=1 DEN_URL=http://localhost:8420 go run ./cmd/den
```

- `internal/plugin`: one file for each type of system
- `internal/systems`: polling and stored systems
- `internal/health`: history, alerts and phone notifications
- `internal/auth`, `internal/vault`, `internal/audit`: sign-in, encrypted credentials, activity log
- `internal/connections`: saved SSH and SMB logins, terminals and shares
- `internal/sshx`: the SSH client. It connects only to a server whose host key the caller already trusts
- `internal/assistant`: the chat, its tools, suggestions and the MCP server
- `internal/patch`: updates on servers, and schedules
- `internal/shutdown`: shutdown order, shutdown keys, and the UPS watch
- `internal/api`: every route, with the level of sign-in it needs
- `cmd/den-app`, `apps`: the Windows, Linux and Android apps. Raise `apps/VERSION` to release them
- `web/src`: the web app. All colors, fonts and shapes come from `web/src/themes`
