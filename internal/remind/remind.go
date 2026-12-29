// Package remind = Scheduler: Erinnerungs-Pokes/PMs + Temp-Channel-
// Lebenszyklus (anlegen kurz vor Start, aufraeumen nach Ende).
package remind

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/syncui"
)

// tempChannelLead = wieviele Sekunden vor Start der Raum entsteht.
const tempChannelLead = 10 * 60 // 10 min

// tempChannelGrace = Aufraeumen nach Ende + Toleranz.
const tempChannelGrace = 30 * 60 // 30 min

// Execer = minimale Query-Fassade (session.Session erfuellt sie).
type Execer interface {
	Exec(*query.Command) query.Result
	IsOpen() bool
}

// LinkMinter = Bot-Fassade fuer personalisierte One-Click-Links
// (yes/maybe/no → /auth?t=&e=&a=). nil = keine Links anhaengen.
type LinkMinter interface {
	ActionLinks(cldbid, nick string, sgs []string,
		eventID int64) map[string]string
}

// Reminder tickt zyklisch und stoesst die faelligen Aktionen an.
type Reminder struct {
	cfg   *config.Runtime
	st    *store.Store
	q     Execer
	sync  *syncui.Sync
	log   *slog.Logger
	stop  chan struct{}
	Links LinkMinter // optional — Aktions-Links in Reminder-PMs
}

func New(cfg *config.Runtime, st *store.Store, q Execer,
	sy *syncui.Sync, log *slog.Logger) *Reminder {
	return &Reminder{cfg: cfg, st: st, q: q, sync: sy, log: log,
		stop: make(chan struct{})}
}

// lang = aktuelle Sprache aus dem jeweils gueltigen Config-Snapshot.
func (r *Reminder) lang() string { return r.cfg.Snapshot().Bot.Lang }

// Run = Scheduler-Loop (blockierend; via go gestartet).
func (r *Reminder) Run() {
	t := time.NewTicker(time.Duration(r.cfg.Snapshot().Remind.TickSec) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if !r.q.IsOpen() {
				continue
			}
			r.tick()
		case <-r.stop:
			return
		}
	}
}

func (r *Reminder) Stop() { close(r.stop) }

func (r *Reminder) tick() {
	now := time.Now().Unix()

	// 1) Erinnerungen an yes/maybe-Teilnehmer — nur markieren wenn
	// wirklich jemand erreicht wurde (sonst bleibt's pending und ein
	// spaeteres RSVP kriegt die Erinnerung noch).
	if evs, err := r.st.PendingReminders(now); err == nil {
		for _, e := range evs {
			if r.sendReminders(&e) {
				r.st.MarkReminded(e.ID)
			}
		}
	}

	// 2) Temp-Channels anlegen (lead vor Start)
	if evs, err := r.st.DueTempChannels(now, tempChannelLead); err == nil {
		for _, e := range evs {
			cid, err := r.sync.CreateTempChannel(&e)
			if err != nil {
				r.log.Warn("temp channel fehlgeschlagen",
					"event", e.ID, "err", err)
				continue
			}
			r.st.SetChannelCid(e.ID, cid)
			r.log.Info("temp channel angelegt",
				"event", e.ID, "cid", cid)
		}
	}

	// 3) Abgelaufene Temp-Channels entfernen
	if evs, err := r.st.ExpiredTempChannels(now, tempChannelGrace); err == nil {
		for _, e := range evs {
			r.sync.DeleteTempChannel(e.ChannelCid)
			r.st.ClearChannelCid(e.ID)
			r.log.Info("temp channel entfernt",
				"event", e.ID, "cid", e.ChannelCid)
		}
	}

	// 4) Start erreicht → Zugesagte per Poke in den Event-Channel rufen
	if evs, err := r.st.StartingEvents(now); err == nil {
		for _, e := range evs {
			r.pokeAttendees(&e)
			r.st.MarkPoked(e.ID)
		}
	}

	// 5) Laufende Events: Anwesenheit im Temp-Channel markieren
	if evs, err := r.st.RunningEvents(now); err == nil {
		for _, e := range evs {
			r.markAttended(&e)
		}
	}
}

// pokeAttendees poked alle bestaetigten Zusagen (GC "Invite to group").
func (r *Reminder) pokeAttendees(e *store.Event) {
	rsvps, err := r.st.ListRSVPs(e.ID)
	if err != nil {
		return
	}
	text := i18n.T(r.lang(), "poke", e.ID, e.Title)
	online := r.onlineUsers()
	sent := false
	for _, rv := range rsvps {
		if rv.State != "yes" || rv.Status != "confirmed" {
			continue
		}
		u, ok := online[rv.Cldbid]
		if !ok {
			continue
		}
		res := r.q.Exec((&query.Command{Name: "clientpoke"}).
			P("clid", u.clid).P("msg", text))
		sent = sent || res.OK
	}
	if sent {
		r.log.Info("invite-pokes verschickt", "event", e.ID)
	}
}

