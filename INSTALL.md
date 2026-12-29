# Installation

This guide takes a TS6 server + a host machine to a running
TS6Server-Suite daemon. Estimated effort: ~15 minutes plus whatever
modules you switch on.

> **Beta note:** TeamSpeak 6 is currently in beta. The suite uses only
> the documented SSH ServerQuery interface — future server releases may
> change behavior. The suite warns you in its log and admin center when
> the beta license approaches expiry (currently **2027-02-01**) or a
> new server release appears.

## 1. Prerequisites (TeamSpeak side)

On the **TS6 server** you need:

- **SSH ServerQuery** reachable on port **10022** (TS6 default — this
  is not the old TS3 telnet query on 10011).
- A **query login** — e.g. `serveradmin` (created via the TS6 client's
  server-query admin UI) or a dedicated query account.
- The bot host's IP in the server's **`query_ip_allowlist.txt`** —
  otherwise repeated connects get flood-banned.

The query account needs permissions for:

```
Always:        clientlist clientinfo clientdbinfo channellist
               channelinfo whoami version servergrouplist
               sendtextmessage messagesend clientpoke
               servernotifyregister clientmove
               channelcreate channeledit channeldelete
onboard:       servergroupaddclient privilegekeyadd
audit:         (no extra commands — notifies only)
automod:       servergroupaddclient servergroupdelclient
               clientkick banadd
```

On the **bot host**: any machine that can reach the TS6 server on port
10022. No database server, no runtime dependencies — the suite is a
single static binary. The shipped release targets **Windows/amd64**;
Linux builds and packaging live on the `linux` branch.

## 2. Get the binary

**Release download (recommended):**

