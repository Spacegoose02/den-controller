# Notes for agents

- This repository is public. Never commit real network addresses, hostnames, tokens or personal details. Examples use
  `192.168.1.x`, `192.0.2.x` and `example.com`.
- Go server in `cmd/` and `internal/`, React web app in `web/`, embedded from `web/dist`. Run `npm run build` in `web`
  before `go vet` or `go test`.
- Monitoring uses only read-only credentials. A plugin's `ReadOnly` check must refuse a credential that can change
  things, and return `ErrUnverified` when it can't tell.
- Starting and stopping uses a second credential, described by a plugin's `Control`. Its `Check` must refuse anything
  much stronger than `Act` needs. `systems.Act` runs only an action that the latest snapshot lists for that guest.
  Actions that take something down ask first in the web app.
- A plugin's `Updates` only looks. When a system can't tell something, add a note, so an empty list never passes for "up
  to date". Update IDs match guest IDs. Installing goes through `Control.Install`, for the kinds in `Installs`. Only add
  a kind there if the control credential is enough for it, and check that the update really happened.
- Report a problem with `Snapshot.Report` and what it is about, so that the owner can choose whether it reaches the phone.
  Put names in as strings and readings as numbers: the names make the issue's key, which must stay the same while the
  numbers change. Say what a system can't tell in `Notes`. Slow reads, or ones that wake disks, go in a plugin's `Disks`.
- `s.Health.Event` sends a one-time alert to the phone, and `s.Health.Mute` keeps a system quiet while it is down on
  purpose. Read `s.Health` when a request or check runs, not in `feature`.
- DNS servers: a plugin adds itself to `dnsKinds`. Changes go through `DNSChange.Prepare`, which protects the
  controller's own name, and `internal/dns`, which reads back and offers undo. Never add upstream servers or DHCP there.
- Firewalls and switches: a plugin adds itself to `firewallKinds` or `switchKinds`. Every change goes through
  `internal/trial`, and the system itself must take it back unless the owner keeps it in time, also after a power cut.
  The helpers for that are in `internal/undo`. Prove a new kind of change on a test system with `internal/undo/lab`
  before it is switched on. Never try one on the owner's own.
- Blocking devices: a plugin adds itself to `blockKinds`. It never lists wired devices to block, because one of them may
  be the controller's own server. The Omada credential may change clients and nothing else: the owner decided against
  one that can change networks.
- `Control.Auto` makes a control credential with an administrator's login. Use that login once, sign it out, and never
  store or log it. What it makes must pass the plugin's own `Check`.
- AdGuard Home's control credential is its full login, because it has no other. The owner approved this exception for
  AdGuard Home only.
- Logs hold other programs' secrets. Whatever shows or passes on a log gets it from `Systems.ReadLog`, which hides them
  (`internal/plugin/redact.go`). Never use a plugin's `Logs.Read` directly. Add a test line for each new kind of secret.
- Vault groups: "always" holds read-only credentials and opens with the key file. "locked" needs the passphrase and is
  for anything that can change a system. Never put a powerful credential in "always". There are two exceptions, both
  SSH keys that a forced command limits: the shutdown key in `internal/shutdown` can only shut its server down, and the
  update key in `internal/patch` can only run `den-update.sh`. `Verify` proves the limit before the key is used.
- Server updates (`internal/patch`): servers go one after another, the controller's own last, and a run halts at the first
  problem. `den-update.sh` installs only from the sources that the server has, never removes a package, and takes no
  input but the words in `main`. Changing it means that every owner has to run the setup again, so keep old versions
  working. Scheduled container updates need the vault open: the owner chose that.
- A shutdown halts at the first failed step, except in a power cut. A UPS reading that is old or unclear never causes
  one. Set `Server: true` on a kind of system only if a shutdown should include it by default.
- The assistant (`internal/assistant`) never changes a system. Its tools read what the controller knows and leave out
  addresses and credentials, or suggest an action that the owner approves. Text from systems can mislead an AI, so don't add a
  tool that acts, and don't render its answers as HTML or links.
- SSH goes through `internal/sshx`, which needs a host key that the owner accepted. Never skip that check. Saved logins and
  terminals are in `internal/connections`. A stored credential is sealed together with its server, port, user and host
  key, so it can't be sent anywhere else. SMB must stay signed and read-only.
- Every route in `internal/api` names the sign-in level it needs. Sensitive ones use `confirmed`. Record changes in the
  audit log.
- Themes come from the theme pack in `web/src/themes`: use its variables, never fixed colors. Don't edit
  `themes.css` or `themes.json` by hand. `--bg-image` can hold several layers, so set it with `background-image`, not
  the `background` shorthand.
- The interface pairs every status color with an icon and a word.
- The apps (`cmd/den-app`, `apps/android`) open the installed browser and never a web view, because passkeys don't work
  in one. Changes to them ship only when `apps/VERSION` goes up. `web/public/.well-known/assetlinks.json` holds the
  fingerprint of the Android signing key: never change it without a new key.

## Adding a feature without editing shared files

Several people add features at once, so each one goes in its own files. `init` functions and folders pick them up.

- **A type of system:** a file in `internal/plugin` with `func init() { Register(MyKind) }`.
- **API routes:** a file in `internal/api` with `func init() { feature(func(s *Server, h route) { h("GET /api/x", member, …) }) }`.
  `s.Ctx` ends at shutdown and `s.DB` is the database. A test checks that every route needs a sign-in.
- **Tables:** `db.Add("myfeature", "CREATE TABLE …")` from `init`. Steps run once each, in order. Never edit one that has
  shipped; add another.
- **Reaching a system:** `Systems.Open(id, vault.Always)` returns a ready client with the read-only credential, and
  `vault.Locked` one with the control credential, which fails with the "locked" error until the vault is open.
- **A page:** `web/src/pages/Name.tsx` exporting `page`. **A card on a system's page:** `web/src/system/Name.tsx`
  exporting `section`. **A card in Settings:** `web/src/settings/Name.tsx` exporting `setting`. Types and order numbers
  are in `web/src/extend.ts`. Phones show the four pages in `onPhone` (`web/src/App.tsx`), and the rest under More.
- **A card on the Systems page:** `web/src/cards/Name.tsx` exporting `card`. The owner moves, resizes and hides cards, so it must
  fit any size and every theme's font. Its `id` never changes, because saved arrangements (`internal/api/board.go`) name it.
- **A tool for the AI chat and MCP:** `s.AI.Add(assistant.Tool{…})` inside a `feature`. The rules are on `assistant.Tool`.
- **Styles:** a CSS file next to the component, imported by it, with class names that start with the feature's name.
- A power that the system's control credential doesn't need gets a credential of its own in the "locked" group, so that
  no single credential can do everything.
- Work on a branch and open a pull request. Merge it when its checks pass, never push to `main`.
