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
  to date". Update IDs match guest IDs, so that installing can be added as a control later.
- Vault groups: "always" holds read-only credentials and opens with the key file. "locked" needs the passphrase and is
  for anything that can change a system. Never put a powerful credential in "always".
- Every route in `internal/api` names the sign-in level it needs. Sensitive ones use `confirmed`. Record changes in the
  audit log.
- Themes come from the theme pack in `web/src/themes`: use its variables, never fixed colors. Don't edit
  `themes.css` or `themes.json` by hand. `--bg-image` can hold several layers, so set it with `background-image`, not
  the `background` shorthand.
- The interface pairs every status color with an icon and a word.