Download the current `suite_<version>_windows_amd64.zip` asset from the
[releases page](https://github.com/lordaeron-priv/TS6Server-Suite/releases)
and extract it — it contains `suite.exe`, `config.example.yaml`, docs
and the license.

**Build from source** (Go ≥ 1.25, no CGO):

```sh
git clone https://github.com/lordaeron-priv/TS6Server-Suite.git
cd TS6Server-Suite
go build -trimpath -o suite.exe ./cmd/suite   # Linux: GOOS=linux -o suite
```

## 3. Configure

```sh
cp config.example.yaml suite.yaml
$EDITOR suite.yaml
```

Required fields (see the comments in `config.example.yaml` for all
options):

```yaml
query:
  host: "your-ts6-server.example.com"
  port: 10022
  user: "serveradmin"
  password: "…"           # query password
  sid: 1                  # virtual server
  hostkey_sha256: ""      # ← keep empty for the first connect (TOFU)

bot:
  name: "TS6Suite"
  lang: "de"              # de|en — bot replies + web UI default
  home_channel: ""        # channel the bot sits in ("" = calendar ch.)

web:
  listen: ":8090"         # "" disables the web UI
  admin_token: "…"        # admin-center login — set something strong!
  public_url: ""          # externally reachable URL for login links
```

Then pick your modules:

```yaml
features:
  calendar: true          # the raid/event calendar core
  webhooks: false         # GitHub/RSS feeds → channel posts
  onboard: false          # welcome PM + rules + member gating
  audit: false            # server event log + /audit page
  automod: false          # mute toolbox + raid detector
```

`suite.yaml` contains secrets — keep it out of version control (the
repo's `.gitignore` already covers it).

## 4. First start — pin the host key

```sh
./suite.exe -config suite.yaml
```

Watch the log: on the **first connect** the SSH host-key fingerprint
is printed:

```
… host-key fingerprint sha256=AbCdEf…  (pin via query.hostkey_sha256)
```

Stop the daemon, paste that value into `hostkey_sha256`, start again.
Now the connection is pinned (TOFU) — a changed key will refuse to
connect instead of silently trusting it. The trailing Base64 padding
(`=`) is optional.

Verify it works:

- The bot appears as a query client on the TS6 server.
- The calendar channel (default `📅 Kalender`) is created.
- `http://<host>:8090` shows the public calendar.

## 5. Module setup

### calendar (default on)

Creates `calendar.channel_name` on first render. Planners/admins are
configured via `calendar.planners` / `calendar.admins` (cldbid or
`sg:<sgid>` lists). Users log into the web UI via `!kalender`.

### webhooks

Set `features.webhooks: true` and define `webhooks.feeds`:

- **github**: gives you `POST /hooks/<name>` on the web listener —
  the host must be reachable from GitHub (port forward / reverse
  proxy). Set the same `secret` in the GitHub webhook config.
  Events posted: push / pull_request / release / issues.
- **rss**: poller with `interval_min`; first successful fetch only
  seeds the dedupe table (no backlog spam).

Posts go to each feed's `channel` (created manually or leave `""`
for the calendar channel).

### onboard

```yaml
onboard:
  mode: "agree"           # !agree records rules acceptance
  member_group: <sgid>    # your member server group (servergrouplist)
  lobby_channel: ""       # optional "X joined / became member" posts
```

Member grant is deliberately an admin gate — guests stay guests until
`!vouch` reaches its quorum, `!approve` grants directly, or
`!memberkey` PMs a privilege key. `/community` mirrors the same
actions for the browser.

### audit

```yaml
audit:
  retention_days: 180
  feed_channel: ""        # optional channel name for loud events
                          # (kicks/bans/grants/channel-CRUD/serveredit)
  feed_kinds: ""          # csv override of the default kind set
```

Read the log at `/audit` (admin session required), filter by kind or
free text, export CSV/JSON. `!audit` pulls the last 10 into a PM.

### automod

```yaml
automod:
  muted_group: <sgid>     # create a "Muted" server group with
                          # i_client_talk_power = -1 first
  mute_min: 60            # default mute duration
  raid_joins: 8           # weighted joins in raid_window → alarm
  raid_window: 60
  known_factor: 30        # weight % for known (welcomed) users
  flood_msgs: 8           # msgs in flood_window → warn → mute
  flood_window: 30
  words: ""               # banned words csv
```

The raid detector is a *detector + batch toolbox*, not a bouncer: on
alarm it PMs online admins (one-click link → `/automod`) and collects
the unknown joiners — kick/ban happens per click on the page.
Thresholds are also editable at runtime in `/admin` → settings.

**Honest limits:** a query client cannot see PMs between users, cannot
delete chat lines, and `channel_maxclients` + the server-side
antiflood already cover the biggest abuse vectors — automod adds
detection speed and the batch/mute layer, nothing more.

## 6. Admin entry

Two doors into the admin center:

- `admin_token` on `/login` — the bootstrap/emergency path (works
  even when the query connection is down; sessions carry no TS
  identity)
- `!admin` PM to the bot — gated by `calendar.admins` or the TS
  group *Server Admin*; the session carries your TS identity, so the
  audit log shows real actors

## 7. Run as a service

### Windows service (nssm)

```bat
nssm install ts6suite "C:\ts6suite\suite.exe" "-config C:\ts6suite\suite.yaml"
nssm set ts6suite AppDirectory "C:\ts6suite"
nssm set ts6suite AppStdout "C:\ts6suite\suite.log"
nssm set ts6suite AppStderr "C:\ts6suite\suite.log"
nssm start ts6suite
```

(A native scheduled task at boot works too — nssm just restarts on
crash.)

### Linux

Binaries, the hardened systemd unit and the Dockerfile are maintained
on the **`linux` branch** — the `main` branch ships the Windows track
(`release.sh` → `dist/suite_<ver>_windows_amd64.zip`).

## 8. Data, backup, upgrades

Mutable layout inside the service working directory:

```
suite.db               # SQLite — ALL state (events, RSVPs, settings,
                       # mutes, audit log, feed dedupe, welcomes)
data/themes/<name>/    # admin-installed themes (zip upload)
data/icons/            # custom event icons (<name>.jpg)
```

**Backup**: copy `suite.db` plus `data/` if you use uploaded themes or
custom icons. While the daemon is running, use a consistent SQLite
snapshot, e.g. `sqlite3 suite.db ".backup suite-backup.db"` or
`VACUUM INTO`. A simple stop/copy/start backup is also fine for small
installations.

**Upgrade**: stop → replace binary → start. SQLite migrations run on
boot. Check the log for `query-session steht` + `license check`.

**Uninstall**: remove binary + config + `suite.db` + `data/`; delete
the query account and allowlist entry on the TS6 server; remove the
nssm service (`nssm remove ts6suite`).

## 9. Troubleshooting

| Symptom | Likely cause |
|---|---|
| `error id=256` command not found | Old TS3-only command usage — suite is TS6-only (SSH :10022, not telnet :10011) |
| Connect closes / flood ban | Bot IP missing in `query_ip_allowlist.txt`; also lower `query.throttle_ms` load by raising the value |
| Host-key error after server reinstall | TS6 host key changed — clear `hostkey_sha256`, re-pin (TOFU) |
| `error id=2568` insufficient permissions | Query account lacks a right from the list in §1 (incl. module extras like `servergroupaddclient` or `banadd`) |
| No PM reminders | `sendtextmessage`/`messagesend` permission, or recipient offline → bot falls back to offline messages |
| Welcome PMs missing / doubling | `onboard.cooldown_h` window, or the joiner is already in `member_group` (skipped by design) |
| `!mute` does nothing | `automod.muted_group` = 0 or the sgid points to a group without `i_client_talk_power` |
| Raid alarm never fires | Threshold too high for your server size — lower `raid_joins`/`known_factor` in `/admin` settings |
| GitHub webhook silent | Endpoint unreachable (port forward) or wrong `secret` — GitHub shows the failing deliveries |
| `upstream release check failed` | No internet access or missing CA certificates for github.com |
| Web login link points nowhere | Set `web.public_url` to the externally reachable address |

Daemon logs go to stderr — add `-debug` for raw ServerQuery lines
(`suite.exe -debug 2>>suite.log`, or append `-debug` to the nssm
arguments temporarily).

`cmd/srvprobe` is a small diagnostic/setup tool shipped in the repo —
it connects once, prints server flags (password flag, maxclients,
antiflood values), the servergrouplist (sgid lookup for
`muted_group`/`member_group`), channel ids — and creates the
**Muted** server group with `i_client_talk_power=-1` if none exists
(the group automod needs):

```sh
go run ./cmd/srvprobe
```
