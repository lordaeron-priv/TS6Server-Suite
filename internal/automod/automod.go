// Package automod = Nachtwaechter-Modul (features.automod):
//
//   - Raid-Detektor: gewichtete Join-Rate im Sliding-Window →
//     Alarm an online Admins (PM + One-Click-Link), Audit-Zeile,
//     markierte Joiner-Menge fuer Batch-Aktionen auf /automod.
//     Schlafende Versicherung: mit Server-PW fast nie relevant,
//     bei PW-Leak/Public-Server die schnellste Reaktion.
//   - Muted-Gruppe: servergroupaddclient auf sgid mit
//     talk_power=0; !mute/!unmute/!muted + Web-Buttons +
//     Auto-Unmute-Ticker (mutes-Tabelle).
//   - Flood-/Wort-Konsequenz (schlank): der Server-Antiflood
//     drosselt schon — hier zaehlt nur die Wiederholer-Regel:
//     Warn-PM → erneut im Fenster → Auto-Mute. Sichtbarkeit:
//     nur was der Bot sieht (Home-Channel-Chat, PMs an ihn,
//     Server-Chat); PMs zwischen Usern sind unsichtbar.
package automod

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// Resolver = Session-Fassade (Exec, PMs, Channel-Posts, Gruppen).
type Resolver interface {
	Exec(c *query.Command) query.Result
	ClientDBID(clid string) (cldbid, nick string, sgs []string,
		ctype string)
	SendPM(clid, msg string) query.Result
	PostToChannel(cid string, lines []string) int
	ChannelCid(name string) string
	ServerGroupAddClient(sgid, cldbid string) query.Result
	ServerGroupDelClient(sgid, cldbid string) query.Result
	SelfClid() string
	HomeCid() string
}

// AuditSink = audit.Service.Log (nil-tolerant verdrahtet).
type AuditSink interface {
	Log(kind, actorCldbid, actorNick, targetCldbid, targetNick,
		detail string)
}

// AdminLinker mintet Admin-Login-Links (bot.AdminLink) fuer die
// Alarm-PMs — ein Klick vom TS direkt auf /automod.
type AdminLinker interface {
	AdminLink(cldbid, nick string, sgs []string, next string) string
}

// Flagged = ein markierter Joiner der letzten Raid-Welle
// (Batch-Ziel: kick/ban auf /automod).
type Flagged struct {
	Clid   string
	Cldbid string
	UID    string
	Nick   string
	Known  bool // in welcomed → Mitglied/Regular (kein Fremder)
	TS     int64
}

type joinEvt struct {
	ts    time.Time
	score float64
	fl    Flagged
}

// Service = automod-Zustand + Handler.
type Service struct {
	cfg *config.Runtime
	st  *store.Store
	res Resolver
	log *slog.Logger
	// connectedAt = Session-Connect (enterview-Snapshot-Grace,
	// gleiche Semantik wie audit.connectGrace).
	connectedAt func() time.Time
	Audit       AuditSink   // nil = kein Log
	Links       AdminLinker // nil = Alarm-PMs ohne Link

	mu        sync.Mutex
	joins     []joinEvt
	flagged   []Flagged
	lastAlarm time.Time
	msgs      map[string][]time.Time // clid → Msg-Timestamps
	warned    map[string]time.Time   // clid → letzte Warnung
	saSgid    string                 // gecachte "Server Admin"-sgid
}

func New(cfg *config.Runtime, st *store.Store, res Resolver,
	log *slog.Logger, connectedAt func() time.Time) *Service {
	return &Service{cfg: cfg, st: st, res: res, log: log,
		connectedAt: connectedAt,
		msgs:        map[string][]time.Time{},
		warned:      map[string]time.Time{}}
}

// connectGrace = Fenster nach Connect, in dem enterviews der
// View-Fill-Snapshot sind (wie audit.connectGrace).
const connectGrace = 3 * time.Second

// alarmCooldown = Mindestabstand zwischen Alarm-PMs — die Welle
// laeuft weiter, ohne Admins zuzuspamen.
const alarmCooldown = 5 * time.Minute

