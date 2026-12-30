// Package bot = PM-Command-Handler (!events, !rsvp, ...).
//
// Nutzer schreiben dem Query-Client eine private Nachricht —
// notifytextmessage loest den Router aus. Nur offizielles
// ServerQuery, kein Voice-Protokoll.
package bot

import (
	"crypto/rand"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/cal"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// QueryAPI = die vom Bot genutzte Query-Funktion (dienlich fuer Tests).
type QueryAPI interface {
	Exec(c *query.Command) query.Result
	SendPM(clid, msg string) query.Result
	SendChannel(cid, msg string) query.Result
	// PostToChannel postet Zeilen wirklich in Channel <cid>
	// (atomarer Move; SendChannel ignoriert cid — targetmode=2).
	PostToChannel(cid string, lines []string) int
	SelfClid() string
	CalCid() string
	HomeCid() string // Ruhe-Channel = der Channel mit Chat-Sicht
	ClientDBID(clid string) (cldbid, nick string, sgs []string, ctype string)
}

// loginToken = Einmal-Token fuer den Web-Login (!kalender-Link).
// admin=true → Admin-Session (!admin-Link): kuerzere TTL,
// Session traegt die echte Identitaet (Audit-Akteure sichtbar).
type loginToken struct {
	cldbid, nick string
	sgs          []string
	admin        bool
	next         string // Redirect-Ziel nach Login ("" = Default)
	expires      time.Time
}

// Bot verarbeitet PM-/Channel-Kommandos.
type Bot struct {
	cfg      *config.Runtime
	st       *store.Store
	q        QueryAPI
	log      *slog.Logger
	OnChange func() // Sync-Trigger (Kalender-Channel neu rendern)
	// CmdHook faengt unbekannte !-Kommandos ab (Module wie onboard
	// haengen hier !agree an). true = behandelt → kein help-Fallback.
	CmdHook func(clid, cldbid, nick string, sgs []string, cmd string,
		args []string, replyFn func(string)) bool

	tokMu  sync.Mutex
	tokens map[string]loginToken

	hintMu   sync.Mutex
	lastHint time.Time // letzter Home-Channel-Hinweis (Rate-Limit)
}

func New(cfg *config.Runtime, st *store.Store, q QueryAPI,
	log *slog.Logger) *Bot {
	st.TokensPrune(time.Now().Unix())
	return &Bot{cfg: cfg, st: st, q: q, log: log,
		tokens: map[string]loginToken{}}
}

// persistToken = Write-Through in die bot_tokens-Tabelle — Tokens
// ueberleben Suite-Restarts (Memory bleibt primaerer Pfad).
func (b *Bot) persistToken(token string, lt loginToken) {
	if err := b.st.TokenSave(store.BotToken{
		Token: token, Cldbid: lt.cldbid, Nick: lt.nick,
		Sgs: strings.Join(lt.sgs, ","), Admin: lt.admin,
		Redir: lt.next, Expires: lt.expires.Unix(),
	}); err != nil {
		b.log.Error("token save", "err", err)
	}
}

// loadTokenDB = DB-Fallback bei Memory-Miss (Restart-Recovery).
// Abgelaufene werden gleich aufgeraeumt. Laeuft unter tokMu.
func (b *Bot) loadTokenDB(token string) (loginToken, bool) {
	bt := b.st.TokenLoad(token)
	if bt == nil {
		return loginToken{}, false
	}
	if time.Now().Unix() >= bt.Expires {
		b.st.TokenDelete(token)
		return loginToken{}, false
	}
	var sgs []string
	if bt.Sgs != "" {
		sgs = strings.Split(bt.Sgs, ",")
	}
	return loginToken{cldbid: bt.Cldbid, nick: bt.Nick, sgs: sgs,
		admin: bt.Admin, next: bt.Redir,
		expires: time.Unix(bt.Expires, 0)}, true
}

// lang = aktuelle Bot-Sprache aus dem jeweils gueltigen Config-Snapshot.
func (b *Bot) lang() string { return b.cfg.Snapshot().Bot.Lang }

// homeName = Name des Ruhe-Channels fuer die help-Auskunft
// (bot.home_channel, Fallback calendar.channel_name).
func (b *Bot) homeName() string {
	c := b.cfg.Snapshot()
	if c.Bot.HomeChannel != "" {
		return c.Bot.HomeChannel
	}
	return c.Calendar.ChannelName
}

// homeHintInterval = Mindestabstand zwischen Home-Channel-Hinweisen.
const homeHintInterval = 4 * time.Hour

// OnEnterHome = notifycliententerview: User betritt den Ruhe-Channel
// (deckt Server-Join ins Default-Channel UND Channel-Wechsel ab) →
// Hinweis-Zeile im Chat, wo der User sie tatsaechlich sieht —
// die Channel-Beschreibung ist im Chat-Modus unsichtbar.
// Rate-limit: sonst eine Zeile pro Join/Wechsel.
func (b *Bot) OnEnterHome(props map[string]string) {
	if props["ctid"] == "" || props["ctid"] != b.q.HomeCid() {
		return
	}
	if props["clid"] == b.q.SelfClid() || props["client_type"] == "1" {
		return
	}
	b.hintMu.Lock()
	if time.Since(b.lastHint) < homeHintInterval {
		b.hintMu.Unlock()
		return
	}
	b.lastHint = time.Now()
	b.hintMu.Unlock()
	b.q.SendChannel(b.q.HomeCid(), i18n.T(b.lang(), "bot.homehint",
		b.cfg.Snapshot().Bot.Name))
}

// actionTokenTTL = Lebensdauer der Aktions-Links (Reminder-PMs) —
// deutlich laenger als Login-Tokens, weil User spaeter klicken.
const actionTokenTTL = 24 * time.Hour

// ActionLinks mintet drei Einmal-Links (yes/maybe/no) fuer ein Event
// — jeder fuehrt Login + RSVP in einem Klick aus (/auth?t=&e=&a=).
// nil wenn keine web.public_url konfiguriert ist.
func (b *Bot) ActionLinks(cldbid, nick string, sgs []string,
	eventID int64) map[string]string {
	pub := strings.TrimSuffix(b.cfg.Snapshot().Web.PublicURL, "/")
	if pub == "" || cldbid == "" {
		return nil
	}
	mint := func() string {
		buf := make([]byte, 16)
		rand.Read(buf)
		return fmt.Sprintf("%x", buf)
	}
	lt := loginToken{cldbid: cldbid, nick: nick, sgs: sgs,
		expires: time.Now().Add(actionTokenTTL)}
	ty, tm, tn := mint(), mint(), mint()
	b.tokMu.Lock()
	b.sweepExpired(time.Now())
	b.tokens[ty], b.tokens[tm], b.tokens[tn] = lt, lt, lt
	b.tokMu.Unlock()
	for _, t := range []string{ty, tm, tn} {
		b.persistToken(t, lt)
	}
	base := fmt.Sprintf("%s/auth?e=%d", pub, eventID)
	return map[string]string{
		"yes":   base + "&a=yes&t=" + ty,
		"maybe": base + "&a=maybe&t=" + tm,
		"no":    base + "&a=no&t=" + tn,
	}
}

var titleEsc = strings.NewReplacer("[", "(", "]", ")")

// AnnounceEvent postet eine kompakte Event-Karte in den Home-
// Channel (Bot-Sitz — SendChannel landet dort): Titel+Termin als
// BBCode + klickbarer Detail-Link. Visueller Anker statt Befehl.
func (b *Bot) AnnounceEvent(e *store.Event) {
	if b.q == nil {
		return // kein Session-Kontext (Tests, Pre-Connect)
	}
	cid := b.q.HomeCid()
	if cid == "" {
		cid = b.q.CalCid()
	}
	if cid == "" {
		return
	}
	l := b.lang()
	line := i18n.T(l, "ui.announce", titleEsc.Replace(e.Title),
		time.Unix(e.StartTS, 0).Format("02.01. 15:04"), e.DurationMin)
	if e.MaxAttendees > 0 {
		line += fmt.Sprintf(" · Limit %d", e.MaxAttendees)
	}
	if pub := strings.TrimSuffix(
		b.cfg.Snapshot().Web.PublicURL, "/"); pub != "" {
		line += "  " + i18n.T(l, "ui.announce.link") +
			" [url=" + pub + "/e/" +
			strconv.FormatInt(e.ID, 10) + "]#" +
			strconv.FormatInt(e.ID, 10) + "[/url]"
	}
	b.q.PostToChannel(cid, []string{line})
}

// RedeemToken loest einen Login-Token ein (Web /auth?t=).
// admin meldet, ob der Token eine Admin-Session erzeugen soll;
// next = vom Minter hinterlegtes Redirect-Ziel ("" = Default).
// Einmalig + 10 min TTL. Liefert cldbid+nick+sgs des Users.
func (b *Bot) RedeemToken(token string) (cldbid, nick string,
	sgs []string, admin bool, next string, ok bool) {
	b.tokMu.Lock()
	defer b.tokMu.Unlock()
	now := time.Now()
	b.sweepExpired(now)
	lt, found := b.tokens[token]
	if !found {
		lt, found = b.loadTokenDB(token) // Restart-Recovery
	}
	if !found {
		return "", "", nil, false, "", false
	}
	delete(b.tokens, token)
	b.st.TokenDelete(token)
	return lt.cldbid, lt.nick, lt.sgs, lt.admin, lt.next, true
}

// AdminLink mintet ein Admin-Einmal-Token (wie !admin) mit
// Redirect-Ziel <next> — fuer Alarm-PMs (automod: /automod-Direkt-
// einstieg). "" wenn keine web.public_url gesetzt ist.
func (b *Bot) AdminLink(cldbid, nick string, sgs []string,
	next string) string {
	pub := strings.TrimSuffix(b.cfg.Snapshot().Web.PublicURL, "/")
	if pub == "" || cldbid == "" {
		return ""
	}
	buf := make([]byte, 16)
	rand.Read(buf)
	token := fmt.Sprintf("%x", buf)
	lt := loginToken{cldbid: cldbid, nick: nick,
		sgs: sgs, admin: true, next: next,
		expires: time.Now().Add(adminTokenTTL)}
	b.tokMu.Lock()
	b.sweepExpired(time.Now())
	b.tokens[token] = lt
	b.tokMu.Unlock()
	b.persistToken(token, lt)
	return pub + "/auth?t=" + token
}

// RedeemTokenFor wie RedeemToken, loescht den Token aber nur bei
// zusaetzlichem Nick-Match (Web-Login-Formular nick+token) — ein
// Tippfehler im Nick darf das Einmal-Token nicht verbrennen.
func (b *Bot) RedeemTokenFor(token, nick string) (cldbid,
	realNick string, sgs []string, ok bool) {
	b.tokMu.Lock()
	defer b.tokMu.Unlock()
	now := time.Now()
	b.sweepExpired(now)
	lt, found := b.tokens[token]
	if !found {
		lt, found = b.loadTokenDB(token) // Restart-Recovery
	}
	if !found || !strings.EqualFold(lt.nick, nick) {
		return "", "", nil, false
	}
	delete(b.tokens, token)
	b.st.TokenDelete(token)
	return lt.cldbid, lt.nick, lt.sgs, true
}

// sweepExpired entfernt verfallene Einmal-Tokens. Muss unter
// tokMu laufen — aufgerufen aus Redeem* und beim Minten von
// Aktions-Links (kein unbounded Wachstum bei Nicht-Klickern).
func (b *Bot) sweepExpired(now time.Time) {
	for t, w := range b.tokens {
		if now.After(w.expires) {
			delete(b.tokens, t)
		}
	}
}

// HandleTextMessage — aus notifytextmessage.
// targetmode=1: PM an den Bot → Antwort per PM.
// targetmode=2: Channel-Chat → Antwort in denselben Channel.
// targetmode=3: Server-Chat (universeller Pfad — jeder User sieht
// den Server-Chat-Raum) → Antwort per PM (kein Server-Chat-Spam).
func (b *Bot) HandleTextMessage(props map[string]string) {
	mode := props["targetmode"]
	msg := strings.TrimSpace(props["msg"])
	if !strings.HasPrefix(msg, "!") {
		return
	}
	clid := props["invokerid"]
	if clid == "" || clid == b.q.SelfClid() {
		return
	}
	// Antwort-Ziel: PM+Server-Chat → invoker per PM, Channel-Chat →
	// Kalender-Channel (notify liefert bei mode 2|3 kein target).
	var replyFn func(string)
	switch mode {
	case "1", "3":
		replyFn = func(l string) { b.q.SendPM(clid, l) }
	case "2":
		cid := props["target"]
		if cid == "" {
			cid = b.q.HomeCid()
		}
		if cid == "" {
			return
		}
		replyFn = func(l string) { b.q.SendChannel(cid, l) }
	default:
		return
	}
	cldbid, nick, sgs, _ := b.q.ClientDBID(clid)
	parts := strings.Fields(msg)
	cmd := strings.ToLower(strings.TrimPrefix(parts[0], "!"))
	args := parts[1:]
	// Ohne aufgeloeste Identitaet keine schreibenden Kommandos —
	// sonst landen Anmeldungen/Tokens mit leerer cldbid in der DB
	// (clientinfo kann kurz nach einem Disconnect fehlschlagen).
	switch cmd {
	case "help", "events", "list", "event":
	default:
		if cldbid == "" {
			b.q.SendPM(clid, i18n.T(b.lang(), "ob.noresolve"))
			return
		}
	}

	var reply string
	pmReply := false // RSVP-Quittungen immer privat
	switch cmd {
	case "help":
		reply = i18n.T(b.lang(), "help", b.homeName())
	case "events", "list":
		reply = b.cmdEvents()
	case "event":
		reply = b.cmdEvent(args)
	case "rsvp":
		reply = b.cmdRSVP(cldbid, nick, args)
		pmReply = true
	case "ja", "yes":
		reply = b.cmdQuick(cldbid, nick, "yes", args)
		pmReply = true
	case "nein", "no":
		reply = b.cmdQuick(cldbid, nick, "no", args)
		pmReply = true
	case "vll", "vielleicht", "maybe":
		reply = b.cmdQuick(cldbid, nick, "maybe", args)
		pmReply = true
	case "kalender", "web", "k":
		reply = b.cmdKalender(clid, cldbid, nick, sgs)
	case "admin":
		reply = b.cmdAdmin(clid, cldbid, nick, sgs)
	case "me":
		reply = b.cmdMe(cldbid, nick)
	case "add":
		if !b.cfg.Snapshot().IsPlanner(cldbid, sgs) || b.st.IsBanned(cldbid, 0) {
			reply = i18n.T(b.lang(), "admin_only")
		} else {
			reply = b.cmdAdd(args, cldbid)
		}
	case "poll":
		if !b.cfg.Snapshot().IsPlanner(cldbid, sgs) || b.st.IsBanned(cldbid, 0) {
			reply = i18n.T(b.lang(), "admin_only")
		} else {
			reply = b.cmdPoll(args, cldbid)
		}
	case "cancel":
		reply = b.cmdCancel(args, cldbid, sgs)
	default:
		// Modul-Kommandos (onboard !agree, !audit o.ae.) — sonst
		// help. Antwort IMMER per PM: die Hooks liefern persoen-
		// liche/Admin-Daten, die nicht in den oeffentlichen
		// Channel gehoeren (auch wenn dort getippt).
		if b.CmdHook != nil && b.CmdHook(clid, cldbid, nick, sgs,
			cmd, args, func(l string) { b.q.SendPM(clid, l) }) {
			return
		}
		reply = i18n.T(b.lang(), "help", b.homeName())
	}
	if pmReply {
		replyFn = func(l string) { b.q.SendPM(clid, l) }
	}
	for _, line := range strings.Split(reply, "\n") {
		replyFn(line)
	}
}

func (b *Bot) cmdEvents() string {
	evs, err := b.st.ListEvents(time.Now().Unix(), false)
	if err != nil || len(evs) == 0 {
		return i18n.T(b.lang(), "no_events")
	}
	var sb strings.Builder
	sb.WriteString(i18n.T(b.lang(), "events_header"))
	for _, e := range evs {
		yes := countYes(b.st, e.ID)
		sb.WriteString("\n" + i18n.T(b.lang(), "event_line",
			e.ID, e.Title, time.Unix(e.StartTS, 0).Format("02.01. 15:04"),
			e.DurationMin, yes))
	}
	return sb.String()
}

func (b *Bot) cmdEvent(args []string) string {
	id, ok := atoiArg(args, 0)
	if !ok {
		return i18n.T(b.lang(), "help")
	}
	e, err := b.st.GetEvent(id)
	if err != nil {
		return i18n.T(b.lang(), "event_not_found", id)
	}
	rsvps, _ := b.st.ListRSVPs(id)
	return cal.FormatEvent(b.lang(), e, rsvps)
}

// nextEvent = das naechste offene Event (fuer id-lose Kommandos).
func (b *Bot) nextEvent() (*store.Event, error) {
	evs, err := b.st.ListEvents(time.Now().Unix(), false)
	if err != nil || len(evs) == 0 {
		return nil, err
	}
	return &evs[0], nil
}

func (b *Bot) cmdRSVP(cldbid, nick string, args []string) string {
	if len(args) == 0 {
		return i18n.T(b.lang(), "help")
	}
	// id optional: "!rsvp ja" → naechstes Event
	var id int64
	stateIdx := 0
	if v, ok := atoiArg(args, 0); ok {
		id = v
		stateIdx = 1
	} else {
		e, err := b.nextEvent()
		if err != nil {
			return i18n.T(b.lang(), "no_events")
		}
		id = e.ID
	}
	if len(args) <= stateIdx {
		return i18n.T(b.lang(), "help")
	}
	state, ok := cal.ParseState(args[stateIdx])
	if !ok {
		return i18n.T(b.lang(), "rsvp_bad_state")
	}
	role, class, rest := parseRoleClass(args[stateIdx+1:])
	return b.setRSVP(id, cldbid, nick, state, role, class,
		strings.Join(rest, " "))
}

// cmdQuick = Kurzform !ja/!nein/!vll [id] [rolle].
func (b *Bot) cmdQuick(cldbid, nick, state string, args []string) string {
	var id int64
	argIdx := 0
	if v, ok := atoiArg(args, 0); ok {
		id = v
		argIdx = 1
	} else {
		e, err := b.nextEvent()
		if err != nil {
			return i18n.T(b.lang(), "no_events")
		}
		id = e.ID
	}
	role, class, rest := parseRoleClass(args[argIdx:])
	return b.setRSVP(id, cldbid, nick, state, role, class,
		strings.Join(rest, " "))
}

// parseRoleClass zieht Rolle + Klasse aus den Args — beide optional,
// Position frei (!rsvp 7 ja heal priest = !rsvp 7 ja priest heal);
// der Rest wird zur Notiz.
func parseRoleClass(args []string) (role, class string, rest []string) {
	for _, a := range args {
		if role == "" {
			if r := parseRole([]string{a}); r != "" {
				role = r
				continue
			}
		}
		if class == "" {
			if c := cal.ParseClass(a); c != "" {
				class = c
				continue
			}
		}
		rest = append(rest, a)
	}
	return role, class, rest
}

// parseRole erkennt tank|heal|dps (+t|h|dd) als erstes Argument.
func parseRole(args []string) string {
	if len(args) == 0 {
		return ""
	}
	switch strings.ToLower(args[0]) {
	case "tank", "t":
		return "tank"
	case "heal", "healer", "h", "heiler":
		return "heal"
	case "dps", "dd":
		return "dps"
	}
	return ""
}

func (b *Bot) setRSVP(id int64, cldbid, nick, state, role, class,
	note string) string {
	e, err := b.st.GetEvent(id)
	if err != nil {
		return i18n.T(b.lang(), "event_not_found", id)
	}
	if b.st.IsBanned(cldbid, id) {
		return i18n.T(b.lang(), "rsvp_banned")
	}
	status := "confirmed"
	if state == "yes" {
		status = b.st.ResolveStatus(e)
	}
	// Deny ist sticky: abgelehnte User koennen sich nicht selbst
	// wieder freischalten — nur Planner (moderate) hebt das auf.
	if prev, _ := b.st.GetRSVP(id, cldbid); prev != nil &&
		prev.Status == "denied" {
		status = "denied"
	}
	if err := b.st.SetRSVP(&store.RSVP{
		EventID: id, Cldbid: cldbid, Name: cal.BBStrip(nick),
		State: state, Role: role, Class: class, Status: status,
		Note:      cal.BBStrip(note),
		UpdatedTS: time.Now().Unix(),
	}); err != nil {
		return i18n.T(b.lang(), "err.db")
	}
	// Nachruecken: freie Plaetze → aelteste Standby-User informieren
	for _, dbid := range b.st.PromoteStandby(e) {
		b.pmCldbid(dbid, i18n.T(b.lang(), "promoted", id, e.Title))
	}
	if b.OnChange != nil {
		go b.OnChange()
	}
	switch status {
	case "standby":
		return i18n.T(b.lang(), "rsvp_standby", id)
	case "pending":
		return i18n.T(b.lang(), "rsvp_pending", id)
	}
	return i18n.T(b.lang(), "rsvp_saved", id, state)
}

// PMUser = oeffentliche Variante fuer web.TokenRedeemer.
func (b *Bot) PMUser(cldbid, msg string) { b.pmCldbid(cldbid, msg) }

// pmCldbid schickt eine PM an eine cldbid, falls online.
func (b *Bot) pmCldbid(cldbid, msg string) {
	res := b.q.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !res.OK {
		return
	}
	for _, row := range res.Rows {
		if row["client_type"] == "1" {
			continue
		}
		if row["client_database_id"] == cldbid {
			b.q.SendPM(row["clid"], msg)
			return
		}
	}
}

// cmdKalender: Einmal-Token → Login-Link per PM.
func (b *Bot) cmdKalender(clid, cldbid, nick string,
	sgs []string) string {
	buf := make([]byte, 16)
	rand.Read(buf)
	token := fmt.Sprintf("%x", buf)
	cfg := b.cfg.Snapshot()
	lt := loginToken{cldbid: cldbid, nick: nick, sgs: sgs,
		expires: time.Now().Add(
			time.Duration(cfg.Bot.TokenMin) * time.Minute)}
	b.tokMu.Lock()
	b.sweepExpired(time.Now())
	b.tokens[token] = lt
	b.tokMu.Unlock()
	b.persistToken(token, lt)
	link := token // Fallback: nacktes Token zum Eintippen
	if pub := cfg.Web.PublicURL; pub != "" {
		link = "[url=" + strings.TrimSuffix(pub, "/") +
			"/auth?t=" + token + "]" +
			i18n.T(b.lang(), "login_click") + "[/url]"
	}
	b.q.SendPM(clid, i18n.T(b.lang(), "kalender_pm", link))
	return i18n.T(b.lang(), "kalender_sent")
}

// adminTokenTTL = Lebensdauer von !admin-Tokens (kuerzer als
// Kalender-Links — Admin-Sessions sind hochprivilegiert).
const adminTokenTTL = time.Hour

// cmdAdmin: Einmal-Admin-Token → /admin-Link per PM. Gate:
// calendar.admins ODER Mitglied der TS-Gruppe "Server Admin".
// Die Session traegt Identitaet+admin → Audit-Akteure real.
func (b *Bot) cmdAdmin(clid, cldbid, nick string,
	sgs []string) string {
	cfg := b.cfg.Snapshot()
	if !cfg.IsAdmin(cldbid, sgs) && !b.isServerAdmin(sgs) {
		return i18n.T(b.lang(), "admin_only")
	}
	buf := make([]byte, 16)
	rand.Read(buf)
	token := fmt.Sprintf("%x", buf)
	lt := loginToken{cldbid: cldbid, nick: nick,
		sgs: sgs, admin: true,
		expires: time.Now().Add(adminTokenTTL)}
	b.tokMu.Lock()
	b.sweepExpired(time.Now())
	b.tokens[token] = lt
	b.tokMu.Unlock()
	b.persistToken(token, lt)
	link := token
	if pub := cfg.Web.PublicURL; pub != "" {
		link = "[url=" + strings.TrimSuffix(pub, "/") +
			"/auth?t=" + token + "]" +
			i18n.T(b.lang(), "login_click") + "[/url]"
	}
	b.q.SendPM(clid, i18n.T(b.lang(), "admin_pm", link))
	return i18n.T(b.lang(), "kalender_sent")
}

// isServerAdmin = Mitglied der TS-Servergruppe "Server Admin"
// (servergrouplist → sgid → Abgleich gegen die sgs des Callers).
func (b *Bot) isServerAdmin(sgs []string) bool {
	sgid := ""
	if r := b.q.Exec(query.Raw("servergrouplist")); r.OK {
		for _, row := range r.Rows {
			if strings.EqualFold(row["name"], "server admin") {
				sgid = row["sgid"]
				break
			}
		}
	}
	if sgid == "" {
		return false
	}
	for _, g := range sgs {
		if g == sgid {
			return true
		}
	}
	return false
}

func (b *Bot) cmdMe(cldbid, nick string) string {
	evs, _ := b.st.ListEvents(time.Now().Unix(), false)
	var sb strings.Builder
	for _, e := range evs {
		rsvps, _ := b.st.ListRSVPs(e.ID)
		for _, r := range rsvps {
			if r.Cldbid == cldbid {
				sb.WriteString("\n#" + strconv.FormatInt(e.ID, 10) + " " +
					e.Title + " → " + r.State)
			}
		}
	}
	if sb.Len() == 0 {
		return i18n.T(b.lang(), "no_events")
	}
	return sb.String()[1:]
}

func (b *Bot) cmdAdd(args []string, cldbid string) string {
	joined := strings.Join(args, " ")
	parts := strings.Split(joined, "|")
	if len(parts) < 3 {
		return i18n.T(b.lang(), "usage_add")
	}
	start, err := time.ParseInLocation("2006-01-02 15:04",
		strings.TrimSpace(parts[1]), time.Local)
	if err != nil {
		return i18n.T(b.lang(), "usage_add")
	}
	dur, err := strconv.Atoi(strings.TrimSpace(parts[2]))
	if err != nil || dur <= 0 {
		return i18n.T(b.lang(), "usage_add")
	}
	title := strings.TrimSpace(parts[0])
	if title == "" {
		return i18n.T(b.lang(), "usage_add")
	}
	e := &store.Event{
		Title:       cal.BBStrip(title),
		StartTS:     start.Unix(),
		DurationMin: dur,
		CreatedBy:   cldbid, // Ersteller-Check (Web) laeuft ueber cldbid
		CreatedTS:   time.Now().Unix(),
		RemindMin:   b.cfg.Snapshot().Remind.DefaultMin,
	}
	if len(parts) > 3 {
		e.Description = cal.BBStrip(strings.TrimSpace(parts[3]))
	}
	// Optional: |<every>|<count> — Serie (7/14/28 Tage × 2..12 Termine)
	every, count := 0, 0
	if len(parts) > 4 {
		every, _ = strconv.Atoi(strings.TrimSpace(parts[4]))
	}
	if len(parts) > 5 {
		count, _ = strconv.Atoi(strings.TrimSpace(parts[5]))
	}
	if every != 7 && every != 14 && every != 28 {
		every, count = 0, 0
	} else {
		count = min(max(count, 2), 12)
	}
	id, err := b.st.CreateSeries(e, every, count)
	if err != nil {
		return i18n.T(b.lang(), "err.db")
	}
	e.ID = id
	go b.AnnounceEvent(e)
	if b.OnChange != nil {
		go b.OnChange()
	}
	if every > 0 {
		return i18n.T(b.lang(), "added_series", id, e.Title, count)
	}
	return i18n.T(b.lang(), "added", id, e.Title)
}

// cmdPoll: !poll <Titel>|<JJJJ-MM-TT HH:MM>|<...> — mind. 2 Optionen,
// legt eine Termin-Umfrage an (Details/Voten im Web unter /polls).
func (b *Bot) cmdPoll(args []string, cldbid string) string {
	parts := strings.Split(strings.Join(args, " "), "|")
	if len(parts) < 3 {
		return i18n.T(b.lang(), "usage_poll")
	}
	title := strings.TrimSpace(parts[0])
	if title == "" {
		return i18n.T(b.lang(), "usage_poll")
	}
	var starts []int64
	for _, p := range parts[1:] {
		t, err := time.ParseInLocation("2006-01-02 15:04",
			strings.TrimSpace(p), time.Local)
		if err != nil {
			return i18n.T(b.lang(), "usage_poll")
		}
		starts = append(starts, t.Unix())
	}
	p := &store.Poll{Title: cal.BBStrip(title), CreatedBy: cldbid,
		CreatedTS: time.Now().Unix()}
	if _, err := b.st.CreatePoll(p, starts); err != nil {
		return i18n.T(b.lang(), "err.db")
	}
	return i18n.T(b.lang(), "poll_added", p.ID)
}

func (b *Bot) cmdCancel(args []string, cldbid string,
	sgs []string) string {
	id, ok := atoiArg(args, 0)
	if !ok {
		return i18n.T(b.lang(), "usage_cancel")
	}
	e, err := b.st.GetEvent(id)
	if err != nil {
		return i18n.T(b.lang(), "event_not_found", id)
	}
	// nur Admin oder Ersteller
	if !b.cfg.Snapshot().IsAdmin(cldbid, sgs) && e.CreatedBy != cldbid {
		return i18n.T(b.lang(), "admin_only")
	}
	e.State = "cancelled"
	if err := b.st.UpdateEvent(e); err != nil {
		return i18n.T(b.lang(), "err.db")
	}
	if b.OnChange != nil {
		go b.OnChange()
	}
	return i18n.T(b.lang(), "cancelled", id)
}

func atoiArg(args []string, i int) (int64, bool) {
	if i >= len(args) {
		return 0, false
	}
	n, err := strconv.ParseInt(args[i], 10, 64)
	return n, err == nil
}

func countYes(st *store.Store, eventID int64) int {
	rsvps, _ := st.ListRSVPs(eventID)
	n := 0
	for _, r := range rsvps {
		// Konsistent zur Channel-Anzeige: pending/denied zaehlen nicht
		if r.State == "yes" && (r.Status == "confirmed" ||
			r.Status == "standby") {
			n++
		}
	}
	return n
}
