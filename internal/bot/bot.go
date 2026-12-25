// Package bot = PM-Command-Handler (!events, !rsvp, ...).
//
// Nutzer schreiben dem Query-Client eine private Nachricht —
// notifytextmessage loest den Router aus. Nur offizielles
// ServerQuery, kein Voice-Protokoll.
package bot

import (
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/lordaeron-priv/ts6-calbot/internal/cal"
	"github.com/lordaeron-priv/ts6-calbot/internal/config"
	"github.com/lordaeron-priv/ts6-calbot/internal/i18n"
	"github.com/lordaeron-priv/ts6-calbot/internal/query"
	"github.com/lordaeron-priv/ts6-calbot/internal/store"
)

// QueryAPI = die vom Bot genutzte Query-Funktion (dienlich fuer Tests).
type QueryAPI interface {
	Exec(c *query.Command) query.Result
	SendPM(clid, msg string) query.Result
	ClientDBID(clid string) (cldbid, nick string, sgs []string)
}

// Bot verarbeitet PM-Kommandos.
type Bot struct {
	cfg *config.Config
	st  *store.Store
	q   QueryAPI
	log *slog.Logger
	lang string
	OnChange func() // Sync-Trigger (Kalender-Channel neu rendern)
}

func New(cfg *config.Config, st *store.Store, q QueryAPI,
	log *slog.Logger) *Bot {
	return &Bot{cfg: cfg, st: st, q: q, log: log, lang: cfg.Bot.Lang}
}

// HandleTextMessage — aus notifytextmessage.
// invokerclid = clid des Schreibers (Query-Client-Ziel, targetmode=1).
func (b *Bot) HandleTextMessage(props map[string]string) {
	if props["targetmode"] != "1" { // nur private Nachrichten an uns
		return
	}
	msg := strings.TrimSpace(props["msg"])
	if !strings.HasPrefix(msg, "!") {
		return
	}
	clid := props["invokerid"]
	if clid == "" {
		return
	}
	cldbid, nick, sgs := b.q.ClientDBID(clid)
	parts := strings.Fields(msg)
	cmd := strings.ToLower(strings.TrimPrefix(parts[0], "!"))
	args := parts[1:]

	var reply string
	switch cmd {
	case "help":
		reply = i18n.T(b.lang, "help")
	case "events", "list":
		reply = b.cmdEvents()
	case "event":
		reply = b.cmdEvent(args)
	case "rsvp":
		reply = b.cmdRSVP(cldbid, nick, args)
	case "me":
		reply = b.cmdMe(cldbid, nick)
	case "add":
		if !b.cfg.IsAdmin(cldbid, sgs) {
			reply = i18n.T(b.lang, "admin_only")
		} else {
			reply = b.cmdAdd(args, nick)
		}
	case "cancel":
		if !b.cfg.IsAdmin(cldbid, sgs) {
			reply = i18n.T(b.lang, "admin_only")
		} else {
			reply = b.cmdCancel(args)
		}
	default:
		reply = i18n.T(b.lang, "help")
	}
	for _, line := range strings.Split(reply, "\n") {
		b.q.SendPM(clid, line)
	}
}

func (b *Bot) cmdEvents() string {
	evs, err := b.st.ListEvents(time.Now().Unix(), false)
	if err != nil || len(evs) == 0 {
		return i18n.T(b.lang, "no_events")
	}
	var sb strings.Builder
	sb.WriteString(i18n.T(b.lang, "events_header"))
	for _, e := range evs {
		yes := countYes(b.st, e.ID)
		sb.WriteString("\n" + i18n.T(b.lang, "event_line",
			e.ID, e.Title, time.Unix(e.StartTS, 0).Format("02.01. 15:04"),
			e.DurationMin, yes))
	}
	return sb.String()
}

func (b *Bot) cmdEvent(args []string) string {
	id, ok := atoiArg(args, 0)
	if !ok {
		return i18n.T(b.lang, "help")
	}
	e, err := b.st.GetEvent(id)
	if err != nil {
		return i18n.T(b.lang, "event_not_found", id)
	}
	rsvps, _ := b.st.ListRSVPs(id)
	return cal.FormatEvent(b.lang, e, rsvps)
}

func (b *Bot) cmdRSVP(cldbid, nick string, args []string) string {
	id, ok := atoiArg(args, 0)
	if !ok || len(args) < 2 {
		return i18n.T(b.lang, "help")
	}
	state, ok := cal.ParseState(args[1])
	if !ok {
		return i18n.T(b.lang, "rsvp_bad_state")
	}
	if _, err := b.st.GetEvent(id); err != nil {
		return i18n.T(b.lang, "event_not_found", id)
	}
	note := ""
	if len(args) > 2 {
		note = strings.Join(args[2:], " ")
	}
	if err := b.st.SetRSVP(&store.RSVP{
		EventID: id, Cldbid: cldbid, Name: nick, State: state,
		Note: note, UpdatedTS: time.Now().Unix(),
	}); err != nil {
		return "db error"
	}
	if b.OnChange != nil {
		go b.OnChange()
	}
	return i18n.T(b.lang, "rsvp_saved", id, state)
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
		return i18n.T(b.lang, "no_events")
	}
	return sb.String()[1:]
}

func (b *Bot) cmdAdd(args []string, nick string) string {
	joined := strings.Join(args, " ")
	parts := strings.Split(joined, "|")
	if len(parts) < 3 {
		return i18n.T(b.lang, "usage_add")
	}
	start, err := time.ParseInLocation("2006-01-02 15:04",
		strings.TrimSpace(parts[1]), time.Local)
	if err != nil {
		return i18n.T(b.lang, "usage_add")
	}
	dur, err := strconv.Atoi(strings.TrimSpace(parts[2]))
	if err != nil || dur <= 0 {
		return i18n.T(b.lang, "usage_add")
	}
	e := &store.Event{
		Title:       strings.TrimSpace(parts[0]),
		StartTS:     start.Unix(),
		DurationMin: dur,
		CreatedBy:   nick,
		CreatedTS:   time.Now().Unix(),
		RemindMin:   b.cfg.Remind.DefaultMin,
	}
	if len(parts) > 3 {
		e.Description = strings.TrimSpace(parts[3])
	}
	id, err := b.st.CreateEvent(e)
	if err != nil {
		return "db error"
	}
	if b.OnChange != nil {
		go b.OnChange()
	}
	return i18n.T(b.lang, "added", id, e.Title)
}

func (b *Bot) cmdCancel(args []string) string {
	id, ok := atoiArg(args, 0)
	if !ok {
		return i18n.T(b.lang, "usage_cancel")
	}
	e, err := b.st.GetEvent(id)
	if err != nil {
		return i18n.T(b.lang, "event_not_found", id)
	}
	e.State = "cancelled"
	if err := b.st.UpdateEvent(e); err != nil {
		return "db error"
	}
	if b.OnChange != nil {
		go b.OnChange()
	}
	return i18n.T(b.lang, "cancelled", id)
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
		if r.State == "yes" {
			n++
		}
	}
	return n
}
