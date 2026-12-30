# TS6Server-Suite

> Community-Suite für **TeamSpeak-6**-Server — Raid-/Event-Kalender
> plus Community-Module (Webhooks, Onboarding, Audit, AutoMod), rein
> über das **ServerQuery**-Interface (SSH :10022) gebaut. Kein Plugin,
> kein Client-Patching, keine Server-Modifikation.
> (Hervorgegangen aus [ts6-calbot](https://github.com/lordaeron-priv/ts6-calbot).)

Eine **self-hosted Alternative zu Discord-Community-Bots** (Raid-Helper,
sesh, MEE6, …) für Gilden und Communities auf TeamSpeak — alle Daten
bleiben auf dem eigenen Host, keine Accounts, kein Premium-Tier.

🇬🇧 [English version](README.md)

![Kalender — Monatsansicht (fel-Theme)](docs/screenshot.png)

## Feature-Module

Module schalten über `features.*` in der `suite.yaml`. Nur `calendar`
ist standardmäßig an.

| Modul | Was es tut |
|---|---|
| `calendar` | Raid-/Event-Kalender: 📅-Channel (BB-Eventliste + Topic + Temp-Channels), RSVP mit Rolle+Klasse+Notiz, Serien, Zeit-Polls, softres.it, Erinnerungen, iCal-Feed, Themes, /stats |
| `webhooks` | GitHub-Push-Webhooks (HMAC-verifiziert, dedupliziert) + RSS/Atom-Poller → BB-Posts in TS-Channel |
| `onboard` | Welcome-PM + Regeln beim Join (`!agree`); Member-Vergabe bleibt Admin-Gate: `!vouch`-Quorum, `!approve`, `!memberkey` (Privilege-Key) |
| `audit` | Append-only Server-Event-Log (Joins/Leaves/Kicks/Bans/Moves/Channel-CRUD/Serveredit + Suite-Aktionen) → `/audit`-Seite (Suche, CSV/JSON-Export), `!audit`-PM-Kommando, optionaler Feed-Channel |
| `automod` | Moderations-Werkzeug (`!mute`/`!unmute`/`!muted`, zeitgesteuertes Auto-Unmute, `/automod`-Seite) + schlafender Raid-Detektor (gewichtete Join-Rate → Admin-Alarm + Batch-Kick/Ban-Buttons) + schlanke Flood-/Wort-Konsequenz auf sichtbaren Flächen |

## Kalender-Highlights

- **In-Client sichtbar**: Kalender-Channel rendert die kommenden Events
  (BB-formatiert) und das nächste Event als Topic; Temp-Voice-Channel
  pro Termin
- **RSVP**: ja/nein/vielleicht + Rolle (tank/heal/dps) + **WoW-Klasse**
  + Notiz; Standby-Queue mit Auto-Nachrücken, Approval-Modus, Bans
- **Serien**: wiederkehrende Events (7/14/28 Tage × 2–12), per Web-UI
  oder `!add …|7|4`
- **Zeit-Polls**: Terminfindung sesh-artig; Siegertermin wird per Klick
  zum Event
- **softres.it**: Soft-Reserve-Sheet pro Event automatisch anlegen oder
  bestehendes verknüpfen; Live-Reservierungen auf der Detailseite
- **Automatik**: Erinnerungen per PM (online) bzw. Offline-Message,
  Temp-Channel 10 min vor Start → Aufräumen 30 min nach Ende
- **Zero-Tipp-UI**: jede PM/Erinnerung/Ankündigung trägt One-Click-Links
  (`/auth?t=` Einmal-Tokens) — User landen eingeloggt auf der richtigen
  Seite

## Voraussetzungen

> **Hinweis:** TeamSpeak 6 befindet sich aktuell in der **Beta**
> (inkl. myTS-Account-Zwang auf Client-Seite). Die Suite nutzt
> ausschließlich die dokumentierte SSH-ServerQuery — läuft mit den
> aktuellen TS6-Betas, künftige Releases können Verhalten ändern.

- TS6-Server mit SSH-ServerQuery (Port 10022)
- Query-Login (z.B. `serveradmin`) — Rechtssatz hängt von den aktiven
  Modulen ab (volle Liste in [INSTALL.md](INSTALL.md))
- Bot-Host-IP in `query_ip_allowlist.txt` des Servers
- (optional) `hostkey_sha256`-Pinning — Fingerprint landet beim ersten
  Connect im Log

## Build & Run

Ausführliche Anleitung inkl. Diensten: **[INSTALL.md](INSTALL.md)**.

```sh
go build -o suite.exe ./cmd/suite       # Linux: -o suite
cp config.example.yaml suite.yaml       # anpassen!
./suite.exe -config suite.yaml
```

Eine Binary genügt — Templates, CSS, Themes, Instanz-Daten sind
eingebettet (`go:embed`). Laufzeit-Daten:

```
suite.db               # SQLite (Pfad via db_path konfigurierbar)
data/icons/            # optionale eigene Icons (Drops)
data/themes/<name>/    # Disk-Themes: theme.css + optional bg.*/logo.*
```

## Kommandos (PM oder Channel)

| Kommando | Wer | Zweck |
|---|---|---|
| `!help` | alle | Übersicht |
| `!events` / `!list` | alle | kommende Events |
| `!event <id>` | alle | Details + Teilnehmer + SR-Link |
| `!rsvp <id> ja\|nein\|vll [rolle] [klasse] [notiz]` | alle | An-/Abmeldung |
| `!ja / !nein / !vll` | alle | Quick-RSVP (nächstes Event) |
| `!kalender` / `!web` | alle | Web-Login-Link (Einmal-Token) |
| `!me` | alle | eigene Anmeldungen |
| `!add <Titel>\|<JJJJ-MM-TT HH:MM>\|<min>[\|<Beschr.>[\|<every>\|<n>]]` | Planner | Event/Serie anlegen |
| `!poll <Titel>\|<JJJJ-MM-TT HH:MM>\|<...>` | Planner | Termin-Umfrage |
| `!cancel <id>` | Planner/Admin | absagen (Admins: alle) |
| `!admin` | Admins | One-Click-Admin-Login → `/admin` |
| `!audit [kind\|suche]` | Admins | letzte 10 Audit-Zeilen per PM |
| `!agree` | Gäste | Regeln akzeptieren (onboard) |
| `!vouch <nick>` / `!unvouch <nick>` | Member | Gast einladen/Einladung zurück |
| `!approve <nick>` | Admins | Member direkt vergeben |
| `!memberkey <nick>` | Admins | Privilege-Key per PM schicken |
| `!vouches` / `!pending` | Admins | offene Einladungen |
| `!mute <nick> [min] [grund]` | Mods | Zeit-Mute (Muted-Gruppe) |
| `!unmute <nick>` / `!muted` | Mods | Mute aufheben/auflisten |

„Admins" = `calendar.admins` **oder** die TS-Gruppe *Server Admin*;
„Mods" nutzen bei den automod-Kommandos dasselbe Gate.

## Web-UI

`web.listen` → `http://host:8090`. Kalender lesend öffentlich; Login per
`!kalender`-Token-Link (User) oder `!admin` / `admin_token`
(Admin-Center). Die Admin-Seiten teilen eine Sidebar:

- `/admin` Dashboard, Settings-Overlay, Templates, Bans, Theme-Upload
- `/audit` durchsuchbares Event-Log + CSV/JSON-Export
- `/community` Onboard-Stand: offene Vouches, Approve/Memberkey-Aktionen
- `/automod` Raid-Status, Flagged-Batch-Aktionen, Mute-Liste

## Betrieb

- **Windows**: Dienst via nssm (`nssm install ts6suite …\suite.exe`)
  oder geplante Aufgabe beim Boot
- **Linux/systemd**: gehärtete Referenz-Unit in
  `packaging/systemd/` — Binary unter `/opt/suite`, Config unter
  `/etc/suite`, mutable Daten unter `/var/lib/suite`
- **Docker**: Multi-Stage-Scratch-Image (kein CGO) inkl. CA-Roots
  und Zeitzonendaten; läuft unprivilegiert als UID/GID 65532, State in
  einem `/var/lib/suite`-Volume
- **Backup**: `suite.db` sichern (laufend: `VACUUM INTO`/`.backup`)

## Rechtliches

Lizenziert unter **GPL-3.0** (siehe [LICENSE](LICENSE)).

Community-Tool, nicht affiliiert mit TeamSpeak Systems GmbH.
Nutzt ausschließlich die dokumentierte ServerQuery-Schnittstelle.
Theme-Artwork teils pbWoW3-Childstyles (GPL).
World of Warcraft und Blizzard Entertainment sind Marken von
Blizzard Entertainment, Inc. — Fan-Community-Tool, nicht
affiliiert mit oder unterstützt von Blizzard.
