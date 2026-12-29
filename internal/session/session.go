// Package session = Verbindungs-Supervisor: haelt die Query-Session
// am Leben (Reconnect mit Backoff + Re-Init: use, nickname,
// notifytextmessage) und ist die Stelle, ueber die Bot/Sync/Remind/Web
// Kommandos schicken — ein Abbruch tauscht nur den Client-Pointer.
package session

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
)

// Session = stabile Query-Fassade ueber Reconnects hinweg.
type Session struct {
	cfg      *config.Runtime
	log      *slog.Logger
	cur      atomic.Pointer[query.Client]
	selfClid atomic.Value // string — eigener clid
	calCid   atomic.Value // string — Kalender-Channel-cid (Postziel)
	// homeCid = Ruhe-Channel des Query-Clients (bot.home_channel,
	// Fallback Kalender) — der einzige Channel, dessen Chat er
	// sieht (!-Befehle). Getrennt von calCid, damit der Bot im
	// Default-Channel sitzen kann, waehrend Kalender-Posts weiter
	// in den Kalender-Channel gehen.
	homeCid atomic.Value // string
	// connSince = Zeitpunkt des letzten erfolgreichen Connects —
	// Module nutzen ihn, um den initialem notifycliententerview-
	// Snapshot-Burst (alle Online-User "joinen") von echten Joins
	// zu unterscheiden.
	connSince atomic.Value // time.Time
	// posMu serialisiert Channel-Position (clientmove) + Channel-
	// Posts — PostToChannel haelt das Lock ueber move→send→move
	// zurueck, damit keine fremde SendChannel dazwischen rutscht
	// (sonst landet sie im Feed-Channel).
	posMu sync.Mutex

	// NotifyFunc wird an jede (neu verbundene) Session gehaengt.
	NotifyFunc func(name string, props map[string]string)
	// ConnectedFunc feuert nach erfolgreichem (Re-)Connect+Init.
	ConnectedFunc func()
}

func New(cfg *config.Runtime, log *slog.Logger) *Session {
	return &Session{cfg: cfg, log: log}
}

// Run = Connect-Loop (blockierend; ctx bricht ab).
func (s *Session) Run(ctx context.Context) {
	backoff := 3 * time.Second
	for {
		if ctx.Err() != nil {
			if c := s.cur.Load(); c != nil {
				c.Close()
			}
			return
		}
		if err := s.connectOnce(); err != nil {
			s.log.Warn("connect fehlgeschlagen", "err", err,
				"retry", backoff)
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return
			}
			if backoff < 60*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 3 * time.Second
		// Warten bis die Session abbricht (DropFunc schliesst dropped)
		c := s.cur.Load()
		select {
		case <-c.Done():
		case <-ctx.Done():
			c.Close()
			return
		}
		s.cur.Store(nil)
		s.log.Warn("query-session abgebrochen — reconnect",
			"in", backoff)
	}
}

// connectOnce: eine komplette Session (SSH + use + nick + register).
func (s *Session) connectOnce() error {
	snap := s.cfg.Snapshot()
	qc := snap.Query
	cl := query.New(qc.Host, qc.Port, qc.User, qc.Password,
		qc.HostKeySHA256, qc.ThrottleMs, s.log)
	cl.NotifyFunc = s.NotifyFunc
	if err := cl.Connect(); err != nil {
		return err
	}
	// Bindung an den vServer
	if r := cl.Exec((&query.Command{Name: "use"}).P("sid",
		fmt.Sprint(qc.Sid))); !r.OK {
		cl.Close()
		return fmt.Errorf("use sid=%d: %s", qc.Sid, r.Message)
	}
	// Bot-Name setzen
	cl.Exec((&query.Command{Name: "clientupdate"}).
		P("client_nickname", snap.Bot.Name))
	// selfClid explizit leeren — schlaegt whoami fehl, darf kein
	// toter clid aus der vorigen Session stehen bleiben (clids
	// werden vom Server neu vergeben → falsche Selbst-Filter).
	s.selfClid.Store("")
	if r := cl.Exec(&query.Command{Name: "whoami"}); r.OK &&
		len(r.Rows) > 0 {
		s.selfClid.Store(r.Rows[0]["client_id"])
	}
	// Kalender-Channel = Postziel (calCid); Ruhe-Channel = homeCid
	// (bot.home_channel, Fallback Kalender) — dorthin ziehen →
	// sichtbar + dessen Channel-Chat ist die Command-Flaeche.
	// Beide vorher zuruecksetzen — sonst bleiben bei geloeschten
	// Channels tote cids aus der vorigen Session stehen.
	s.calCid.Store("")
	s.homeCid.Store("")
	if cid := s.findChannel(cl, snap.Calendar.ChannelName); cid != "" {
		s.calCid.Store(cid)
	}
	home := snap.Bot.HomeChannel
	if home == "" {
		home = snap.Calendar.ChannelName
	}
	if cid := s.findChannel(cl, home); cid != "" {
		s.homeCid.Store(cid)
		if me, _ := s.selfClid.Load().(string); me != "" {
			if r := cl.Exec((&query.Command{Name: "clientmove"}).
				P("clid", me).P("cid", cid)); !r.OK &&
				r.Message != "already member of channel" {
				// "already member" = Bot landet eh im Default-Channel —
				// idempotent, keine Warnung wert.
				s.log.Warn("clientmove home", "err", r.Message)
			}
		}
	} else if home != "" {
		// Ohne homeCid bleibt der Bot im Default-Channel — Channel-
		// Befehle laufen dann dort, nicht im gewollten Channel.
		s.log.Warn("home-channel nicht gefunden", "channel", home)
	}
	// connSince VOR den Registern setzen: der enterview-Burst der
	// View-Fills beginnt mit dem ersten servernotifyregister —
	// die Grace-Fenster der Module (onboard/audit) muessen dann
	// schon gelten, sonst werden Snapshot-User als Joins geloggt.
	s.connSince.Store(time.Now())
	// PM- + Channel-Notifies abonnieren; "server" (Join/Leave/
	// Move-Events) nur wenn ein Modul sie braucht (onboard/
	// automod/audit); "channel" (Channel-CRUD) nur fuer audit.
	events := []string{"textprivate", "textchannel", "textserver"}
	if snap.Features.Onboard || snap.Features.AutoMod ||
		snap.Features.Audit {
		events = append(events, "server")
	}
	for _, ev := range events {
		if r := cl.Exec((&query.Command{Name: "servernotifyregister"}).
			P("event", ev)); !r.OK {
			s.log.Warn("notifyregister", "event", ev, "err", r.Message)
		}
	}
	if snap.Features.Audit {
		if r := cl.Exec((&query.Command{Name: "servernotifyregister"}).
			P("event", "channel").P("id", "0")); !r.OK {
			s.log.Warn("notifyregister", "event", "channel",
				"err", r.Message)
		}
	}
	s.cur.Store(cl)
	s.log.Info("query-session steht", "host", qc.Host, "sid", qc.Sid)
	if s.ConnectedFunc != nil {
		go s.ConnectedFunc()
	}
	return nil
}

