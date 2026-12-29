// Package audit = append-only Event-Log des Servers: Join/Leave/
// Kick/Ban/Move + Channel-Events aus den servernotify-Stroemen,
// dazu Suite-interne Aktionen (member-Grants via onboard).
// Anzeige: /audit im Web-UI (Admin-Gate) + CSV/JSON-Export.
// Aktiv ueber features.audit.
//
// leftview/moved-Notifies liefern je nach Server-Version keine
// Nick/cldbid des Targets → kleiner Identitaets-Cache aus den
// enterview-Props (gebunden an Online-User, also O(user)).
package audit

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// Resolver = Session-Fassade fuer clientinfo-/clientlist-
// Nachschlag + Feed-Posts (Begruessungs-enterviews liefern je
// nach Server-Version keine nick/cldbid-Props).
type Resolver interface {
	Exec(c *query.Command) query.Result
	ClientDBID(clid string) (cldbid, nick string, sgs []string,
		ctype string)
	PostToChannel(cid string, lines []string) int
	ChannelCid(name string) string
}

// Service sammelt Notify-Events in die audit_events-Tabelle.
type Service struct {
	cfg *config.Runtime
	st  *store.Store
	log *slog.Logger
	// connectedAt = Session-Connect-Zeitpunkt — Filter fuer den
	// enterview-Snapshot-Burst nach servernotifyregister (gleiche
	// Semantik wie onboard.connectGrace).
	connectedAt func() time.Time
	res         Resolver
	mu          sync.Mutex
	// seen: clid → Identitaet (enterview), leert bei leftview.
	seen map[string]ident
	// feed: lazy aufgeloeste cid des Audit-Feed-Channels.
	fcid   string
	fcidMu sync.Mutex
}

type ident struct {
	cldbid, nick, ctype string
}

// Kind-Konstanten (DB + i18n-Namespace "au.<kind>").
const (
	Join        = "join"
	Leave       = "leave"
	Timeout     = "timeout"
	KickChannel = "kick_channel"
	Kick        = "kick"
	Ban         = "ban"
	Move        = "move"
	ChanCreate  = "chan_create"
	ChanEdit    = "chan_edit"
	ChanDelete  = "chan_delete"
	ChanMove    = "chan_move"
	ServerEdit  = "serveredit"
	Grant       = "grant"
	MemberKey   = "memberkey"
	Vouch       = "vouch"
	Raid        = "raid"   // automod: Raid-Alarm
	Mute        = "mute"   // automod: Stummschaltung
	Unmute      = "unmute" // automod: Aufhebung
	ModAct      = "modact" // automod: Batch-Aktion (kick/ban-Set)
)

// Kinds = alle bekannten kinds (Filter-Dropdown der Web-Seite).
var Kinds = []string{Join, Leave, Timeout, KickChannel, Kick, Ban,
	Move, ChanCreate, ChanEdit, ChanDelete, ChanMove, ServerEdit,
	Grant, MemberKey, Vouch, Raid, Mute, Unmute, ModAct}

func New(cfg *config.Runtime, st *store.Store,
	log *slog.Logger, connectedAt func() time.Time,
	res Resolver) *Service {
	s := &Service{cfg: cfg, st: st, log: log,
		connectedAt: connectedAt, res: res,
		seen: map[string]ident{}}
	if d := cfg.Snapshot().Audit.RetentionDays; d > 0 {
		n, err := st.AuditPrune(time.Duration(d) * 24 * time.Hour)
		if err != nil {
			log.Warn("audit: prune", "err", err)
		} else if n > 0 {
			log.Info("audit gepurged", "rows", n)
		}
	}
	return s
}

