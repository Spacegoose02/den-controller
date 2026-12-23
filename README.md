# Den Controller

One control panel for a home lab: servers, containers, virtual machines and storage, on a desktop or a phone.

It watches Unraid, Proxmox VE and Procyon servers, OPNsense firewalls, OpenWrt devices and Omada controllers with
read-only credentials. If you turn on controls for a server, it can also start, stop and restart what runs there.

- Status, load, containers, virtual machines, disks and problems for every server on one page
- Internet connections, networks, switch ports and Wi-Fi of your network gear
- Every available update in one place: servers, packages, containers, apps and plugins
- Logs of every server, container and app, live and searchable, with passwords and tokens hidden
- Start, stop and restart containers, apps and virtual machines, with a question before anything goes down
- Sign-in with a passkey, or with a password plus an authenticator app
- Credentials stored encrypted, and an activity log that shows tampering
- 58 themes: nuclear, retro, cyberpunk, modern and more
- Installs to a phone's home screen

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

## Updates

The Updates page lists what has a newer version. It looks every hour with the read-only credentials, and never installs
anything. Each system reports what it knows, and the page says what a system couldn't tell:

| System | What it shows | Good to know |
|---|---|---|
| Procyon | Apps, plugins, Procyon itself and the server's packages | Package updates need a Procyon release after v0.6.2. **Check now** makes Procyon ask the image registries again |
| Omada | Firmware of every device | New versions of the Omada controller itself aren't visible |
| OpenWrt | OpenWrt itself | Single packages aren't listed, because OpenWrt advises against upgrading them one by one |
| OPNsense | Whether OPNsense's last look found any | A read-only key can't see the list, or make OPNsense look again. Add a firmware check under System → Settings → Cron |
| Proxmox VE | Packages on every node | Older versions show a read-only token only Proxmox's own packages. Updates inside guests aren't visible |
| Unraid | Unraid itself, containers and plugins | Containers and plugins come from Unraid's own checks, which you turn on under Settings → Notifications |

For Unraid itself, the controller asks Unraid's release server (`releases.unraid.net`) and sends only the installed
version. For OpenWrt it reads the list of releases from `downloads.openwrt.org`, and sends nothing about the device.

## Network gear

The controller only looks at network gear, and can't change it yet. Adding a system shows how to make its credential.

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

## Logs

The Logs page shows what a server, container or app writes down. It follows along live, finds text, and can show only
warnings and errors. It uses the read-only credentials and stores nothing.

| System | What it shows | Good to know |
|---|---|---|
| Procyon | The system log, the kernel, Procyon itself, failed services, and each app and container | Procyon sends about 12 KB at a time. Search looks further back |
| Proxmox VE | Every node's tasks, and what Proxmox did with each guest | A node's system log needs one more right, `Sys.Syslog`, in a role of its own on path `/`. Logs inside guests aren't visible |
| Unraid | The files in `/var/log`, and each container | Unraid's API leaves out what a container writes to its error output |

The controller hides passwords, tokens, keys and one-time codes, its own setup code included, before a log leaves it.
It recognizes them by their name or shape, so one can still slip through. Read a log before you share it.

## Controls

Controls are off until you turn them on for a system, on that system's page. They use a second credential, apart from
the read-only one, and the controller refuses one that can do much more than it needs:

| System | What the control credential may do |
|---|---|
| Procyon | A token with the access "Start and stop" |
| Unraid | An API key with the Viewer role, plus Update for Docker and VMs. Unraid has nothing narrower |
| Proxmox VE | An API token with `VM.PowerMgmt` and `VM.Audit` only |

These credentials are encrypted with a **vault passphrase** that isn't stored anywhere. The vault opens for 15 minutes
when you enter it. If you lose the passphrase, the control credentials are gone and you have to make new ones.

Virtual machines are asked to shut down cleanly and are never forced off. Every action and its result goes in the
activity log. The controller has no buttons for its own container, as long as that is called `den-controller`, because
nothing could start it again from here.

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
- `internal/auth`, `internal/vault`, `internal/audit`: sign-in, encrypted credentials, activity log
- `internal/sshx`: the SSH client. It connects only to a server whose host key the caller already trusts
- `internal/api`: every route, with the level of sign-in it needs
- `web/src`: the web app. All colors, fonts and shapes come from `web/src/themes`