// raidActive = wie lange nach einem Alarm neue Joiner noch dem
// markierten Set zugeschlagen werden (Trickle-Raid: der Set
// waere sonst nur der Alarm-Zeitpunkt).
const raidActive = 10 * time.Minute

// ---------- Raid-Detektor ----------

// OnEnter = notifycliententerview: gewichteter Join-Zaehler.
func (s *Service) OnEnter(props map[string]string) {
	clid := props["clid"]
	if clid == "" || clid == s.res.SelfClid() ||
		props["client_type"] == "1" {
		return
	}
	if s.connectedAt != nil {
		if t := s.connectedAt(); !t.IsZero() &&
			time.Since(t) < connectGrace {
			return // View-Fill-Snapshot nach (Re-)Connect
		}
	}
	cldbid := props["client_database_id"]
	nick := props["client_nickname"]
	uid := props["client_unique_identifier"]
	if cldbid == "" || nick == "" {
		if db, n, _, ct := s.res.ClientDBID(clid); db != "" || n != "" {
			if cldbid == "" {
				cldbid = db
			}
			if nick == "" {
				nick = n
			}
			if ct == "1" {
				return
			}
		}
	}
	// "Bekannt" = wurde schon mal begruesst → Regular/Mitglied;
	// Fremde tragen die volle Raid-Signatur.
	_, known := s.st.WelcomedAt(cldbid)
	c := s.cfg.Snapshot().AutoMod
	score := 1.0
	if known {
		score = float64(c.KnownFactor) / 100.0
	}
	fl := Flagged{Clid: clid, Cldbid: cldbid, UID: uid,
		Nick: nick, Known: known, TS: time.Now().Unix()}

	s.mu.Lock()
	now := time.Now()
	win := time.Duration(c.RaidWindow) * time.Second
	// Fenster rotieren
	cut := 0
	for cut < len(s.joins) && now.Sub(s.joins[cut].ts) > win {
		cut++
	}
	s.joins = append(s.joins[cut:], joinEvt{ts: now, score: score, fl: fl})
	sum := 0.0
	for _, j := range s.joins {
		sum += j.score
	}
	// Laeuft ein Alarm-Modus? → unbekannte Joiner dem Set
	// zuschlagen (bekannte Member gehoeren nie in ein
	// Kick/Ban-Set — Trickle-Raid faengt sonst eigene Leute).
	if !known && !s.lastAlarm.IsZero() &&
		now.Sub(s.lastAlarm) < raidActive {
		found := false
		for i := range s.flagged {
			if s.flagged[i].Clid == fl.Clid {
				found = true
			}
		}
		if !found {
			s.flagged = append(s.flagged, fl)
		}
	}
	fire := sum >= float64(c.RaidJoins) &&
		(now.Sub(s.lastAlarm) >= alarmCooldown || s.lastAlarm.IsZero())
	var flagged []Flagged
	if fire {
		s.lastAlarm = now
		s.flagged = nil
		for _, j := range s.joins {
			if !j.fl.Known {
				s.flagged = append(s.flagged, j.fl)
			}
		}
		flagged = append([]Flagged(nil), s.flagged...)
	}
	s.mu.Unlock()

	if fire {
		s.alarm(sum, flagged)
	}
}

// WindowLoad = aktueller gewichteter Join-Stand (Status-Anzeige).
func (s *Service) WindowLoad() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	win := time.Duration(
		s.cfg.Snapshot().AutoMod.RaidWindow) * time.Second
	sum := 0.0
	for _, j := range s.joins {
		if time.Since(j.ts) <= win {
			sum += j.score
		}
	}
	return sum
}

// Flagged = markierte Joiner der letzten Welle (Kopie).
func (s *Service) Flagged() []Flagged {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Flagged(nil), s.flagged...)
}

// LastAlarm = Zeitpunkt des letzten Alarms (Zero wenn noch nie).
func (s *Service) LastAlarm() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAlarm
}