// markAttended setzt attended=1 fuer Anmeldungen, die im Event-
// Temp-Channel stehen (clientlist → channel_id).
func (r *Reminder) markAttended(e *store.Event) {
	// -uid wie onlineClids: ohne Flag kann client_database_id
	// fehlen → attended wuerde nie gesetzt.
	res := r.q.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !res.OK {
		return
	}
	inChan := map[string]bool{}
	for _, row := range res.Rows {
		if row["client_type"] == "1" {
			continue
		}
		if row["cid"] == fmt.Sprint(e.ChannelCid) {
			inChan[row["client_database_id"]] = true
		}
	}
	rsvps, err := r.st.ListRSVPs(e.ID)
	if err != nil {
		return
	}
	for _, rv := range rsvps {
		if !rv.Attended && inChan[rv.Cldbid] {
			r.st.MarkAttended(e.ID, rv.Cldbid)
		}
	}
}

// sendReminders benachrichtigt alle yes/maybe-Teilnehmer per PM
// (cldbid → online-clid via clientlist; wer offline ist, kriegt
// eine Offline-Message via messagesend). true = mind. 1 Empfaenger.
func (r *Reminder) sendReminders(e *store.Event) bool {
	rsvps, err := r.st.ListRSVPs(e.ID)
	if err != nil {
		return false
	}
	text := i18n.T(r.lang(), "reminder", e.ID, e.Title, e.RemindMin,
		time.Unix(e.StartTS, 0).Format("15:04"))
	online := r.onlineUsers()
	sent := false
	for _, rv := range rsvps {
		// Abgelehnte/wartende Anmeldungen nicht erinnern
		if rv.State == "no" || rv.Status == "denied" ||
			rv.Status == "pending" {
			continue
		}
		msg := text
		if u, ok := online[rv.Cldbid]; ok {
			// Online: sgs aus dem clientlist-Block → die erzeugte
			// Web-Session behaelt Planner-/Admin-Rechte.
			if r.Links != nil {
				if l3 := r.Links.ActionLinks(rv.Cldbid, rv.Name,
					splitCSV(u.sgs), e.ID); l3 != nil {
					msg += "\n" + i18n.T(r.lang(), "reminder.links",
						l3["yes"], l3["maybe"], l3["no"])
				}
			}
			res := r.q.Exec((&query.Command{Name: "sendtextmessage"}).
				P("targetmode", "1").
				P("target", u.clid).
				P("msg", msg))
			sent = sent || res.OK
		} else {
			// Offline: messagesend braucht die UNIQUE-ID (cluid),
			// nicht die numerische cldbid → per clientdbinfo holen
			uid := r.cluidOf(rv.Cldbid)
			if uid == "" {
				continue
			}
			if r.Links != nil {
				// sgs unbekannt (offline) → Member-Session; Rechte-
				// Nutzer loggen sich ueber !kalender neu ein.
				if l3 := r.Links.ActionLinks(rv.Cldbid, rv.Name,
					nil, e.ID); l3 != nil {
					msg += "\n" + i18n.T(r.lang(), "reminder.links",
						l3["yes"], l3["maybe"], l3["no"])
				}
			}
			res := r.q.Exec((&query.Command{Name: "messagesend"}).
				P("cluid", uid).
				P("subject", fmt.Sprintf("%s: %s",
					i18n.T(r.lang(), "ui.brand"), e.Title)).
				P("message", msg))
			sent = sent || res.OK
		}
	}
	return sent
}

// onlineUser = clid + servergroups eines online Clients.
type onlineUser struct {
	clid string
	sgs  string // csv
}

// onlineUsers mappt cldbid → clid+sgs der online Clients
// (-uid fuer cldbid, -groups fuer die Rechte der Aktions-Session).
func (r *Reminder) onlineUsers() map[string]onlineUser {
	r2 := r.q.Exec((&query.Command{Name: "clientlist"}).
		F("-uid").F("-groups"))
	out := map[string]onlineUser{}
	if !r2.OK {
		return out
	}
	for _, row := range r2.Rows {
		if row["client_type"] == "1" {
			continue // Query-Clients ueberspringen
		}
		out[row["client_database_id"]] = onlineUser{
			clid: row["clid"], sgs: row["client_servergroups"]}
	}
	return out
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		out = append(out, p)
	}
	return out
}

// cluidOf loest cldbid → client_unique_identifier via clientdbinfo.
func (r *Reminder) cluidOf(cldbid string) string {
	res := r.q.Exec((&query.Command{Name: "clientdbinfo"}).
		P("cldbid", cldbid))
	if !res.OK || len(res.Rows) == 0 {
		return ""
	}
	return res.Rows[0]["client_unique_identifier"]
}
