// Package web = eingebettete Browser-UI (oeffentlich lesbar,
// Admin-Funktionen per Token-Login mit Session-Cookie).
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

// Server = HTTP-UI.
type Server struct {
	cfg *config.Config
	st  *store.Store
	log *slog.Logger
	tpl *template.Template

	mu       sync.Mutex
	sessions map[string]time.Time // token → Ablauf
	OnChange func()               // Sync-Trigger
}

func New(cfg *config.Config, st *store.Store, log *slog.Logger) (*Server, error) {
	tpl, err := template.ParseFS(content, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("templates: %w", err)
	}
	return &Server{cfg: cfg, st: st, log: log, tpl: tpl,
		sessions: map[string]time.Time{}}, nil
}

// Run startet den HTTP-Server (blockierend — via go).
func (s *Server) Run() error {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(content))
	mux.HandleFunc("GET /{$}", s.list)
	mux.HandleFunc("GET /e/{id}", s.detail)
	mux.HandleFunc("GET /new", s.admin(s.newForm))
	mux.HandleFunc("POST /new", s.admin(s.create))
	mux.HandleFunc("POST /e/{id}/edit", s.admin(s.edit))
	mux.HandleFunc("POST /e/{id}/delete", s.admin(s.del))
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", s.logout)
	s.log.Info("web-ui", "listen", s.cfg.Web.Listen)
	return http.ListenAndServe(s.cfg.Web.Listen, s.logReq(mux))
}

func (s *Server) logReq(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	})
}

// ---------- Auth ----------

func (s *Server) isAdmin(r *http.Request) bool {
	c, err := r.Cookie("rc_session")
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[c.Value]
	return ok && time.Now().Before(exp)
}

func (s *Server) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAdmin(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	s.tpl.ExecuteTemplate(w, "login.html", nil)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.FormValue("token"))
	if s.cfg.Web.AdminToken == "" || tok != s.cfg.Web.AdminToken {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	b := make([]byte, 16)
	rand.Read(b)
	sid := hex.EncodeToString(b)
	s.mu.Lock()
	s.sessions[sid] = time.Now().Add(12 * time.Hour)
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: "rc_session", Value: sid, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Expires: time.Now().Add(12 * time.Hour),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("rc_session"); err == nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------- Views ----------

type vm struct {
	Events    []eventVM
	IsAdmin   bool
	PublicURL string
}

type eventVM struct {
	store.Event
	StartStr   string
	StartLocal string // datetime-local fuer Edit-Form
	Yes        int
	Maybe      int
	No         int
	RSVPs      []store.RSVP
}

func (s *Server) toVM(e store.Event) eventVM {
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
	}
	return v
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	evs, _ := s.st.ListEvents(0, s.isAdmin(r))
	m := vm{IsAdmin: s.isAdmin(r), PublicURL: s.cfg.Web.PublicURL}
	for _, e := range evs {
		m.Events = append(m.Events, s.toVM(e))
	}
	s.tpl.ExecuteTemplate(w, "list.html", m)
}

func (s *Server) detail(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	e, err := s.st.GetEvent(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.tpl.ExecuteTemplate(w, "detail.html", struct {
		eventVM
		IsAdmin bool
	}{s.toVM(*e), s.isAdmin(r)})
}

func (s *Server) newForm(w http.ResponseWriter, r *http.Request) {
	s.tpl.ExecuteTemplate(w, "form.html", vm{IsAdmin: true})
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	e, ok := s.formEvent(r, nil)
	if !ok {
		http.Error(w, "invalid", http.StatusBadRequest)
		return
	}
	if _, err := s.st.CreateEvent(e); err != nil {
		http.Error(w, "db", http.StatusInternalServerError)
		return
	}
	s.changed()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) edit(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	old, err := s.st.GetEvent(id)
	if err != nil {
		http.NotFound(w, r)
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
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if e, err := s.st.GetEvent(id); err == nil {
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
		e = &store.Event{CreatedBy: "web", CreatedTS: time.Now().Unix()}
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