// alarm feuert: Admin-PMs (One-Click), Audit, Log.
func (s *Service) alarm(score float64, flagged []Flagged) {
	c := s.cfg.Snapshot().AutoMod
	unknown := 0
	for _, f := range flagged {
		if !f.Known {
			unknown++
		}
	}
	l := s.cfg.Snapshot().Bot.Lang
	win := strconv.Itoa(c.RaidWindow)
	if s.Audit != nil {
		s.Audit.Log("raid", "", "", "", "",
			fmt.Sprintf("score=%.1f joins=%d unknown=%d",
				score, len(flagged), unknown))
	}
	s.log.Warn("raid-verdacht", "score", fmt.Sprintf("%.1f", score),
		"joins", len(flagged), "unknown", unknown)
	// Online-Admins: clientlist mit Gruppen → IsAdmin ODER
	// TS-Servergruppe "Server Admin".
	saSg := s.serverAdminSgid()
	r := s.res.Exec((&query.Command{Name: "clientlist"}).
		F("-uid").F("-groups"))
	if !r.OK {
		return
	}
	sent := map[string]bool{}
	for _, row := range r.Rows {
		if row["client_type"] == "1" {
			continue
		}
		cldbid := row["client_database_id"]
		sgs := splitList(row["client_servergroups"])
		isSA := saSg != "" && inSlice(sgs, saSg)
		if !s.cfg.Snapshot().IsAdmin(cldbid, sgs) && !isSA {
			continue
		}
		if sent[cldbid] {
			continue
		}
		sent[cldbid] = true
		link := ""
		if s.Links != nil {
			link = s.Links.AdminLink(cldbid,
				row["client_nickname"], sgs, "/automod")
		}
		s.res.SendPM(row["clid"], i18n.T(l, "am.raid_pm",
			len(flagged), win, unknown, link))
	}
}

// serverAdminSgid = sgid der TS-Gruppe "Server Admin" (lazy,
// gecacht — erfolgreiche Aufloesung bleibt, ein Fehler retried
// beim naechsten Aufruf). Vorher: servergrouplist-Exec pro
// Gate-Check — auch pro unberechtigtem !mute-Versuch.
func (s *Service) serverAdminSgid() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saSgid != "" {
		return s.saSgid
	}
	r := s.res.Exec(query.Raw("servergrouplist"))
	if !r.OK {
		return ""
	}
	for _, row := range r.Rows {
		if strings.EqualFold(row["name"], "server admin") {
			s.saSgid = row["sgid"]
			return s.saSgid
		}
	}
	return ""
}

// ---------- Moderation: Mute ----------

// Mute schaltet <cldbid> in die Muted-Gruppe (minutes<=0 →
// automod.mute_min). actor = Ausloeser ("" = automod selbst).
func (s *Service) Mute(cldbid, nick string, minutes int,
	reason, actorCldbid, actorNick string) error {
	c := s.cfg.Snapshot().AutoMod
	if c.MutedGroup == 0 {
		return fmt.Errorf("muted_group nicht konfiguriert")
	}
	if cldbid == "" {
		return fmt.Errorf("keine cldbid")
	}
	if minutes <= 0 {
		minutes = c.MuteMin
	}
	sgid := strconv.Itoa(c.MutedGroup)
	if r := s.res.ServerGroupAddClient(sgid, cldbid); !r.OK &&
		!strings.Contains(r.Message, "already member") {
		return fmt.Errorf("servergroupaddclient: %s", r.Message)
	}
	until := time.Now().Add(time.Duration(minutes) * time.Minute).Unix()
	if err := s.st.MuteAdd(&store.Mute{Cldbid: cldbid, Nick: nick,
		Until: until, Reason: reason,
		ActorCldbid: actorCldbid, ActorNick: actorNick,
		TS: time.Now().Unix()}); err != nil {
		return err
	}
	if s.Audit != nil {
		s.Audit.Log("mute", actorCldbid, actorNick, cldbid, nick,
			fmt.Sprintf("%dmin %s", minutes, reason))
	}
	l := s.cfg.Snapshot().Bot.Lang
	s.pmCldbid(cldbid, i18n.T(l, "am.mute.you",
		minutes, reason))
	return nil
}

