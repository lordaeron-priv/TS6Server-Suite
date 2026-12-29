package web

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/automod"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/onboard"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

type testBot struct{}

func (testBot) RedeemToken(string) (string, string, []string,
	bool, string, bool) {
	return "", "", nil, false, "", false
}
func (testBot) RedeemTokenFor(string, string) (string, string,
	[]string, bool) {
	return "", "", nil, false
}
func (testBot) PMUser(string, string)      {}
func (testBot) AnnounceEvent(*store.Event) {}

// tokBot loest genau den Token "good" ein (Action-Link-Tests).
type tokBot struct{ testBot }

func (tokBot) RedeemToken(t string) (string, string, []string,
	bool, string, bool) {
	if t == "good" {
		return "9", "Gandalf", []string{"7"}, false, "", true
	}
	return "", "", nil, false, "", false
}

// fakeGate = CommunityGate-Fassade (zeichnet approve/memberkey auf).
type fakeGate struct {
	approved, keyed string
}

func (f *fakeGate) PendingVouches() []onboard.PendingVouch {
	return []onboard.PendingVouch{{GuestCldbid: "5", Nick: "Gast",
		Clid: "3", Votes: 2}}
}
func (f *fakeGate) Approve(g, ac, an string) error {
	f.approved = g
	return nil
}
func (f *fakeGate) MemberKey(g, ac, an string) (string, bool, error) {
	f.keyed = g
	return "KEY123", false, nil
}

func newTestServer(t *testing.T) (*Server, *config.Runtime, *store.Store) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Bot.Name = "TestBot"
	cfg.Bot.Lang = "de"
	cfg.Bot.TokenMin = 30
	cfg.Web.Listen = "127.0.0.1:0"
	cfg.Web.AdminToken = "secret"
	cfg.Web.Theme = "wow"
	cfg.Web.ThemeCSS = "/static/style.css"
	cfg.Web.PublicURL = "http://example.test"
	cfg.Calendar.ChannelName = "Kalender"
	cfg.Calendar.ChannelDesc = "Raidkalender"
	cfg.Calendar.Admins = []string{"1"}
	cfg.Calendar.Planners = []string{"2"}
	cfg.Remind.DefaultMin = 15
	cfg.Remind.TickSec = 60
	rt := config.NewRuntime(cfg)

	st, err := store.Open(filepath.Join(t.TempDir(), "raidcal.db"))
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(rt, st, testBot{}, log)
	if err != nil {
		t.Fatalf("web New: %v", err)
	}
	return srv, rt, st
}

func TestRuntimeLanguageIsReadFromCurrentSnapshot(t *testing.T) {
	srv, rt, _ := newTestServer(t)
	r := httptest.NewRequest("GET", "/", nil)
	if got := srv.langOf(r); got != "de" {
		t.Fatalf("initial lang = %q", got)
	}
	rt.ApplySetting("bot.lang", "en")
	if got := srv.langOf(r); got != "en" {
		t.Fatalf("updated lang = %q", got)
	}
}

// TestAdminSaveConcurrentWithReaders ist vor allem fuer den
// Race-Detector gedacht: adminSave mutiert die effektive Config,
// waehrend die gleichen Render-/Rechtepfade wie im Produktivbetrieb
// parallel Snapshots lesen.
func TestAdminSaveConcurrentWithReaders(t *testing.T) {
	srv, _, _ := newTestServer(t)
	readerReq := httptest.NewRequest("GET", "/", nil)
	se := session{cldbid: "2", nick: "Planner", sgs: []string{"7"}}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			theme := "horde"
			lang := "en"
			if i%2 == 1 {
				theme = "alliance"
				lang = "de"
			}
			for n := 0; n < 12; n++ {
				form := url.Values{
					"k_web.theme":          {theme},
					"k_web.public_url":     {"http://example.test"},
					"k_bot.lang":           {lang},
					"k_bot.token_min":      {"30"},
					"k_calendar.admins":    {"1,3"},
					"k_calendar.planners":  {"2,sg:7"},
					"k_remind.default_min": {"15"},
				}
				req := httptest.NewRequest("POST", "/admin",
					strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				rec := httptest.NewRecorder()
				srv.adminSave(rec, req)
				if rec.Code != 303 {
					t.Errorf("adminSave status = %d", rec.Code)
					return
				}
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				_ = srv.baseVM(readerReq)
				_ = srv.langOf(readerReq)
				_ = srv.canPlan(se)
				rec := httptest.NewRecorder()
				srv.writeICS(rec, readerReq, nil)
			}
		}()
	}
	wg.Wait()
}