// Exec leitet an die aktuelle Session (oder Fehler wenn down).
func (s *Session) Exec(c *query.Command) query.Result {
	cl := s.cur.Load()
	if cl == nil {
		return query.Result{Code: -11, Message: query.ErrDropped.Error()}
	}
	return cl.Exec(c)
}

// IsOpen = Verbindung steht.
func (s *Session) IsOpen() bool {
	cl := s.cur.Load()
	return cl != nil && cl.IsOpen()
}

// SendPM = private Nachricht an clid.
func (s *Session) SendPM(clid, msg string) query.Result {
	return s.Exec((&query.Command{Name: "sendtextmessage"}).
		P("targetmode", "1").P("target", clid).P("msg", msg))
}

// SelfClid = eigener Client-ID (nach Connect).
func (s *Session) SelfClid() string {
	v, _ := s.selfClid.Load().(string)
	return v
}

// CalCid = cid des Kalender-Channels (nach Connect, "" wenn nicht da).
func (s *Session) CalCid() string {
	v, _ := s.calCid.Load().(string)
	return v
}

// HomeCid = cid des Ruhe-Channels (bot.home_channel, Fallback
// Kalender) — dort sitzt der Query-Client und sieht den Chat.
func (s *Session) HomeCid() string {
	v, _ := s.homeCid.Load().(string)
	return v
}

// ConnectedAt = Zeitpunkt des letzten erfolgreichen Connects
// (Zero-Time wenn noch nie verbunden).
func (s *Session) ConnectedAt() time.Time {
	v, _ := s.connSince.Load().(time.Time)
	return v
}

// SetCalCid aktualisiert die cid, wenn der Channel nachtraeglich
// angelegt wurde (syncui findet/legt ihn beim Render). Deckt auch
// homeCid, solange der Home-Channel auf den Kalender-Fallback
// zeigt (kein explizites bot.home_channel).
func (s *Session) SetCalCid(cid string) {
	s.calCid.Store(cid)
	if s.cfg.Snapshot().Bot.HomeChannel == "" {
		s.homeCid.Store(cid)
	}
}

// SendChannel sendet Text in einen Channel (targetmode=2).
// ACHTUNG (TS6, help sendtextmessage): bei targetmode=2|3 wird
// `target` ignoriert — die Nachricht geht IMMER in den Channel,
// in dem der Query-Client gerade sitzt. Fuer Fremd-Channel
// PostToChannel nutzen (atomarer Move).
func (s *Session) SendChannel(cid, msg string) query.Result {
	s.posMu.Lock()
	defer s.posMu.Unlock()
	return s.sendChannel(cid, msg)
}

// sendChannel ohne Lock (intern — Caller haelt posMu).
func (s *Session) sendChannel(cid, msg string) query.Result {
	return s.Exec((&query.Command{Name: "sendtextmessage"}).
		P("targetmode", "2").P("target", cid).P("msg", msg))
}

// ClientMove zieht den Query-Client in einen anderen Channel.
func (s *Session) ClientMove(cid string) query.Result {
	s.posMu.Lock()
	defer s.posMu.Unlock()
	return s.clientMove(cid)
}

