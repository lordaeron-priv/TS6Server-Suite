# Installation

This guide takes a TS6 server + a host machine to a running raidcal
daemon. Estimated effort: ~15 minutes.

> **Beta note:** TeamSpeak 6 is currently in beta. This bot uses only
> the documented SSH ServerQuery interface — future server releases may
> change behavior. The bot warns you in its log and admin center when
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
- The query account needs permissions for:
  `channelcreate`, `channeledit`, `channeldelete`,
  `sendtextmessage`, `messagesend`, `clientpoke`,
  `servernotifyregister`, `clientlist`, `clientdbinfo`, `clientinfo`.

On the **bot host**: any Linux (amd64/arm64) or Windows (amd64) machine
that can reach the TS6 server on port 10022. No database server, no
runtime dependencies — raidcal is a single static binary.

## 2. Get the binary

**Release download (recommended):**

```sh
# Linux amd64
curl -LO https://github.com/lordaeron-priv/ts6-calbot/releases/latest/download/raidcal_0.1.0_linux_amd64.tar.gz
tar xzf raidcal_0.1.0_linux_amd64.tar.gz
# → raidcal + config.example.yaml + README/LICENSE
```

Windows: download `raidcal_0.1.0_windows_amd64.zip` from the
[releases page](https://github.com/lordaeron-priv/ts6-calbot/releases)
and extract it — same layout.

**Build from source** (Go ≥ 1.25, no CGO):

```sh
git clone https://github.com/lordaeron-priv/ts6-calbot.git
cd ts6-calbot
go build -trimpath -o raidcal ./cmd/raidcal   # Windows: raidcal.exe
```

## 3. Configure

```sh
cp config.example.yaml config.yaml
$EDITOR config.yaml
```

Required fields (see the comments in `config.example.yaml` for all
options — themes, admins/planners, reminders, license watch, …):

```yaml
query:
  host: "your-ts6-server.example.com"
  port: 10022
  user: "serveradmin"
  password: "…"           # query password
  sid: 1                  # virtual server
  hostkey_sha256: ""      # ← keep empty for the first connect (TOFU)

bot:
  name: "RaidKalender"
  lang: "de"              # de|en — bot replies + web UI default

web:
  listen: ":8090"         # "" disables the web UI
  admin_token: "…"        # admin-center login — set something strong!
```

`config.yaml` contains secrets — keep it out of version control (the
repo's `.gitignore` already covers it).

## 4. First start — pin the host key

```sh
./raidcal -config config.yaml
```

Watch the log: on the **first connect** the SSH host-key fingerprint
is printed, e.g.

```
… host-key fingerprint sha256=AbCdEf…  (pin via query.hostkey_sha256)
```

Stop the daemon, paste that value into `hostkey_sha256`, start again.
Now the connection is pinned (TOFU) — a changed key will refuse to
connect instead of silently trusting it.

Verify it works:

- The bot appears as a query client on the TS6 server (client list /
  query list).
- The calendar channel (default `📅 Kalender`) is created on the server.
- `http://<host>:8090` shows the public calendar.

## 5. Admin center & first event

- `/admin` ← login with `admin_token` → settings overlay (theme,
  language, admins/planners, token TTL, **license watch**), templates,
  bans, theme zip-upload.
- Users log in via `!kalender` (PM to the bot in TS → one-time token
  link). `web.public_url` controls which URL that link points to —
  set it if the UI is reached via DNS/port-forward.
- First event: `/new` in the UI, or as a planner in TS:
  `!add Raid-Abend|2027-01-10 19:30|150|ICC 25er`

## 6. Run as a service

### systemd (Linux)

```sh
sudo mkdir -p /opt/raidcal
sudo cp raidcal config.yaml /opt/raidcal/
sudo tee /etc/systemd/system/raidcal.service <<'EOF'
[Unit]
Description=ts6-calbot — TS6 raid/event calendar
After=network.target

[Service]
Type=simple
WorkingDirectory=/opt/raidcal
ExecStart=/opt/raidcal/raidcal -config /opt/raidcal/config.yaml
Restart=always
RestartSec=5
# data/ (themes, icons) and raidcal.db live in WorkingDirectory

[Install]
WantedBy=multi-user.target
EOF
sudo systemctl enable --now raidcal
journalctl -u raidcal -f
```

### Windows service (nssm)

```bat
nssm install raidcal "C:\raidcal\raidcal.exe" "-config C:\raidcal\config.yaml"
nssm set raidcal AppDirectory "C:\raidcal"
nssm set raidcal AppStdout "C:\raidcal\raidcal.log"
nssm set raidcal AppStderr "C:\raidcal\raidcal.log"
nssm start raidcal
```

(Native scheduled task works too — nssm just restarts on crash.)

### Docker

No official image — build a minimal one (`scratch` works, no CGO):

```Dockerfile
FROM scratch
COPY raidcal /raidcal
ENTRYPOINT ["/raidcal", "-config", "/etc/raidcal/config.yaml"]
```

```sh
docker build -t raidcal .
docker run -d --name raidcal --restart unless-stopped \
  -v $PWD/config.yaml:/etc/raidcal/config.yaml:ro \
  -v raidcal-data:/data \
  -p 8090:8090 raidcal
```

Put `db_path: "/data/raidcal.db"` and let `data/` resolve under a
volume — or set `WorkingDirectory=/data` in the unit/image.

## 7. Data, backup, upgrades

Layout next to the binary (working directory):

```
raidcal.db             # SQLite — ALL state (events, RSVPs, settings)
data/themes/<name>/    # admin-installed themes (zip upload)
data/icons/            # custom event icons (<name>.jpg)
```

**Backup**: copy `raidcal.db` — while running, use a consistent
snapshot, e.g. `sqlite3 raidcal.db ".backup raidcal-backup.db"` or
`VACUUM INTO`. `data/themes/` survives reinstalls; back it up too if
you uploaded themes.

**Upgrade**: stop → replace binary → start. SQLite migrations run on
boot. Check `journalctl`/log for `license check` + `query-session`.

**Uninstall**: remove binary + config + `raidcal.db` + `data/`; delete
the query account and allowlist entry on the TS6 server.

## 8. Troubleshooting

| Symptom | Likely cause |
|---|---|
| `error id=256` command not found | Old TS3-only command usage — bot is TS6-only (SSH :10022, not telnet :10011) |
| Connect closes / flood ban | Bot IP missing in `query_ip_allowlist.txt`; also lower `query.throttle_ms` load by raising the value |
| Host-key error after server reinstall | TS6 host key changed — clear `hostkey_sha256`, re-pin (TOFU) |
| `error id=2568` insufficient permissions | Query account lacks a right from the list in §1 |
| No PM reminders | `sendtextmessage`/`messagesend` permission, or recipient offline → bot falls back to offline messages |
| `upstream release check failed` | No internet access for github.com — harmless; the config fallback expiry still applies |
| Web login link points nowhere | Set `web.public_url` to the externally reachable address |

Daemon logs go to stderr — add `-debug` for raw ServerQuery lines
(`./raidcal -debug 2>>raidcal.log`).
