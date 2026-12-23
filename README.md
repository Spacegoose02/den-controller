# Den Controller

One control panel for a home lab: servers, containers, virtual machines and storage, on a desktop or a phone.

It watches Unraid, Proxmox VE and Procyon servers with read-only credentials. If you turn on controls for a server, it
can also start, stop and restart what runs there.

- Status, load, containers, virtual machines, disks and problems for every server on one page
- Alerts on your phone for a server that is down, a failing disk, high temperatures, full storage or a power cut
- History of load, temperatures, storage and UPS status, for a day up to a year
- Every available update in one place: servers, packages, containers, apps and plugins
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
| Proxmox VE | Packages on every node | Older versions show a read-only token only Proxmox's own packages. Updates inside guests aren't visible |
| Unraid | Unraid itself, containers and plugins | Containers and plugins come from Unraid's own checks, which you turn on under Settings → Notifications |

For Unraid itself, the controller asks Unraid's release server (`releases.unraid.net`) and sends only the installed
version.

## Health and alerts

The Health page shows every system's state, its open alerts and its history. Systems are checked every 30 seconds. The
controller keeps five-minute readings for a week and hourly ones for a year.

| System | Disk health | Temperatures | UPS |
|---|---|---|---|
| Unraid | Array errors, and the SMART warnings in Unraid's own notifications. Archive one in Unraid to clear it here | Disks. Processor with Unraid API 4.37.6 or newer | Yes, if Unraid's UPS settings are on |
| Procyon | SMART and the pool | Disks | Yes |
| Proxmox VE | SMART every 6 hours, because reading it wakes a sleeping disk. ZFS pools at every check | Not reported by Proxmox | Not reported by Proxmox |

To get alerts on your phone, open **Health → Notifications**. There are two ways, and you can use both:

- **Your browser or the app.** Open the controller on the phone, over https with a certificate the phone trusts, and turn
  notifications on. On an iPhone, add the controller to the Home Screen first. Messages are encrypted for that one
  device, so Google, Apple or Mozilla, who deliver them, can't read them.
- **[ntfy](https://ntfy.sh)**, on the public server or your own. The ntfy server can read the messages, so there is a
  setting that leaves out names and details.

The phone can be anywhere, but the controller needs to reach the internet to send. It can't tell you that its own server
is down, or that your internet connection is: those alerts arrive once it is back.

A problem has to show in two checks before it becomes an alert, except for a power cut. You choose what reaches the
phone, and can snooze an alert or mute a system while you work on it.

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
- `internal/health`: history, alerts and phone notifications
- `internal/auth`, `internal/vault`, `internal/audit`: sign-in, encrypted credentials, activity log
- `internal/sshx`: the SSH client. It connects only to a server whose host key the caller already trusts
- `internal/api`: every route, with the level of sign-in it needs
- `web/src`: the web app. All colors, fonts and shapes come from `web/src/themes`
