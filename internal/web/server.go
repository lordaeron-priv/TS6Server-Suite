// Package web = eingebettete Browser-UI.
//
// Rechtemodell (3 Stufen):
//   - Gast (nur Lesen)
//   - verifizierter User (!kalender-Token-Login): RSVP + Events anlegen,
//     eigene verwalten — abhaengig von planner/admin-Rechten aus sgs
//   - Admin (admin_token oder sg-Admin): alles
package web

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lordaeron-priv/ts6-calbot/internal/config"
	"github.com/lordaeron-priv/ts6-calbot/internal/store"
)

//go:embed templates static
var content embed.FS

// TokenRedeemer = Fassade zum Bot (Einmal-Tokens aus !kalender).
type TokenRedeemer interface {
	RedeemToken(token string) (cldbid, nick string, sgs []string, ok bool)
}

type session struct {
	cldbid, nick string
	sgs          []string
	admin        bool
	expires      time.Time
}

// Server = HTTP-UI.
type Server struct {
	cfg *config.Config
	st  *store.Store
	bot TokenRedeemer
	log *slog.Logger
	tpl *template.Template

	mu       sync.Mutex
	sessions map[string]session
	OnChange func() // Sync-Trigger
}

func New(cfg *config.Config, st *store.Store, bot TokenRedeemer,
	log *slog.Logger) (*Server, error) {
	tpl, err := template.ParseFS(content, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}
	return &Server{cfg: cfg, st: st, bot: bot, log: log, tpl: tpl,
		sessions: map[string]session{}}, nil
}

// Run startet den HTTP-Server (blockierend — via go).
func (s *Server) Run() error {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(content))
	mux.HandleFunc("GET /{$}", s.list)
	mux.HandleFunc("GET /e/{id}", s.detail)
	mux.HandleFunc("POST /e/{id}/rsvp", s.rsvp)
	mux.HandleFunc("GET /auth", s.auth)
	mux.HandleFunc("GET /new", s.gated(s.newForm))
	mux.HandleFunc("POST /new", s.gated(s.create))
	mux.HandleFunc("POST /e/{id}/edit", s.gated(s.edit))
	mux.HandleFunc("POST /e/{id}/delete", s.gated(s.del))
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	s.log.Info("web-ui", "listen", s.cfg.Web.Listen)
	return http.ListenAndServe(s.cfg.Web.Listen, mux)
}

// ---------- Sessions ----------

func (s *Server) getSession(r *http.Request) (session, bool) {
	c, err := r.Cookie("rc_session")
	if err != nil {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	se, ok := s.sessions[c.Value]
	if !ok || time.Now().After(se.expires) {
		return session{}, false
	}
	return se, true
}

func (s *Server) newSession(w http.ResponseWriter, se session) {
	b := make([]byte, 16)
	rand.Read(b)
	sid := hex.EncodeToString(b)
	se.expires = time.Now().Add(12 * time.Hour)
	s.mu.Lock()
	s.sessions[sid] = se
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: "rc_session", Value: sid, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Expires: se.expires,
	})
}

// canPlan = Session darf Events anlegen/verwalten.
func (s *Server) canPlan(se session) bool {
	return se.admin ||
		s.cfg.IsPlanner(se.cldbid, se.sgs)
}