// Unmute hebt die Sperre auf (Gruppe weg + Tabellenzeile).
func (s *Service) Unmute(cldbid, actorCldbid, actorNick string) error {
	c := s.cfg.Snapshot().AutoMod
	if c.MutedGroup != 0 {
		sgid := strconv.Itoa(c.MutedGroup)
		if r := s.res.ServerGroupDelClient(sgid, cldbid); !r.OK &&
			!strings.Contains(r.Message, "empty group") &&
			!strings.Contains(r.Message, "not member") {
			return fmt.Errorf("servergroupdelclient: %s", r.Message)
		}
	}
	muted := false
	for _, m := range s.st.MuteList() {
		if m.Cldbid == cldbid {
			muted = true
		}
	}
	if !muted {
		return fmt.Errorf("nicht stumm geschaltet")
	}
	if err := s.st.MuteDel(cldbid); err != nil {
		return err
	}
	if s.Audit != nil {
		s.Audit.Log("unmute", actorCldbid, actorNick, cldbid, "", "")
	}
	l := s.cfg.Snapshot().Bot.Lang
	s.pmCldbid(cldbid, i18n.T(l, "am.unmute.you"))
	return nil
}

// Muted = aktuelle Mute-Liste (fuer !muted + /automod).
func (s *Service) Muted() []store.Mute { return s.st.MuteList() }

// pmCldbid schickt eine PM, wenn der User online ist.
func (s *Service) pmCldbid(cldbid, msg string) {
	r := s.res.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !r.OK {
		return
	}
	for _, row := range r.Rows {
		if row["client_type"] != "1" &&
			row["client_database_id"] == cldbid {
			s.res.SendPM(row["clid"], msg)
			return
		}
	}
}

// Run = Auto-Unmute-Ticker (blockierend, ctx bricht ab).
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, m := range s.st.MutesDue(time.Now().Unix()) {
				if err := s.Unmute(m.Cldbid, "", ""); err != nil {
					s.log.Warn("auto-unmute", "cldbid",
						m.Cldbid, "err", err)
				}
			}
			s.sweepMaps()
		}
	}
}

// sweepMaps raeumt veraltete Flood-/Warn-Eintraege ab (User, die
// aufhoeren zu tippen, hinterlassen sonst Standleichen — die Maps
// wuechsen sonst mit der Session-Laufzeit).
func (s *Service) sweepMaps() {
	c := s.cfg.Snapshot().AutoMod
	win := time.Duration(c.FloodWindow)*time.Second + time.Minute
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for clid, ts := range s.msgs {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > win {
			delete(s.msgs, clid)
		}
	}
	for clid, t := range s.warned {
		if now.Sub(t) > win {
			delete(s.warned, clid)
		}
	}
}

// ---------- Batch-Aktionen (Raid-Set) ----------

// onlineNow = clid → (cldbid, uid) zum Batch-Zeitpunkt —
// clid-Reuse-Schutz: ein markierter clid kann inzwischen ein
// anderer Client sein.
func (s *Service) onlineNow() map[string][2]string {
	m := map[string][2]string{}
	r := s.res.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !r.OK {
		return m
	}
	for _, row := range r.Rows {
		if row["client_type"] == "1" {
			continue
		}
		m[row["clid"]] = [2]string{row["client_database_id"],
			row["client_unique_identifier"]}
	}
	return m
}

// KickFlagged kickt alle markierten Joiner, die noch online sind
// UND noch dieselbe Identitaet am clid haben.
func (s *Service) KickFlagged(actorCldbid, actorNick string) int {
	n := 0
	now := s.onlineNow()
	for _, f := range s.Flagged() {
		cur, ok := now[f.Clid]
		if !ok || cur[0] != f.Cldbid {
			continue // weg oder clid inzwischen anderer Client
		}
		r := s.res.Exec((&query.Command{Name: "clientkick"}).
			P("clid", f.Clid).P("reasonid", "5").
			P("reasonmsg", "raid"))
		if r.OK {
			n++
		}
	}
	if s.Audit != nil {
		s.Audit.Log("modact", actorCldbid, actorNick, "", "",
			fmt.Sprintf("batch_kick n=%d", n))
	}
	return n
}