// clientMove ohne Lock (intern — Caller haelt posMu).
func (s *Session) clientMove(cid string) query.Result {
	me := s.SelfClid()
	if me == "" {
		return query.Result{Code: -11,
			Message: query.ErrDropped.Error()}
	}
	return s.Exec((&query.Command{Name: "clientmove"}).
		P("clid", me).P("cid", cid))
}

// PostToChannel postet Zeilen in den Channel <cid> — Anzahl der
// gesendeten Zeilen zurueck. Da TS6 `target` bei targetmode=2
// ignoriert, wird der Query-Client atomar (posMu) hin- und
// zurueckgemoved: move→send→move-home. Alle anderen Channel-
// Sends warten in der Zeit (kurzes Blockieren statt Fehlrouting).
func (s *Session) PostToChannel(cid string, lines []string) int {
	s.posMu.Lock()
	defer s.posMu.Unlock()
	home := s.HomeCid()
	if home == "" {
		home = s.CalCid()
	}
	if home == "" {
		// Kein Ruhe-/Kalender-Channel aufgeloest → aktuelle
		// Position via whoami merken, sonst bliebe der Client
		// nach dem Post im Ziel-Channel sitzen (Drift).
		home = s.selfChannel()
	}
	moved := false
	if cid != "" && cid != home {
		if r := s.clientMove(cid); !r.OK {
			s.log.Warn("post: move zu channel fehlgeschlagen",
				"cid", cid, "err", r.Message)
			return 0
		}
		moved = true
	}
	sent := 0
	for _, l := range lines {
		if r := s.sendChannel(cid, l); !r.OK {
			s.log.Warn("post: send fehlgeschlagen",
				"cid", cid, "err", r.Message)
			break
		}
		sent++
	}
	if moved && home != "" {
		if r := s.clientMove(home); !r.OK {
			s.log.Warn("post: rueck-move fehlgeschlagen",
				"home", home, "err", r.Message)
		}
	}
	return sent
}

// selfChannel = cid des Channels, in dem der Query-Client gerade
// steht (whoami) — "" bei Fehler. Intern, Caller haelt posMu.
func (s *Session) selfChannel() string {
	r := s.Exec(&query.Command{Name: "whoami"})
	if !r.OK || len(r.Rows) == 0 {
		return ""
	}
	return r.Rows[0]["client_channel_id"]
}

// ServerGroupAddClient vergibt Servergruppe <sgid> an <cldbid>.
func (s *Session) ServerGroupAddClient(sgid, cldbid string) query.Result {
	return s.Exec((&query.Command{Name: "servergroupaddclient"}).
		P("sgid", sgid).P("cldbid", cldbid))
}

// ServerGroupDelClient nimmt <cldbid> die Servergruppe <sgid> weg
// (Unmute-Pfad des automod-Moduls).
func (s *Session) ServerGroupDelClient(sgid, cldbid string) query.Result {
	return s.Exec((&query.Command{Name: "servergroupdelclient"}).
		P("sgid", sgid).P("cldbid", cldbid))
}

// PrivilegeKeyAdd erzeugt einen Einmal-Privilege-Key (tokentype=0)
// fuer Servergruppe <sgid> — "" bei Fehler.
func (s *Session) PrivilegeKeyAdd(sgid, desc string) (string, error) {
	r := s.Exec((&query.Command{Name: "privilegekeyadd"}).
		P("tokentype", "0").P("tokenid1", sgid).P("tokenid2", "0").
		P("tokendescription", desc))
	if !r.OK || len(r.Rows) == 0 {
		return "", fmt.Errorf("privilegekeyadd: %s", r.Message)
	}
	return r.Rows[0]["token"], nil
}

// ChannelCid loest einen Channel-Namen auf die cid auf
// ("" = nicht gefunden oder Session down). Fuer Module, die in
// beliebige Channel posten (Webhooks-Feeds o.ae.).
func (s *Session) ChannelCid(name string) string {
	cl := s.cur.Load()
	if cl == nil {
		return ""
	}
	return s.findChannel(cl, name)
}

// findChannel sucht cid per (unescaped) channel_name.
func (s *Session) findChannel(cl *query.Client, name string) string {
	if name == "" {
		return ""
	}
	r := cl.Exec(&query.Command{Name: "channellist"})
	if !r.OK {
		return ""
	}
	for _, row := range r.Rows {
		if row["channel_name"] == name {
			return row["cid"]
		}
	}
	return ""
}

// ClientDBID loest clid → cldbid + nickname + servergroups +
// client_type auf (1 = ServerQuery-/WebQuery-Client).
func (s *Session) ClientDBID(clid string) (cldbid, nick string,
	sgs []string, ctype string) {
	r := s.Exec((&query.Command{Name: "clientinfo"}).P("clid", clid))
	if !r.OK || len(r.Rows) == 0 {
		return "", "", nil, ""
	}
	row := r.Rows[0]
	return row["client_database_id"], row["client_nickname"],
		splitList(row["client_servergroups"]), row["client_type"]
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	out := []string{}
	for _, p := range splitComma(s) {
		out = append(out, p)
	}
	return out
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ',' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