// One-Click-Flow: /auth?t=&e=&a= loest Token ein, legt die Session
// an UND setzt den RSVP in einem Request (Reminder-Link).
func TestAuthActionLink(t *testing.T) {
	srv, _, st := newTestServer(t)
	srv.bot = tokBot{}
	eid, err := st.CreateEvent(&store.Event{Title: "Raid",
		State: "open", StartTS: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	req := httptest.NewRequest("GET",
		fmt.Sprintf("/auth?t=good&e=%d&a=yes", eid), nil)
	rec := httptest.NewRecorder()
	srv.auth(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc !=
		"/e/"+strconv.FormatInt(eid, 10) {
		t.Fatalf("redirect = %q", loc)
	}
	rv, err := st.GetRSVP(eid, "9")
	if err != nil || rv.State != "yes" || rv.Name != "Gandalf" {
		t.Fatalf("rsvp = %+v err=%v", rv, err)
	}
	if rec.Header().Get("Set-Cookie") == "" {
		t.Error("kein Session-Cookie gesetzt")
	}
	// ungueltige Action → nur Login+Redirect, kein RSVP
	req2 := httptest.NewRequest("GET",
		fmt.Sprintf("/auth?t=good&e=%d&a=bogus", eid), nil)
	rec2 := httptest.NewRecorder()
	srv.auth(rec2, req2)
	if rv2, _ := st.GetRSVP(eid, "9"); rv2.State != "yes" {
		t.Fatalf("bogus action mutierte rsvp: %+v", rv2)
	}
}

// ?a= auf der Detailseite: eingeloggter User wird per Klick-Link
// direkt angemeldet, dann Redirect zur bereinigten Detail-URL.
func TestDetailActionParam(t *testing.T) {
	srv, _, st := newTestServer(t)
	eid, _ := st.CreateEvent(&store.Event{Title: "Raid",
		State: "open", StartTS: time.Now().Add(time.Hour).Unix()})
	rec := httptest.NewRecorder()
	srv.newSession(rec, session{cldbid: "9", nick: "G"})
	cookie := rec.Header().Get("Set-Cookie")

	req := httptest.NewRequest("GET",
		fmt.Sprintf("/e/%d?a=maybe", eid), nil)
	req.SetPathValue("id", strconv.FormatInt(eid, 10))
	req.Header.Set("Cookie", cookie)
	rec2 := httptest.NewRecorder()
	srv.detail(rec2, req)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", rec2.Code)
	}
	if rv, _ := st.GetRSVP(eid, "9"); rv == nil || rv.State != "maybe" {
		t.Fatalf("rsvp = %+v", rv)
	}
	// nicht eingeloggt → kein RSVP, Redirect trotzdem
	req2 := httptest.NewRequest("GET",
		fmt.Sprintf("/e/%d?a=no", eid), nil)
	req2.SetPathValue("id", strconv.FormatInt(eid, 10))
	rec3 := httptest.NewRecorder()
	srv.detail(rec3, req2)
	if rec3.Code != http.StatusSeeOther {
		t.Fatalf("anon status = %d", rec3.Code)
	}
	if rv, _ := st.GetRSVP(eid, ""); rv != nil {
		t.Fatalf("anon rsvp angelegt: %+v", rv)
	}
}

// /admin-Dashboard: vier Status-Kacheln (Verbindung, Lizenz,
// Module, Aufgaben) + Sidebar-Nav mit Active-State.
func TestAdminDashboard(t *testing.T) {
	srv, _, st := newTestServer(t)
	st.CreateEvent(&store.Event{Title: "NächstRaid", State: "open",
		StartTS: time.Now().Add(time.Hour).Unix()})
	srv.QueryInfo = func() QueryStatus {
		return QueryStatus{Connected: true,
			Since:   time.Now().Add(-time.Hour),
			HomeCid: "24", CalCid: "55", Online: 3}
	}
	srv.Community = &fakeGate{} // 1 offener Vouch
	rec := httptest.NewRecorder()
	srv.newSession(rec, session{admin: true, nick: "Admin"})
	req := httptest.NewRequest("GET", "/admin", nil)
	req.Header.Set("Cookie", rec.Header().Get("Set-Cookie"))
	w := httptest.NewRecorder()
	srv.adminOnly(srv.adminPage)(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"Verbindung", "Query verbunden", "Module", "Offene Aufgaben",
		"NächstRaid", "admnav", "1 offene Einladungen",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard fehlt %q", want)
		}
	}
	// /admin/security rendert Token-Sektion
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/admin/security", nil)
	req2.Header.Set("Cookie", rec.Header().Get("Set-Cookie"))
	srv.adminOnly(srv.adminSecurity)(w2, req2)
	if w2.Code != http.StatusOK ||
		!strings.Contains(w2.Body.String(), "token_min") {
		t.Fatalf("security: %d", w2.Code)
	}
	// /admin/settings + /admin/themes rendern
	for _, tc := range []struct {
		path string
		h    http.HandlerFunc
		want string
	}{{"settings", srv.adminSettings, "k_web.theme"},
		{"themes", srv.adminThemes, "ui.ad.themes"}} {
		w3 := httptest.NewRecorder()
		req3 := httptest.NewRequest("GET", "/admin/"+tc.path, nil)
		req3.Header.Set("Cookie", rec.Header().Get("Set-Cookie"))
		srv.adminOnly(tc.h)(w3, req3)
		if w3.Code != http.StatusOK {
			t.Errorf("%s: status %d", tc.path, w3.Code)
		}
	}
}

// /community: Admin-Gate + Approve/Memberkey-Posts laufen ueber
// die Onboard-Fassade; nicht-admin → 403.
func TestCommunity(t *testing.T) {
	srv, _, _ := newTestServer(t)
	gate := &fakeGate{}
	srv.Community = gate

	rec := httptest.NewRecorder()
	srv.newSession(rec, session{admin: true, nick: "Admin"})
	adminCookie := rec.Header().Get("Set-Cookie")

	// Gate: ohne Session geblockt
	h := srv.gateAdmin(srv.communityPage)
	r0, w0 := httptest.NewRequest("GET", "/community", nil),
		httptest.NewRecorder()
	h(w0, r0)
	if w0.Code == http.StatusOK {
		t.Fatal("community ohne Session offen")
	}

	// Seite rendert offene Vouches
	r1 := httptest.NewRequest("GET", "/community", nil)
	r1.Header.Set("Cookie", adminCookie)
	w1 := httptest.NewRecorder()
	h(w1, r1)
	if w1.Code != http.StatusOK ||
		!strings.Contains(w1.Body.String(), "Gast") {
		t.Fatalf("page: code=%d body=%q", w1.Code, w1.Body.String())
	}

	// approve-POST
	form := url.Values{"cldbid": {"5"}}
	r2 := httptest.NewRequest("POST", "/community/approve",
		strings.NewReader(form.Encode()))
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r2.Header.Set("Cookie", adminCookie)
	w2 := httptest.NewRecorder()
	srv.gateAdmin(srv.communityApprove)(w2, r2)
	if w2.Code != http.StatusSeeOther || gate.approved != "5" {
		t.Fatalf("approve: code=%d approved=%q", w2.Code, gate.approved)
	}

	// memberkey-POST (offline-Gast → Key in Redirect-URL)
	r3 := httptest.NewRequest("POST", "/community/memberkey",
		strings.NewReader(form.Encode()))
	r3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r3.Header.Set("Cookie", adminCookie)
	w3 := httptest.NewRecorder()
	srv.gateAdmin(srv.communityMemberkey)(w3, r3)
	if w3.Code != http.StatusSeeOther || gate.keyed != "5" ||
		!strings.Contains(w3.Header().Get("Location"), "key=KEY123") {
		t.Fatalf("memberkey: code=%d keyed=%q loc=%q",
			w3.Code, gate.keyed, w3.Header().Get("Location"))
	}
}

// fakeAutoMod = AutoModGate-Fassade (zeichnet Aktionen auf).
type fakeAutoMod struct {
	mutedBy, unmutedBy string
	kickN, banN        int
	kicked, banned     bool
	flagged            []automod.Flagged
	mutes              []store.Mute
}

func (f *fakeAutoMod) Flagged() []automod.Flagged { return f.flagged }
func (f *fakeAutoMod) LastAlarm() time.Time {
	return time.Unix(1_700_000_000, 0)
}
func (f *fakeAutoMod) WindowLoad() float64 { return 2.5 }
func (f *fakeAutoMod) Muted() []store.Mute { return f.mutes }
func (f *fakeAutoMod) Mute(db, n string, mins int, reason,
	ac, an string) error {
	f.mutedBy = db + "/" + ac
	return nil
}
func (f *fakeAutoMod) Unmute(db, ac, an string) error {
	f.unmutedBy = db + "/" + ac
	return nil
}
func (f *fakeAutoMod) KickFlagged(ac, an string) int {
	f.kicked = true
	return f.kickN
}
func (f *fakeAutoMod) BanFlagged(ac, an string) int {
	f.banned = true
	return f.banN
}

// /automod: Admin-Gate + Seite rendert Flagged/Muted +
// Aktionen laufen ueber die Fassade mit Session-Identitaet.
func TestAutomod(t *testing.T) {
	srv, _, _ := newTestServer(t)
	gate := &fakeAutoMod{
		flagged: []automod.Flagged{
			{Clid: "10", Cldbid: "200", Nick: "raider1", TS: 1}},
		mutes: []store.Mute{
			{Cldbid: "9", Nick: "Frodo", Until: 1_800_000_000,
				Reason: "spam", ActorNick: "Root"}},
		kickN: 3, banN: 3}
	srv.AutoMod = gate

	rec := httptest.NewRecorder()
	srv.newSession(rec, session{admin: true, nick: "Admin"})
	adminCookie := rec.Header().Get("Set-Cookie")

	// Gate: ohne Session geblockt
	h := srv.gateAdmin(srv.automodPage)
	r0, w0 := httptest.NewRequest("GET", "/automod", nil),
		httptest.NewRecorder()
	h(w0, r0)
	if w0.Code == http.StatusOK {
		t.Fatal("automod ohne Session offen")
	}

	// Seite rendert Flagged + Muted
	r1 := httptest.NewRequest("GET", "/automod", nil)
	r1.Header.Set("Cookie", adminCookie)
	w1 := httptest.NewRecorder()
	h(w1, r1)
	body := w1.Body.String()
	if w1.Code != http.StatusOK ||
		!strings.Contains(body, "raider1") ||
		!strings.Contains(body, "Frodo") {
		t.Fatalf("page: code=%d body=%q", w1.Code, body)
	}

	// mute-POST mit Session-Identitaet
	form := url.Values{"cldbid": {"55"}, "minutes": {"30"},
		"reason": {"spam"}}
	r2 := httptest.NewRequest("POST", "/automod/mute",
		strings.NewReader(form.Encode()))
	r2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r2.Header.Set("Cookie", adminCookie)
	w2 := httptest.NewRecorder()
	srv.gateAdmin(srv.automodMute)(w2, r2)
	if w2.Code != http.StatusSeeOther || gate.mutedBy != "55/" {
		t.Fatalf("mute: code=%d by=%q", w2.Code, gate.mutedBy)
	}

	// unmute + batch kick/ban
	r3 := httptest.NewRequest("POST", "/automod/unmute",
		strings.NewReader(url.Values{"cldbid": {"9"}}.Encode()))
	r3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r3.Header.Set("Cookie", adminCookie)
	w3 := httptest.NewRecorder()
	srv.gateAdmin(srv.automodUnmute)(w3, r3)
	if w3.Code != http.StatusSeeOther || gate.unmutedBy != "9/" {
		t.Fatalf("unmute: %v", gate.unmutedBy)
	}
	r4 := httptest.NewRequest("POST", "/automod/kickall", nil)
	r4.Header.Set("Cookie", adminCookie)
	srv.gateAdmin(srv.automodKickAll)(httptest.NewRecorder(), r4)
	if !gate.kicked {
		t.Fatal("kickall nicht ausgeloest")
	}
	r5 := httptest.NewRequest("POST", "/automod/banall", nil)
	r5.Header.Set("Cookie", adminCookie)
	srv.gateAdmin(srv.automodBanAll)(httptest.NewRecorder(), r5)
	if !gate.banned {
		t.Fatal("banall nicht ausgeloest")
	}
}