// BanFlagged bannt alle markierten Joiner per UID (permanent).
// UID-Bans greifen auch fuer bereits weggeklickte Joiner — die
// UID ist die Identitaet, der gespeicherte clid wird nicht
// mehr benoetigt (ausser als UID-Fallback, dann mit
// clid-Reuse-Check).
func (s *Service) BanFlagged(actorCldbid, actorNick string) int {
	n := 0
	now := s.onlineNow()
	for _, f := range s.Flagged() {
		uid := f.UID
		if uid == "" {
			cur, ok := now[f.Clid]
			if !ok || cur[0] != f.Cldbid {
				continue
			}
			uid = cur[1]
		}
		if uid == "" {
			continue
		}
		r := s.res.Exec((&query.Command{Name: "banadd"}).
			P("uid", uid).P("time", "0").
			P("banreason", "raid"))
		if r.OK {
			n++
		}
	}
	if s.Audit != nil {
		s.Audit.Log("modact", actorCldbid, actorNick, "", "",
			fmt.Sprintf("batch_ban n=%d", n))
	}
	return n
}

// ---------- Flood-/Wort-Konsequenz (sichtbare Flaechen) ----------

// OnText = notifytextmessage: Zaehlt Msgs pro clid + Wortfilter.
// Laueft ZUSAETZLICH zu bot.HandleTextMessage (gleiche Notifies).
func (s *Service) OnText(props map[string]string) {
	clid := props["invokerid"]
	if clid == "" || clid == s.res.SelfClid() {
		return
	}
	c := s.cfg.Snapshot().AutoMod
	msg := strings.TrimSpace(props["msg"])
	wordHit := false
	if words := splitWords(c.Words); len(words) > 0 {
		lm := strings.ToLower(msg)
		for _, w := range words {
			if strings.Contains(lm, w) {
				wordHit = true
				break
			}
		}
	}
	win := time.Duration(c.FloodWindow) * time.Second
	s.mu.Lock()
	now := time.Now()
	ts := s.msgs[clid]
	cut := 0
	for cut < len(ts) && now.Sub(ts[cut]) > win {
		cut++
	}
	ts = append(ts[cut:], now)
	s.msgs[clid] = ts
	flood := len(ts) > c.FloodMsgs
	recentWarn := !s.warned[clid].IsZero() && now.Sub(s.warned[clid]) < win
	s.mu.Unlock()

	if !flood && !wordHit {
		return
	}
	if recentWarn {
		// Wiederholer im selben Fenster → Auto-Mute. Identitaet
		// erst hier aufloesen (clientinfo nur bei Verstoss).
		db, n, sgs, _ := s.res.ClientDBID(clid)
		if db == "" {
			return
		}
		// Admins/Server-Admins nie auto-muten.
		if s.cfg.Snapshot().IsAdmin(db, sgs) ||
			inSlice(sgs, s.serverAdminSgid()) {
			return
		}
		// Schon stumm → nicht erneut warnen/muten (Dup-Audit).
		for _, m := range s.Muted() {
			if m.Cldbid == db {
				return
			}
		}
		reason := "flood"
		if wordHit {
			reason = "wordfilter"
		}
		s.mu.Lock()
		delete(s.warned, clid)
		s.mu.Unlock()
		if err := s.Mute(db, n, 0, reason, "", "automod"); err != nil {
			s.log.Warn("auto-mute", "cldbid", db, "err", err)
		}
		return
	}
	s.mu.Lock()
	s.warned[clid] = now
	s.mu.Unlock()
	l := s.cfg.Snapshot().Bot.Lang
	key := "am.warn.flood"
	if wordHit && !flood {
		key = "am.warn.words"
	}
	s.res.SendPM(clid, i18n.T(l, key))
}

