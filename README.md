# TS6Server-Suite

> Community suite for **TeamSpeak 6** servers — raid/event calendar
> plus community modules (webhooks, onboarding, audit, automod), built
> purely on the **ServerQuery** interface (SSH :10022). No plugin, no
> client patching, no server modification.
> (Grown out of [ts6-calbot](https://github.com/lordaeron-priv/ts6-calbot).)

A **self-hosted alternative to Discord community bots** (Raid-Helper, sesh,
MEE6, …) for guilds and communities on TeamSpeak — all data stays on your
own host, no accounts, no premium tier.

🇩🇪 [Deutsche Version](README.de.md)

![Calendar — month view (fel theme)](docs/screenshot.png)

## Feature modules

Modules toggle via `features.*` in `suite.yaml`. Only `calendar` defaults on.

| Module | What it does |
|---|---|
| `calendar` | Raid/event calendar: 📅 channel (BB event list + topic + temp channels), RSVP w/ role+class+note, series, time polls, softres.it, reminders, iCal feed, themes, /stats |
| `webhooks` | GitHub push webhooks (HMAC-verified, deduped) + RSS/Atom poller → BB posts into TS channels |
| `onboard` | Welcome PM + rules on join (`!agree`); member grant stays an admin gate: `!vouch` quorum, `!approve`, `!memberkey` (privilege key) |
| `audit` | Append-only server event log (joins/leaves/kicks/bans/moves/channel-CRUD/serveredit + suite actions) → `/audit` page (search, CSV/JSON export), `!audit` PM command, optional feed channel |
| `automod` | Moderation toolbox (`!mute`/`!unmute`/`!muted`, timed auto-unmute, `/automod` page) + dormant raid detector (weighted join-rate → admin alarm + batch kick/ban buttons) + slim flood/word consequence on visible surfaces |

## Calendar highlights

- **Visible in-client**: calendar channel renders the upcoming list
  (BB-formatted) and the next event as topic; temp voice channel per event
- **RSVP**: yes/no/maybe + role (tank/heal/dps) + **WoW class** + note;
  standby queue with auto-promotion, approval mode, bans
- **Series**: recurring events (7/14/28 days × 2–12), via web UI or
  `!add …|7|4`
- **Time polls**: sesh-style scheduling; the winning slot becomes an
  event with one click
- **softres.it**: auto-create a soft-reserve sheet per event or link an
  existing one; live reserve counts on the detail page
- **Automation**: PM reminders (online) or offline messages, temp channel
  10 min before start → cleanup 30 min after end
- **Zero-typing UI**: every PM/reminder/announce carries one-click links
  (`/auth?t=` one-time tokens) — users land logged-in on the right page

## Requirements

> **Note:** TeamSpeak 6 is currently in **beta** (incl. myTS account
> requirements on the client side). The suite only talks to the
> documented SSH ServerQuery interface — it works with current TS6
> betas, but future releases may change behavior.

- TS6 server with SSH ServerQuery (port 10022)
- Query login (e.g. `serveradmin`) — the permission set depends on the
  enabled modules (full list in [INSTALL.md](INSTALL.md))
- Bot host IP in the server's `query_ip_allowlist.txt`
- (optional) `hostkey_sha256` pinning — the fingerprint is logged on
  first connect

## Build & Run

Full guide incl. services: **[INSTALL.md](INSTALL.md)**.

```sh
go build -o suite.exe ./cmd/suite       # Linux: -o suite
cp config.example.yaml suite.yaml       # edit it!
./suite.exe -config suite.yaml
```

A single binary is enough — templates, CSS, themes and instance data are
embedded (`go:embed`). Runtime data:

```
suite.db               # SQLite (path configurable via db_path)
data/icons/            # optional custom icons (drops)
data/themes/<name>/    # disk themes: theme.css + optional bg.*/logo.*
```

## Commands (PM or channel)

| Command | Who | Purpose |
|---|---|---|
| `!help` | everyone | overview |
| `!events` / `!list` | everyone | upcoming events |
| `!event <id>` | everyone | details + attendees + SR link |
| `!rsvp <id> yes\|no\|maybe [role] [class] [note]` | everyone | sign up/out |
| `!ja / !nein / !vll` | everyone | quick RSVP (next event) |
| `!kalender` / `!web` | everyone | web login link (one-time token) |
| `!me` | everyone | own signups |
| `!add <title>\|<YYYY-MM-DD HH:MM>\|<min>[\|<descr>[\|<every>\|<n>]]` | planner | create event/series |
| `!poll <title>\|<YYYY-MM-DD HH:MM>\|<...>` | planner | scheduling poll |
| `!cancel <id>` | planner/admin | cancel (admins: any) |
| `!admin` | admins | one-click admin login → `/admin` |
| `!audit [kind\|search]` | admins | last 10 audit entries as PM |
| `!agree` | guests | accept the rules (onboard) |
| `!vouch <nick>` / `!unvouch <nick>` | members | invite/revoke invite of a guest |
| `!approve <nick>` | admins | grant member directly |
| `!memberkey <nick>` | admins | PM a member privilege key |
| `!vouches` / `!pending` | admins | open invites |
| `!mute <nick> [min] [reason]` | mods | timed mute (Muted group) |
| `!unmute <nick>` / `!muted` | mods | lift/list mutes |

"Admins" = `calendar.admins` **or** the TS group *Server Admin*;
"mods" for automod commands use the same gate.

## Web UI

`web.listen` → `http://host:8090`. Public read access to the calendar;
login via `!kalender` token link (users) or `!admin` / `admin_token`
(admin center). Admin pages share a sidebar:

- `/admin` dashboard, settings overlay, templates, bans, theme upload
- `/audit` searchable event log + CSV/JSON export
- `/community` onboard state: pending vouches, approve/memberkey actions
- `/automod` raid status, flagged-joiner batch actions, mute list

## Operation

- **Windows**: service via nssm (`nssm install ts6suite …\suite.exe`)
  or a scheduled task at boot
- **Linux/systemd**: hardened reference unit in
  `packaging/systemd/` — binary under `/opt/suite`, config under
  `/etc/suite`, mutable state under `/var/lib/suite`
- **Docker**: multi-stage scratch image (no CGO) with CA roots and
  timezone data included; runs unprivileged as UID/GID 65532, state in
  a `/var/lib/suite` volume
- **Backup**: save `suite.db` (while running: `VACUUM INTO`/`.backup`)

## Legal

Licensed under **GPL-3.0** (see [LICENSE](LICENSE)).

Community tool, not affiliated with TeamSpeak Systems GmbH.
Uses only the documented ServerQuery interface.
Theme artwork partially derived from pbWoW3 child styles (GPL).
World of Warcraft and Blizzard Entertainment are trademarks of
Blizzard Entertainment, Inc. — this is a fan-made community tool,
not affiliated with or endorsed by Blizzard.
