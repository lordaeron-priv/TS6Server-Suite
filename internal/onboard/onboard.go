// Package onboard = Welcome-Flow der Suite: notifycliententerview
// → Welcome-PM (+ Regeln) → "!agree" vergibt die Member-Gruppe
// (Modus "agree") oder ein Privilege-Key kommt direkt per PM
// (Modus "token"). welcomed-Tabelle bremst Rejoin-Spam aus
// (cooldown_h), Query-Clients (client_type=1) werden uebersprungen.
// Aktiv ueber features.onboard.
package onboard

import (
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

// QueryAPI = die vom Modul genutzte Session-Fassade.
type QueryAPI interface {
	Exec(c *query.Command) query.Result
	SendPM(clid, msg string) query.Result
	PostToChannel(cid string, lines []string) int
	ClientDBID(clid string) (cldbid, nick string, sgs []string)
	ServerGroupAddClient(sgid, cldbid string) query.Result
	PrivilegeKeyAdd(sgid, desc string) (string, error)
	ChannelCid(name string) string
	SelfClid() string
	// ConnectedAt = Zeitpunkt des letzten Session-Connects —
	// Filter fuer den initialen enterview-Snapshot-Burst.
	ConnectedAt() time.Time
}

// Service = Welcome-Flow (enterview + !agree).
type Service struct {
	cfg    *config.Runtime
	st     *store.Store
	q      QueryAPI
	log    *slog.Logger
	lcid   string // lazy aufgeloeste Lobby-Channel-cid
	lcidMu sync.Mutex
}

func New(cfg *config.Runtime, st *store.Store, q QueryAPI,
	log *slog.Logger) *Service {
	s := &Service{cfg: cfg, st: st, q: q, log: log}
	if n, err := st.WelcomedPrune(90 * 24 * time.Hour); err == nil &&
		n > 0 {
		log.Info("welcomed gepurged", "rows", n)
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
	if s.isQueryClient(clid) {
		return
	}
	cldbid, nick, sgs := s.q.ClientDBID(clid)
	if cldbid == "" {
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

// CmdHook = bot.Hook fuer unbekannte !-Kommandos: "!agree"/"!accept"
// akzeptiert die Regeln → Member-Gruppe. true = behandelt.
func (s *Service) CmdHook(clid, cldbid, nick string, sgs []string,
	cmd string, args []string, replyFn func(string)) bool {
	if cmd != "agree" && cmd != "accept" {
		return false
	}
	l := s.lang()
	o := s.cfg.Snapshot().Onboard
	sgid := strconv.Itoa(o.MemberGroup)
	switch {
	case o.Mode != "agree" || o.MemberGroup == 0:
		if o.Mode == "token" {
			replyFn(i18n.T(l, "ob.agree_token"))
			return true
		}
		replyFn(i18n.T(l, "ob.agree_na"))
		return true
	case hasGroup(sgs, o.MemberGroup):
		replyFn(i18n.T(l, "ob.agree_already"))
		return true
	}
	if r := s.q.ServerGroupAddClient(sgid, cldbid); !r.OK {
		s.log.Warn("onboard: gruppenvergabe fehlgeschlagen",
			"cldbid", cldbid, "sgid", sgid, "err", r.Message)
		replyFn(i18n.T(l, "ob.agree_fail"))
		return true
	}
	s.log.Info("onboard: member vergeben",
		"cldbid", cldbid, "nick", nick, "sgid", sgid)
	replyFn(i18n.T(l, "ob.agree_ok"))
	return true
}

// sendWelcome baut + schickt die Welcome-PM (Config-Text oder
// i18n-Default + Regeln + modus-spezifischer Hinweis).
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
	switch o.Mode {
	case "agree":
		if o.MemberGroup > 0 {
			text += "\n" + i18n.T(l, "ob.agree_hint")
		}
	case "token":
		if o.MemberGroup > 0 {
			key, err := s.q.PrivilegeKeyAdd(
				strconv.Itoa(o.MemberGroup), "onboard "+nick)
			if err != nil {
				s.log.Warn("onboard: privilegekeyadd",
					"err", err)
				break
			}
			text += "\n" + i18n.T(l, "ob.token_hint", key)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		s.q.SendPM(clid, line)
	}
}

// isQueryClient filtert ServerQuery-/WebQuery-Clients raus
// (client_type=1; z.B. schuetzt raidcal.exe vor Welcome-PMs) —
// Joins sind selten, ein clientlist pro enterview ist ok.
func (s *Service) isQueryClient(clid string) bool {
	r := s.q.Exec((&query.Command{Name: "clientlist"}).F("-uid"))
	if !r.OK {
		return false // im Zweifel willkommen heissen
	}
	for _, row := range r.Rows {
		if row["clid"] == clid {
			return row["client_type"] == "1"
		}
	}
	return true // clid schon weg → gar nicht begruessen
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