func splitWords(csv string) []string {
	var out []string
	for _, w := range strings.Split(csv, ",") {
		if w = strings.ToLower(strings.TrimSpace(w)); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// ---------- Chat-Kommandos ----------

// CmdHook = bot.Hook fuer !mute/!unmute/!muted (Mod-Gate:
// calendar.admins ODER TS-Servergruppe "Server Admin").
func (s *Service) CmdHook(clid, cldbid, nick string, sgs []string,
	cmd string, args []string, replyFn func(string)) bool {
	switch cmd {
	case "mute", "unmute", "muted":
	default:
		return false
	}
	l := s.cfg.Snapshot().Bot.Lang
	if !s.cfg.Snapshot().IsAdmin(cldbid, sgs) &&
		!inSlice(sgs, s.serverAdminSgid()) {
		replyFn(i18n.T(l, "admin_only"))
		return true
	}
	switch cmd {
	case "muted":
		list := s.Muted()
		if len(list) == 0 {
			replyFn(i18n.T(l, "am.muted.none"))
			return true
		}
		for _, m := range list {
			until := "∞"
			if m.Until > 0 {
				until = time.Unix(m.Until, 0).Format("02.01. 15:04")
			}
			replyFn(i18n.T(l, "am.muted.line", m.Nick, m.Cldbid,
				until, m.Reason))
		}
	case "mute":
		if len(args) < 1 {
			replyFn(i18n.T(l, "am.usage.mute"))
			return true
		}
		mins := 0
		rest := args[1:]
		if len(rest) > 0 {
			if n, err := strconv.Atoi(rest[0]); err == nil {
				mins, rest = n, rest[1:]
			}
		}
		reason := strings.Join(rest, " ")
		db, n, err := s.resolveUser(args[0])
		if err != nil {
			replyFn(i18n.T(l, "am.nouser", args[0]))
			return true
		}
		if err := s.Mute(db, n, mins, reason, cldbid, nick); err != nil {
			replyFn(i18n.T(l, "am.err", err.Error()))
			return true
		}
		replyFn(i18n.T(l, "am.muted", n))
	case "unmute":
		if len(args) < 1 {
			replyFn(i18n.T(l, "am.usage.unmute"))
			return true
		}
		db, _, err := s.resolveUser(args[0])
		if err != nil {
			replyFn(i18n.T(l, "am.nouser", args[0]))
			return true
		}
		if err := s.Unmute(db, cldbid, nick); err != nil {
			replyFn(i18n.T(l, "am.err", err.Error()))
			return true
		}
		replyFn(i18n.T(l, "am.unmuted"))
	}
	return true
}

// resolveUser loest <nick|cldbid> → cldbid+nick. Zahl = cldbid
// (offline-faehig); sonst clientlist-Nick-Match (exakt, dann
// Substring, Case-insensitive).
func (s *Service) resolveUser(arg string) (cldbid, nick string,
	err error) {
	if _, err := strconv.Atoi(arg); err == nil {
		return arg, arg, nil // cldbid direkt — nick = cldbid als Fallback
	}
	r := s.res.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !r.OK {
		return "", "", fmt.Errorf("clientlist: %s", r.Message)
	}
	la := strings.ToLower(arg)
	sub := ""
	for _, row := range r.Rows {
		if row["client_type"] == "1" {
			continue
		}
		n := row["client_nickname"]
		if strings.EqualFold(n, arg) {
			return row["client_database_id"], n, nil
		}
		if strings.Contains(strings.ToLower(n), la) && sub == "" {
			sub = n
			cldbid = row["client_database_id"]
		}
	}
	if sub != "" {
		return cldbid, sub, nil
	}
	return "", "", fmt.Errorf("nicht gefunden")
}

func inSlice(list []string, v string) bool {
	if v == "" {
		return false
	}
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		out = append(out, p)
	}
	return out
}