// Seed fuellt den Identitaets-Cache per clientlist — einmalig
// nach (Re-)Connect (ConnectedFunc). Grund: der enterview-Burst
// kommt AN, bevor die Session Execs annimmt → per-enterview-
// Aufloesung schlaegt dort fehl und der Cache bliebe leer.
func (s *Service) Seed() {
	if s.res == nil {
		return
	}
	r := s.res.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !r.OK {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Ersetzen statt mergen: nach Reconnect sind alte clids stale
	// (Server vergibt sie neu → sonst falsche Nick-Aufloesung).
	s.seen = map[string]ident{}
	for _, row := range r.Rows {
		if row["clid"] == "" {
			continue
		}
		s.seen[row["clid"]] = ident{
			cldbid: row["client_database_id"],
			nick:   row["client_nickname"],
			ctype:  row["client_type"],
		}
	}
}

// Log = Suite-interne Aktionen ins Log (onboard-Grants o.ae.).
// Bei konfiguriertem feed_channel werden admin-relevante kinds
// zusaetzlich als Zeile in den Channel gepostet (Discord-Mod-Log).
func (s *Service) Log(kind, actorCldbid, actorNick,
	targetCldbid, targetNick, detail string) {
	if err := s.st.AuditAdd(kind, actorCldbid, actorNick,
		targetCldbid, targetNick, detail); err != nil {
		s.log.Warn("audit: add", "err", err)
	}
	s.feed(kind, actorNick, targetNick, detail)
}

// feedKindsDefault = admin-relevante kinds fuer den Feed-Channel
// (join/leave/move waeren Rauschen); feed_kinds-Config ueberschreibt.
var feedKindsDefault = map[string]bool{
	KickChannel: true, Kick: true, Ban: true,
	ChanCreate: true, ChanEdit: true, ChanDelete: true,
	ChanMove: true, ServerEdit: true,
	Grant: true, MemberKey: true, Vouch: true,
	Raid: true, Mute: true, Unmute: true, ModAct: true,
}

// feed postet eine formatierte Zeile in den Feed-Channel, wenn
// der kind im aktiven Set ist.
func (s *Service) feed(kind, actorNick, targetNick, detail string) {
	o := s.cfg.Snapshot().Audit
	if o.FeedChannel == "" || !s.feedKind(kind, o.FeedKinds) {
		return
	}
	cid := s.feedCid()
	if cid == "" {
		return
	}
	l := s.cfg.Snapshot().Bot.Lang
	actor := actorNick
	if actor == "" {
		actor = "-"
	}
	target := targetNick
	if target == "" {
		target = "-"
	}
	if detail != "" {
		detail = " — " + detail
	}
	if s.res.PostToChannel(cid, []string{i18n.T(l, "au.feed",
		i18n.T(l, "au."+kind), nickEsc(actor), nickEsc(target),
		nickEsc(detail))}) == 0 {
		// Vermutlich Channel geloescht → gecachte cid verwerfen,
		// naechstes Event loest neu auf (Channel evtl. neu angelegt).
		s.fcidMu.Lock()
		s.fcid = ""
		s.fcidMu.Unlock()
	}
}

// feedKind: kind im aktiven Set? feed_kinds (csv) ersetzt Default.
func (s *Service) feedKind(kind, csvKinds string) bool {
	if csvKinds == "" {
		return feedKindsDefault[kind]
	}
	for _, k := range strings.Split(csvKinds, ",") {
		if strings.TrimSpace(k) == kind {
			return true
		}
	}
	return false
}

// feedCid loest den Feed-Channel einmalig auf.
func (s *Service) feedCid() string {
	s.fcidMu.Lock()
	defer s.fcidMu.Unlock()
	if s.fcid == "" {
		s.fcid = s.res.ChannelCid(
			s.cfg.Snapshot().Audit.FeedChannel)
		if s.fcid == "" {
			s.log.Warn("audit: feed-channel nicht gefunden",
				"channel", s.cfg.Snapshot().Audit.FeedChannel)
		}
	}
	return s.fcid
}

var auditEsc = strings.NewReplacer(
	"[", "(", "]", ")", "\n", " ", "\r", " ")

func nickEsc(s string) string { return auditEsc.Replace(s) }

// CmdHook = bot.Hook fuer "!audit [kind|suche]" — Admin-Pull
// direkt im Client (letzte 10 Eintraege als PM).
func (s *Service) CmdHook(clid, cldbid, nick string, sgs []string,
	cmd string, args []string, replyFn func(string)) bool {
	if cmd != "audit" {
		return false
	}
	l := s.cfg.Snapshot().Bot.Lang
	if !s.cfg.Snapshot().IsAdmin(cldbid, sgs) {
		replyFn(i18n.T(l, "admin_only"))
		return true
	}
	kind := ""
	q := ""
	if len(args) > 0 {
		for _, k := range Kinds {
			if args[0] == k {
				kind = k
				args = args[1:]
				break
			}
		}
		q = strings.Join(args, " ")
	}
	evs := s.st.AuditList(kind, q, 10, 0)
	if len(evs) == 0 {
		replyFn(i18n.T(l, "au.empty"))
		return true
	}
	for _, e := range evs {
		actor := e.ActorNick
		if actor == "" {
			actor = "-"
		}
		target := e.TargetNick
		if target == "" {
			target = "-"
		}
		line := i18n.T(l, "au.line",
			time.Unix(e.TS, 0).Format("02.01. 15:04"),
			i18n.T(l, "au."+e.Kind), actor, target)
		if e.Detail != "" {
			line += " — " + e.Detail
		}
		replyFn(line)
	}
	return true
}

// ---------- Notify-Handler (laufen in dispatchNotify-Goroutine) ----------

// connectGrace = Fenster nach Session-Connect, in dem enterviews
// der View-Fill-Snapshot sind (alle bereits-online User "joinen").
const connectGrace = 3 * time.Second

// OnEnter = notifycliententerview: User joined.
func (s *Service) OnEnter(props map[string]string) {
	clid := props["clid"]
	id := ident{cldbid: props["client_database_id"],
		nick: props["client_nickname"], ctype: props["client_type"]}
	// Burst-/reduzierte Props: clientinfo nachladen (Client ist
	// online — leftview waere zu spaet).
	if s.res != nil &&
		(id.cldbid == "" || id.nick == "") && clid != "" {
		if db, n, _, ct := s.res.ClientDBID(clid); db != "" {
			if id.cldbid == "" {
				id.cldbid = db
			}
			if id.nick == "" {
				id.nick = n
			}
			if id.ctype == "" {
				id.ctype = ct
			}
		}
	}
	if clid != "" {
		s.mu.Lock()
		s.seen[clid] = id
		s.mu.Unlock()
	}
	// Query-Clients (raidcal.exe o.ae.) sind Log-Rauschen.
	if id.ctype == "1" {
		return
	}
	// Burst-Filter: im Grace-Fenster nur den Cache fuellen, nicht
	// loggen — sonst "joint" bei jedem Suite-Restart der ganze Server.
	if s.connectedAt != nil {
		if t := s.connectedAt(); !t.IsZero() &&
			time.Since(t) < connectGrace {
			return
		}
	}
	s.Log(Join, "", "", id.cldbid, id.nick, "")
}

// OnLeave = notifyclientleftview: reasonid unterscheidet
// quit/timeout/kick-channel/kick-server/ban; invoker* = Aktor.
func (s *Service) OnLeave(props map[string]string) {
	clid := props["clid"]
	s.mu.Lock()
	id := s.seen[clid]
	// reasonid=4 = Kick aus dem Channel: Client BLEIBT online
	// (landet im Default-Channel) → Cache behalten, sonst
	// verlieren Folge-Events die Identitaet (OnLeave hat keinen
	// Resolver-Fallback — Offline-Client ist nicht aufloesbar).
	if props["reasonid"] != "4" {
		delete(s.seen, clid)
	}
	s.mu.Unlock()
	// Props duerfen zusaetzliche Felder liefern (dann gewinnen sie).
	if v := props["client_database_id"]; v != "" {
		id.cldbid = v
	}
	if v := props["client_nickname"]; v != "" {
		id.nick = v
	}
	if v := props["client_type"]; v != "" {
		id.ctype = v
	}
	if id.ctype == "1" {
		return
	}
	kind := Leave
	switch props["reasonid"] {
	case "3":
		kind = Timeout
	case "4":
		kind = KickChannel
	case "5":
		kind = Kick
	case "6":
		kind = Ban
	case "8":
		kind = Leave
	}
	detail := props["reasonmsg"]
	if bt := props["bantime"]; bt != "" {
		if detail != "" {
			detail += " "
		}
		detail += "bantime=" + bt
	}
	s.Log(kind, props["invokercldbid"], props["invokername"],
		id.cldbid, id.nick, detail)
}

// OnMoved = notifyclientmoved: freiwillig ODER forced (invoker*).
func (s *Service) OnMoved(props map[string]string) {
	clid := props["clid"]
	s.mu.Lock()
	id := s.seen[clid]
	s.mu.Unlock()
	if v := props["client_database_id"]; v != "" {
		id.cldbid = v
	}
	if v := props["client_nickname"]; v != "" {
		id.nick = v
	}
	// Cache-Miss (z.B. Seed lief ohne ihn): client ist online →
	// clientinfo nachladen wie in OnEnter — und zurueck in den
	// Cache, sonst re-resolvt jeder Folge-Event.
	if s.res != nil && id.nick == "" && clid != "" {
		if db, n, _, ct := s.res.ClientDBID(clid); db != "" {
			if id.cldbid == "" {
				id.cldbid = db
			}
			id.nick = n
			if id.ctype == "" {
				id.ctype = ct
			}
			s.mu.Lock()
			s.seen[clid] = id
			s.mu.Unlock()
		}
	}
	if id.ctype == "1" {
		return
	}
	s.Log(Move, props["invokercldbid"], props["invokername"],
		id.cldbid, id.nick, "ctid="+props["ctid"])
}

// OnChannel = notifychannelcreated/edited/deleted/moved.
func (s *Service) OnChannel(name string, props map[string]string) {
	var kind string
	switch name {
	case "notifychannelcreated":
		kind = ChanCreate
	case "notifychanneledited":
		kind = ChanEdit
	case "notifychanneldeleted":
		kind = ChanDelete
	case "notifychannelmoved":
		kind = ChanMove
	default:
		return
	}
	s.Log(kind, props["invokercldbid"], props["invokername"], "",
		props["channel_name"], "cid="+props["cid"])
}

// OnServerEdit = notifyserveredited.
func (s *Service) OnServerEdit(props map[string]string) {
	s.Log(ServerEdit, props["invokercldbid"], props["invokername"],
		"", props["virtualserver_name"], "")
}