// gated = eingeloggt + Planer-Recht nötig.
func (s *Server) gated(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		se, ok := s.getSession(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if !s.canPlan(se) {
			http.Error(w, "keine Planer-Rechte", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// ---------- Auth ----------

// auth = Einmal-Token-Login aus !kalender (/auth?t=...).
func (s *Server) auth(w http.ResponseWriter, r *http.Request) {
	t := r.URL.Query().Get("t")
	cldbid, nick, sgs, ok := s.bot.RedeemToken(t)
	if !ok {
		http.Error(w, "Token ungueltig oder abgelaufen — !kalender neu senden",
			http.StatusForbidden)
		return
	}
	s.newSession(w, session{cldbid: cldbid, nick: nick, sgs: sgs})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	s.tpl.ExecuteTemplate(w, "login.html", nil)
}

// login = Admin-Token (Vollzugriff) oder nick+Einmal-Token.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if tok := strings.TrimSpace(r.FormValue("token")); tok != "" {
		if s.cfg.Web.AdminToken != "" && tok == s.cfg.Web.AdminToken {
			s.newSession(w, session{admin: true, nick: "Admin"})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		// nick+token-Pfad (ohne klickbaren Link, z.B. PublicURL leer)
		nick := strings.TrimSpace(r.FormValue("nick"))
		if cldbid, n, sgs, ok := s.bot.RedeemToken(tok); ok &&
			strings.EqualFold(n, nick) {
			s.newSession(w, session{cldbid: cldbid, nick: n, sgs: sgs})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		http.Error(w, "Login fehlgeschlagen", http.StatusForbidden)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("rc_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------- RSVP (eingeloggte User) ----------

func (s *Server) rsvp(w http.ResponseWriter, r *http.Request) {
	se, ok := s.getSession(r)
	if !ok || se.cldbid == "" {
		http.Error(w, "nicht eingeloggt — !kalender", http.StatusForbidden)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if _, err := s.st.GetEvent(id); err != nil {
		http.NotFound(w, r)
		return
	}
	state := r.FormValue("state")
	if state != "yes" && state != "no" && state != "maybe" {
		http.Error(w, "bad state", http.StatusBadRequest)
		return
	}
	if err := s.st.SetRSVP(&store.RSVP{
		EventID: id, Cldbid: se.cldbid, Name: se.nick, State: state,
		Note: strings.TrimSpace(r.FormValue("note")),
		UpdatedTS: time.Now().Unix(),
	}); err != nil {
		http.Error(w, "db", http.StatusInternalServerError)
		return
	}
	s.changed()
	http.Redirect(w, r, "/e/"+r.PathValue("id"), http.StatusSeeOther)
}

// ---------- Views ----------

type vm struct {
	Events    []eventVM
	LoggedIn  bool
	CanPlan   bool
	Nick      string
	PublicURL string
}

type eventVM struct {
	store.Event
	StartStr   string
	StartLocal string // datetime-local fuer Edit-Form
	Yes        int
	Maybe      int
	No         int
	MyState    string // RSVP des eingeloggten Users
	RSVPs      []store.RSVP
}

func (s *Server) toVM(e store.Event, se session) eventVM {
	rsvps, _ := s.st.ListRSVPs(e.ID)
	v := eventVM{Event: e,
		StartStr:   time.Unix(e.StartTS, 0).Format("02.01.2006 15:04"),
		StartLocal: time.Unix(e.StartTS, 0).Format("2006-01-02T15:04"),
		RSVPs:      rsvps}
	for _, r := range rsvps {
		switch r.State {
		case "yes":
			v.Yes++
		case "maybe":
			v.Maybe++
		case "no":
			v.No++
		}
		if r.Cldbid == se.cldbid {
			v.MyState = r.State
		}
	}
	return v
}

func (s *Server) baseVM(r *http.Request) vm {
	se, ok := s.getSession(r)
	m := vm{LoggedIn: ok, Nick: se.nick,
		CanPlan: ok && s.canPlan(se), PublicURL: s.cfg.Web.PublicURL}
	return m
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	se, _ := s.getSession(r)
	evs, _ := s.st.ListEvents(0, se.admin)
	m := s.baseVM(r)
	for _, e := range evs {
		m.Events = append(m.Events, s.toVM(e, se))
	}
	s.tpl.ExecuteTemplate(w, "list.html", m)
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request) {
	se, _ := s.getSession(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	e, err := s.st.GetEvent(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.tpl.ExecuteTemplate(w, "detail.html", struct {
		eventVM
		LoggedIn  bool
		CanPlan   bool
		CanEdit   bool // Ersteller oder Admin
		Nick      string
		PublicURL string
	}{s.toVM(*e, se), se.cldbid != "" || se.admin,
		se.admin || s.cfg.IsPlanner(se.cldbid, se.sgs),
		se.admin || e.CreatedBy == se.cldbid,
		se.nick, s.cfg.Web.PublicURL})
}

func (s *Server) newForm(w http.ResponseWriter, r *http.Request) {
	s.tpl.ExecuteTemplate(w, "form.html", s.baseVM(r))
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	se, _ := s.getSession(r)
	e, ok := s.formEvent(r, nil)
	if !ok {
		http.Error(w, "invalid", http.StatusBadRequest)
		return
	}
	e.CreatedBy = se.cldbid
	if _, err := s.st.CreateEvent(e); err != nil {
		http.Error(w, "db", http.StatusInternalServerError)
		return
	}
	s.changed()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) edit(w http.ResponseWriter, r *http.Request) {
	se, _ := s.getSession(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	old, err := s.st.GetEvent(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if !se.admin && old.CreatedBy != se.cldbid {
		http.Error(w, "nur eigene Events", http.StatusForbidden)
		return
	}
	if _, ok := s.formEvent(r, old); !ok {
		http.Error(w, "invalid", http.StatusBadRequest)
		return
	}
	if err := s.st.UpdateEvent(old); err != nil {
		http.Error(w, "db", http.StatusInternalServerError)
		return
	}
	s.changed()
	http.Redirect(w, r, "/e/"+r.PathValue("id"), http.StatusSeeOther)
}

func (s *Server) del(w http.ResponseWriter, r *http.Request) {
	se, _ := s.getSession(r)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e, err := s.st.GetEvent(id); err == nil {
		if !se.admin && e.CreatedBy != se.cldbid {
			http.Error(w, "nur eigene Events", http.StatusForbidden)
			return
		}
		e.State = "cancelled"
		s.st.UpdateEvent(e)
		s.changed()
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// formEvent mappt Formularfelder aufs Event (in old schreiben oder neu).
func (s *Server) formEvent(r *http.Request, old *store.Event) (*store.Event, bool) {
	title := strings.TrimSpace(r.FormValue("title"))
	dt := strings.TrimSpace(r.FormValue("start"))
	dur, _ := strconv.Atoi(r.FormValue("duration"))
	if title == "" || dt == "" || dur <= 0 {
		return nil, false
	}
	start, err := time.ParseInLocation("2006-01-02T15:04", dt, time.Local)
	if err != nil {
		return nil, false
	}
	e := old
	if e == nil {
		e = &store.Event{CreatedTS: time.Now().Unix()}
	}
	e.Title = title
	e.StartTS = start.Unix()
	e.DurationMin = dur
	e.Description = strings.TrimSpace(r.FormValue("description"))
	e.ChannelName = strings.TrimSpace(r.FormValue("channel_name"))
	e.TempChannel = r.FormValue("temp_channel") == "on"
	if rm, err := strconv.Atoi(r.FormValue("remind_min")); err == nil && rm >= 0 {
		e.RemindMin = rm
	} else if e.RemindMin == 0 {
		e.RemindMin = s.cfg.Remind.DefaultMin
	}
	return e, true
}

func (s *Server) changed() {
	if s.OnChange != nil {
		go s.OnChange()
	}
}
