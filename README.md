# ts6-calbot (RaidCal)

Raid-/Event-Kalender-Bot für **TeamSpeak 6** — eigenständiger Go-Service
auf **reiner ServerQuery-Basis** (SSH :10022). Kein Plugin, kein
Client-Patching, keine Server-Modifikation.

## Features

- **In-Client sichtbar**: 📅-Kalender-Channel (BB-formatierte
  Eventliste + Topic), Temp-Channels zum Termin
- **Bedienbar**: PM an den Bot (`!events`, `!rsvp <id> ja|nein|vielleicht`,
  `!add`, `!cancel` — Admins), plus Browser-UI
- **Automatik**: Erinnerungen per PM (online) bzw. Offline-Message,
  Temp-Channel 10 min vor Start → Aufräumen 30 min nach Ende
- de/en, i18n erweiterbar

## Voraussetzungen

- TS6-Server mit SSH-ServerQuery (Port 10022)
- Query-Login (z.B. `serveradmin`) + Rechte für channelcreate/-edit,
  sendtextmessage, messagesend, servernotifyregister
- Bot-Host-IP in `query_ip_allowlist.txt` des Servers
- (optional) `hostkey_sha256` pinning — Fingerprint landet beim
  ersten Connect im Log

## Build & Run

```sh
go build -o raidcal.exe ./cmd/raidcal
cp config.example.yaml config.yaml   # anpassen!
./raidcal.exe -config config.yaml
```

## Kommandos (PM an den Bot)

| Kommando | Wer | Zweck |
|---|---|---|
| `!help` | alle | Übersicht |
| `!events` | alle | kommende Events |
| `!event <id>` | alle | Details + Teilnehmer |
| `!rsvp <id> ja\|nein\|vielleicht [notiz]` | alle | An-/Abmeldung |
| `!me` | alle | eigene Anmeldungen |
| `!add <Titel>\|<JJJJ-MM-TT HH:MM>\|<min>[\|<Beschr.>]` | Admin | Event anlegen |
| `!cancel <id>` | Admin | Event absagen |

## Web-UI

`web.listen` konfigurieren → `http://host:8090` — lesend öffentlich,
Schreibzugriff per `admin_token` (Login-Cookie, 12 h).

## Rechtliches

Community-Tool, nicht affiliiert mit TeamSpeak Systems GmbH.
Nutzt ausschließlich die dokumentierte ServerQuery-Schnittstelle.
