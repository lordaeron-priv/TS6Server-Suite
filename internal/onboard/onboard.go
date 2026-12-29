// Package onboard = Welcome-Flow der Suite: notifycliententerview
// → Welcome-PM (+ Regeln) → "!agree" markiert die Regeln-
// Akzeptanz. Die Member-Vergabe ist bewusst ein Admin-Gate —
// drei Wege: !vouch (Member laden ein, Quorum), !approve
// (Admin direkt), !memberkey (Admin → Privilege-Key per PM).
// Gaeste bleiben Gaeste, bis ein Mensch sie aufnimmt.
// Aktiv ueber features.onboard.
package onboard

import (
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/audit"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// QueryAPI = die vom Modul genutzte Session-Fassade.
type QueryAPI interface {
	Exec(c *query.Command) query.Result
	SendPM(clid, msg string) query.Result
	PostToChannel(cid string, lines []string) int
	ClientDBID(clid string) (cldbid, nick string, sgs []string, ctype string)
	ServerGroupAddClient(sgid, cldbid string) query.Result
	PrivilegeKeyAdd(sgid, desc string) (string, error)
	ChannelCid(name string) string
	SelfClid() string
	// ConnectedAt = Zeitpunkt des letzten Session-Connects —
	// Filter fuer den initialen enterview-Snapshot-Burst.
	ConnectedAt() time.Time
}

// Service = Welcome-Flow (enterview + !-Kommandos).
type Service struct {
	cfg    *config.Runtime
	st     *store.Store
	q      QueryAPI
	log    *slog.Logger
	lcid   string // lazy aufgeloeste Lobby-Channel-cid
	lcidMu sync.Mutex
	// Audit = optionale Senke (features.audit) fuer member-Grants
	// + Vouch-Aktivitaet — nil = nicht loggen.
	Audit *audit.Service
}

func New(cfg *config.Runtime, st *store.Store, q QueryAPI,
	log *slog.Logger) *Service {
	s := &Service{cfg: cfg, st: st, q: q, log: log}
	if n, err := st.WelcomedPrune(90 * 24 * time.Hour); err == nil &&
		n > 0 {
		log.Info("welcomed gepurged", "rows", n)
	}
	if n, err := st.VouchPrune(
		time.Duration(cfg.Snapshot().Onboard.VouchExpiryDays) *
			24 * time.Hour); err == nil && n > 0 {
		log.Info("vouches gepurged", "rows", n)
	}
	return s
}

func (s *Service) lang() string { return s.cfg.Snapshot().Bot.Lang }

// OnEnter = notifycliententerview-Handler. Laeuft in eigener
// Goroutine (dispatchNotify), Execs sind erlaubt.
//
// WICHTIG: direkt nach servernotifyregister event=server sendet
// der Server enterview fuer ALLE online Clients (View-Fill) —
// ohne Burst-Filter wuerde jeder Suite-(Re)Connect alle User
// begruessen. Die Fill-Burst landet innerhalb von ~1s nach
// Connect → Grace-Fenster ueberspringt sie.
const connectGrace = 3 * time.Second

func (s *Service) OnEnter(props map[string]string) {
	if t := s.q.ConnectedAt(); !t.IsZero() &&
		time.Since(t) < connectGrace {
		return
	}
	clid := props["clid"]
	if clid == "" || clid == s.q.SelfClid() {
		return
	}
	cldbid, nick, sgs, ctype := s.q.ClientDBID(clid)
	// Query-Clients (raidcal.exe o.ae.) nicht begruessen; bei
	// clientinfo-Fehler cldbid="" → skip (sicherer Default).
	if cldbid == "" || ctype == "1" {
		return
	}
	o := s.cfg.Snapshot().Onboard
	// Schon Member → kein Onboarding noetig.
	if o.MemberGroup > 0 && hasGroup(sgs, o.MemberGroup) {
		return
	}
	// Cooldown: Rejoin-Spam-Schutz pro cldbid.
	if ts, ok := s.st.WelcomedAt(cldbid); ok && time.Since(
		time.Unix(ts, 0)) < time.Duration(o.CooldownH)*time.Hour {
		return
	}
	s.sendWelcome(clid, nick)
	s.st.WelcomedMark(cldbid)
	// Lobby-Post: "X ist dem Server beigetreten."
	if o.LobbyChannel != "" {
		if cid := s.lobbyCid(); cid != "" {
			if s.q.PostToChannel(cid, []string{
				i18n.T(s.lang(), "ob.lobby", safe(nick))}) == 0 {
				s.lcidMu.Lock()
				s.lcid = "" // cid invalid → naechster Join loest neu
				s.lcidMu.Unlock()
			}
		}
	}
}

// CmdHook = bot.Hook fuer unbekannte !-Kommandos.
// agree/accept = Regeln-Akzeptanz; vouch/unvouch = Member-
// Einladungen; approve/memberkey/vouches = Admin-Wege.
// true = behandelt.
func (s *Service) CmdHook(clid, cldbid, nick string, sgs []string,
	cmd string, args []string, replyFn func(string)) bool {
	l := s.lang()
	o := s.cfg.Snapshot().Onboard
	switch cmd {
	case "agree", "accept", "vouch", "unvouch", "approve",
		"memberkey", "vouches", "pending":
	default:
		return false
	}
	// Aufloesung des Aufrufers fehlgeschlagen → keine DB-Writes
	// mit leerer cldbid (wuerde agreed/vouches verunreinigen).
	if cldbid == "" {
		replyFn(i18n.T(l, "ob.noresolve"))
		return true
	}
	switch cmd {
	case "agree", "accept":
		s.cmdAgree(cldbid, sgs, o, l, replyFn)
	case "vouch":
		s.cmdVouch(cldbid, nick, sgs, args, o, l, replyFn)
	case "unvouch":
		s.cmdUnvouch(cldbid, args, o, l, replyFn)
	case "approve":
		if !s.cfg.Snapshot().IsAdmin(cldbid, sgs) {
			replyFn(i18n.T(l, "admin_only"))
			return true
		}
		s.cmdApprove(cldbid, nick, args, o, l, replyFn)
	case "memberkey":
		if !s.cfg.Snapshot().IsAdmin(cldbid, sgs) {
			replyFn(i18n.T(l, "admin_only"))
			return true
		}
		s.cmdMemberkey(cldbid, nick, args, o, l, replyFn)
	case "vouches", "pending":
		if !s.cfg.Snapshot().IsAdmin(cldbid, sgs) {
			replyFn(i18n.T(l, "admin_only"))
			return true
		}
		s.cmdVouches(o, l, replyFn)
	default:
		return false
	}
	return true
}

// cmdAgree: Gast akzeptiert Regeln → agreed-Markierung +
// optionale agree_group. Kein Member-Grant (Admin-Gate!).
func (s *Service) cmdAgree(cldbid string, sgs []string,
	o config.OnboardConf, l string, replyFn func(string)) {
	switch {
	case o.Mode != "agree":
		replyFn(i18n.T(l, "ob.agree_na"))
		return
	case o.MemberGroup > 0 && hasGroup(sgs, o.MemberGroup):
		replyFn(i18n.T(l, "ob.agree_member"))
		return
	}
	if _, ok := s.st.AgreedAt(cldbid); ok {
		replyFn(i18n.T(l, "ob.agreed_again"))
		return
	}
	s.st.AgreedMark(cldbid)
	if o.AgreeGroup > 0 && !hasGroup(sgs, o.AgreeGroup) {
		s.q.ServerGroupAddClient(strconv.Itoa(o.AgreeGroup), cldbid)
	}
	s.log.Info("onboard: regeln akzeptiert", "cldbid", cldbid)
	replyFn(i18n.T(l, "ob.agreed"))
}

// cmdVouch: Member laedt Gast ein → Stimme; bei Quorum Grant.
func (s *Service) cmdVouch(callerCldbid, callerNick string,
	callerSgs []string, args []string, o config.OnboardConf,
	l string, replyFn func(string)) {
	if o.VouchQuorum <= 0 || o.MemberGroup == 0 {
		replyFn(i18n.T(l, "ob.nogroup"))
		return
	}
	if !hasGroup(callerSgs, o.MemberGroup) {
		replyFn(i18n.T(l, "ob.vouch_nomember"))
		return
	}
	nick := strings.Join(args, " ")
	if nick == "" {
		replyFn(i18n.T(l, "ob.vouch_usage"))
		return
	}
	clid, gCldbid, gNick, gSgs, err := s.resolveNick(nick)
	if err != nil || clid == "" {
		replyFn(i18n.T(l, "ob.vouch_nosuch", safe(nick)))
		return
	}
	exp := time.Duration(o.VouchExpiryDays) * 24 * time.Hour
	switch {
	case gCldbid == callerCldbid:
		replyFn(i18n.T(l, "ob.vouch_self"))
		return
	case hasGroup(gSgs, o.MemberGroup):
		replyFn(i18n.T(l, "ob.vouch_ismember", safe(gNick)))
		return
	}
	// Regeln-Akzeptanz ist nur im mode=agree Pflicht — in
	// mode=none existiert der Schritt nicht (Vouch bliebe tot).
	if o.Mode == "agree" {
		if _, ok := s.st.AgreedAt(gCldbid); !ok {
			replyFn(i18n.T(l, "ob.vouch_notagreed", safe(gNick)))
			return
		}
	}
	for _, v := range s.st.VouchList(gCldbid, exp) {
		if v.Member == callerCldbid {
			replyFn(i18n.T(l, "ob.vouch_dup", safe(gNick)))
			return
		}
	}
	if s.st.VouchOpenCount(callerCldbid, exp) >= o.VouchMaxOpen {
		replyFn(i18n.T(l, "ob.vouch_limit", o.VouchMaxOpen))
		return
	}
	if err := s.st.VouchAdd(gCldbid, callerCldbid); err != nil {
		s.log.Warn("onboard: vouch add", "err", err)
		replyFn(i18n.T(l, "err.db"))
		return
	}
	votes := s.st.VouchList(gCldbid, exp)
	if len(votes) >= o.VouchQuorum {
		if s.grantMember(clid, gCldbid, gNick, "vouch",
			callerCldbid, callerNick) {
			replyFn(i18n.T(l, "ob.vouch_granted", safe(gNick)))
		} else {
			replyFn(i18n.T(l, "ob.grant_fail"))
		}
		return
	}
	s.q.SendPM(clid, i18n.T(l, "ob.vouch_guest",
		safe(callerNick), len(votes), o.VouchQuorum))
	s.auditLog(audit.Vouch, callerCldbid, callerNick, gCldbid,
		gNick, fmt.Sprintf("%d/%d", len(votes), o.VouchQuorum))
	replyFn(i18n.T(l, "ob.vouch_ok",
		safe(gNick), len(votes), o.VouchQuorum))
}

// cmdUnvouch: eigene Stimme zurueckziehen.
func (s *Service) cmdUnvouch(callerCldbid string, args []string,
	o config.OnboardConf, l string, replyFn func(string)) {
	nick := strings.Join(args, " ")
	if nick == "" {
		replyFn(i18n.T(l, "ob.vouch_usage"))
		return
	}
	_, gCldbid, gNick, _, err := s.resolveNick(nick)
	if err != nil || gCldbid == "" {
		replyFn(i18n.T(l, "ob.vouch_nosuch", safe(nick)))
		return
	}
	if ok, _ := s.st.VouchRemove(gCldbid, callerCldbid); ok {
		replyFn(i18n.T(l, "ob.unvouch_ok", safe(gNick)))
	} else {
		replyFn(i18n.T(l, "ob.unvouch_none", safe(gNick)))
	}
}

// cmdApprove (Admin): direkter Grant an <nick>.
func (s *Service) cmdApprove(callerCldbid, callerNick string,
	args []string, o config.OnboardConf, l string,
	replyFn func(string)) {
	if o.MemberGroup == 0 {
		replyFn(i18n.T(l, "ob.nogroup"))
		return
	}
	nick := strings.Join(args, " ")
	if nick == "" {
		replyFn(i18n.T(l, "ob.vouch_usage"))
		return
	}
	clid, gCldbid, gNick, gSgs, err := s.resolveNick(nick)
	if err != nil || clid == "" {
		replyFn(i18n.T(l, "ob.vouch_nosuch", safe(nick)))
		return
	}
	if hasGroup(gSgs, o.MemberGroup) {
		replyFn(i18n.T(l, "ob.vouch_ismember", safe(gNick)))
		return
	}
	if s.grantMember(clid, gCldbid, gNick, "approve",
		callerCldbid, callerNick) {
		replyFn(i18n.T(l, "ob.approve_ok", safe(gNick)))
	} else {
		replyFn(i18n.T(l, "ob.grant_fail"))
	}
}

// cmdMemberkey (Admin): Privilege-Key fuer <nick> → PM an User.
func (s *Service) cmdMemberkey(callerCldbid, callerNick string,
	args []string, o config.OnboardConf, l string,
	replyFn func(string)) {
	if o.MemberGroup == 0 {
		replyFn(i18n.T(l, "ob.nogroup"))
		return
	}
	nick := strings.Join(args, " ")
	if nick == "" {
		replyFn(i18n.T(l, "ob.vouch_usage"))
		return
	}
	clid, gCldbid, gNick, gSgs, err := s.resolveNick(nick)
	if err != nil || clid == "" {
		replyFn(i18n.T(l, "ob.vouch_nosuch", safe(nick)))
		return
	}
	if hasGroup(gSgs, o.MemberGroup) {
		replyFn(i18n.T(l, "ob.vouch_ismember", safe(gNick)))
		return
	}
	key, err := s.q.PrivilegeKeyAdd(
		strconv.Itoa(o.MemberGroup), "onboard-key")
	if err != nil {
		s.log.Warn("onboard: privilegekeyadd", "err", err)
		replyFn(i18n.T(l, "ob.grant_fail"))
		return
	}
	s.q.SendPM(clid, i18n.T(l, "ob.memberkey_pm", key))
	s.log.Info("onboard: memberkey", "to", gNick,
		"by", callerCldbid)
	s.auditLog(audit.MemberKey, callerCldbid, callerNick, gCldbid,
		gNick, "")
	replyFn(i18n.T(l, "ob.memberkey_ok", safe(gNick)))
}

// cmdVouches (Admin): offene Einladungen, sortiert + mit Nick
// (Online-User via clientlist, offline → cldbid-Fallback).
func (s *Service) cmdVouches(o config.OnboardConf, l string,
	replyFn func(string)) {
	exp := time.Duration(o.VouchExpiryDays) * 24 * time.Hour
	pending := s.st.VouchPending(exp)
	if len(pending) == 0 {
		replyFn(i18n.T(l, "ob.vouches_none"))
		return
	}
	nicks := map[string]string{}
	if r := s.q.Exec((&query.Command{Name: "clientlist"}).F("-uid")); r.OK {
		for _, row := range r.Rows {
			if row["client_database_id"] != "" {
				nicks[row["client_database_id"]] =
					row["client_nickname"]
			}
		}
	}
	guests := make([]string, 0, len(pending))
	for g := range pending {
		guests = append(guests, g)
	}
	sort.Strings(guests)
	for _, g := range guests {
		name := nicks[g]
		if name == "" {
			name = "cldbid " + g
		}
		replyFn(i18n.T(l, "ob.vouches_line", safe(name), pending[g]))
	}
}

// ---------- /community-Admin-Fassade (Web) ----------
//
// PendingVouch = eine offene Einladung mit aufgeloestem Nick.
type PendingVouch struct {
	GuestCldbid string
	Nick        string // Online-Nick oder "cldbid <n>"
	Clid        string // "" = offline (PM-Wege entfallen)
	Votes       int
}

// onlineInfo mappt cldbid → clid+nick der gerade online Clients.
func (s *Service) onlineInfo() map[string][2]string {
	out := map[string][2]string{}
	if r := s.q.Exec((&query.Command{Name: "clientlist"}).F("-uid")); r.OK {
		for _, row := range r.Rows {
			if row["client_type"] == "1" ||
				row["client_database_id"] == "" {
				continue
			}
			out[row["client_database_id"]] = [2]string{
				row["clid"], row["client_nickname"]}
		}
	}
	return out
}

// PendingVouches = offene Einladungen fuer die Admin-Seite,
// sortiert + mit Nick (Online-Lookup, offline → cldbid-Fallback).
func (s *Service) PendingVouches() []PendingVouch {
	o := s.cfg.Snapshot().Onboard
	exp := time.Duration(o.VouchExpiryDays) * 24 * time.Hour
	pending := s.st.VouchPending(exp)
	online := s.onlineInfo()
	out := make([]PendingVouch, 0, len(pending))
	for g, n := range pending {
		pv := PendingVouch{GuestCldbid: g, Votes: n,
			Nick: "cldbid " + g}
		if info, ok := online[g]; ok {
			pv.Clid, pv.Nick = info[0], info[1]
		}
		out = append(out, pv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Nick < out[j].Nick })
	return out
}

// Approve = Admin-Grant per cldbid — funktioniert auch offline
// (servergroupaddclient braucht keinen online Client).
func (s *Service) Approve(guestCldbid, actorCldbid,
	actorNick string) error {
	o := s.cfg.Snapshot().Onboard
	if o.MemberGroup == 0 {
		return fmt.Errorf("member_group nicht konfiguriert")
	}
	clid, nick := "", "cldbid "+guestCldbid
	if info, ok := s.onlineInfo()[guestCldbid]; ok {
		clid, nick = info[0], info[1]
	}
	if !s.grantMember(clid, guestCldbid, nick, "approve",
		actorCldbid, actorNick) {
		return fmt.Errorf("grant fehlgeschlagen")
	}
	return nil
}

// MemberKey = Privilege-Key fuer einen Gast: online → PM an ihn,
// offline → Key geht an den Caller zurueck (manuelle Weitergabe).
func (s *Service) MemberKey(guestCldbid, actorCldbid,
	actorNick string) (key string, pmSent bool, err error) {
	o := s.cfg.Snapshot().Onboard
	if o.MemberGroup == 0 {
		return "", false, fmt.Errorf("member_group nicht konfiguriert")
	}
	key, err = s.q.PrivilegeKeyAdd(strconv.Itoa(o.MemberGroup),
		"onboard-key")
	if err != nil {
		return "", false, err
	}
	nick := "cldbid " + guestCldbid
	if info, ok := s.onlineInfo()[guestCldbid]; ok {
		s.q.SendPM(info[0], i18n.T(s.lang(), "ob.memberkey_pm", key))
		nick, pmSent = info[1], true
	}
	s.log.Info("onboard: memberkey (web)", "to", nick,
		"by", actorCldbid)
	s.auditLog(audit.MemberKey, actorCldbid, actorNick, guestCldbid,
		nick, "")
	return key, pmSent, nil
}

// grantMember: servergroupaddclient + PM + Lobby + Vouch-
// Aufraeumen. via = Audit-Detail; actor* = Ausloeser (Audit).
// clid="" (offline) → keine PM, Rest laeuft normal.
func (s *Service) grantMember(clid, cldbid, nick, via,
	actorCldbid, actorNick string) bool {
	o := s.cfg.Snapshot().Onboard
	sgid := strconv.Itoa(o.MemberGroup)
	// 2561 = duplicate entry → schon Member (Race zweier Voucher
	// oder stale sgs) — idempotent als Erfolg werten.
	if r := s.q.ServerGroupAddClient(sgid, cldbid); !r.OK &&
		r.Code != 2561 {
		s.log.Warn("onboard: grant fehlgeschlagen",
			"cldbid", cldbid, "err", r.Message)
		return false
	}
	s.log.Info("onboard: member vergeben",
		"cldbid", cldbid, "nick", nick, "sgid", sgid)
	s.auditLog(audit.Grant, actorCldbid, actorNick, cldbid, nick, via)
	if clid != "" {
		s.q.SendPM(clid, i18n.T(s.lang(), "ob.member_pm"))
	}
	s.st.VouchClear(cldbid)
	if o.LobbyChannel != "" {
		if cid := s.lobbyCid(); cid != "" {
			s.q.PostToChannel(cid, []string{
				i18n.T(s.lang(), "ob.lobby_member", safe(nick))})
		}
	}
	return true
}

// resolveNick: Nickname → clid+cldbid+sgs via clientlist -uid.
// Nicks sind nicht eindeutig → exakter Match gewinnt, sonst Fehler.
func (s *Service) resolveNick(nick string) (clid, cldbid,
	realNick string, sgs []string, err error) {
	r := s.q.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !r.OK {
		return "", "", "", nil, fmt.Errorf("clientlist: %s", r.Message)
	}
	var hits []string
	for _, row := range r.Rows {
		if row["client_type"] == "1" {
			continue
		}
		if strings.EqualFold(row["client_nickname"], nick) {
			hits = append(hits, row["clid"])
		}
	}
	if len(hits) != 1 {
		return "", "", "", nil, fmt.Errorf("treffer: %d", len(hits))
	}
	clid = hits[0]
	cldbid, realNick, sgs, _ = s.q.ClientDBID(clid)
	return clid, cldbid, realNick, sgs, nil
}

// sendWelcome baut + schickt die Welcome-PM (Config-Text oder
// i18n-Default + Regeln + !agree-Hinweis).
func (s *Service) sendWelcome(clid, nick string) {
	o := s.cfg.Snapshot().Onboard
	l := s.lang()
	text := o.WelcomeText
	if text == "" {
		text = i18n.T(l, "ob.welcome", safe(nick))
	} else {
		text = strings.ReplaceAll(text, "{nick}", safe(nick))
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if o.RulesText != "" {
		text += "\n" + o.RulesText
	}
	if o.Mode == "agree" {
		text += "\n" + i18n.T(l, "ob.agree_hint")
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue // keine leeren PMs (Server lehnt msg="" ab)
		}
		s.q.SendPM(clid, line)
	}
}

// lobbyCid loest den Lobby-Channel einmalig auf.
func (s *Service) lobbyCid() string {
	s.lcidMu.Lock()
	defer s.lcidMu.Unlock()
	if s.lcid == "" {
		s.lcid = s.q.ChannelCid(s.cfg.Snapshot().Onboard.LobbyChannel)
		if s.lcid == "" {
			s.log.Warn("onboard: lobby-channel nicht gefunden",
				"channel", s.cfg.Snapshot().Onboard.LobbyChannel)
		}
	}
	return s.lcid
}

// auditLog schreibt Suite-Aktionen ins Audit-Log (nil-sicher —
// ohne features.audit tut es nichts).
func (s *Service) auditLog(kind, aC, aN, tC, tN, detail string) {
	if s.Audit != nil {
		s.Audit.Log(kind, aC, aN, tC, tN, detail)
	}
}

// hasGroup: ist sgid in der Servergruppen-Liste?
func hasGroup(sgs []string, sgid int) bool {
	want := strconv.Itoa(sgid)
	for _, g := range sgs {
		if g == want {
			return true
		}
	}
	return false
}

// safe macht User-Nicks BBCode-sicher ( [ ] → ( ), Steuerzeichen
// flach) — gleiche Semantik wie hooks.bbSafe.
var nickEscaper = strings.NewReplacer(
	"[", "(", "]", ")", "\n", " ", "\r", " ", "\t", " ")

func safe(s string) string { return nickEscaper.Replace(s) }
