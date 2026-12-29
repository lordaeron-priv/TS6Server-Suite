package bot

import (
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

func tmpBot(t *testing.T) *Bot {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	cfg := &config.Config{}
	cfg.Bot.Lang = "de"
	cfg.Remind.DefaultMin = 15
	return New(config.NewRuntime(cfg), s, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestParseRole(t *testing.T) {
	for in, want := range map[string]string{
		"tank": "tank", "t": "tank", "TANK": "tank",
		"heal": "heal", "heiler": "heal", "h": "heal",
		"dps": "dps", "dd": "dps",
	} {
		if got := parseRole([]string{in}); got != want {
			t.Errorf("parseRole(%q) = %q; want %q", in, got, want)
		}
	}
	if got := parseRole(nil); got != "" {
		t.Errorf("parseRole(nil) = %q; want \"\"", got)
	}
	if got := parseRole([]string{"krieger"}); got != "" {
		t.Errorf("parseRole(krieger) = %q; Rolle != Klasse", got)
	}
}

func TestParseRoleClass(t *testing.T) {
	// freie Reihenfolge: Klasse vor Rolle, Rest bleibt erhalten
	role, class, rest := parseRoleClass([]string{"krieger", "tank", "afk", "21"})
	if role != "tank" || class != "warrior" ||
		strings.Join(rest, " ") != "afk 21" {
		t.Errorf("got %q/%q/%v", role, class, rest)
	}
	// nur Klasse
	role, class, _ = parseRoleClass([]string{"pala"})
	if role != "" || class != "paladin" {
		t.Errorf("pala: got %q/%q", role, class)
	}
	// Rolle vor Klasse
	role, class, _ = parseRoleClass([]string{"heal", "priester"})
	if role != "heal" || class != "priest" {
		t.Errorf("heal priester: got %q/%q", role, class)
	}
	// nichts Passendes → alles Rest
	role, class, rest = parseRoleClass([]string{"komme", "spaeter"})
	if role != "" || class != "" || len(rest) != 2 {
		t.Errorf("got %q/%q/%v", role, class, rest)
	}
	// Rolle wird nicht doppelt gefressen (erste gewinnt)
	role, _, rest = parseRoleClass([]string{"tank", "dps"})
	if role != "tank" || strings.Join(rest, " ") != "dps" {
		t.Errorf("tank dps: got %q/%v", role, rest)
	}
}

func TestCmdAdd(t *testing.T) {
	b := tmpBot(t)
	out := b.cmdAdd(strings.Fields("Testraid|2030-06-15 20:00|120"), "1")
	if !strings.HasPrefix(out, "Event #") {
		t.Fatalf("cmdAdd: %q", out)
	}
	evs, err := b.st.ListEvents(time.Now().Unix()-60, true)
	if err != nil || len(evs) != 1 || evs[0].Title != "Testraid" ||
		evs[0].DurationMin != 120 {
		t.Fatalf("Event: %+v err=%v", evs, err)
	}
	// Serie: |7|3 → 3 Termine, added_series-Antwort
	out = b.cmdAdd(strings.Fields("Wochenraid|2030-06-15 20:00|60|Beschr|7|3"), "1")
	if !strings.HasPrefix(out, "Serie angelegt") {
		t.Fatalf("Serie: %q", out)
	}
	evs, _ = b.st.ListEvents(time.Now().Unix()-60, true)
	if len(evs) != 1+3 {
		t.Fatalf("Serie: %d Events; want 4", len(evs))
	}
	// Fehlpfade
	for _, in := range []string{
		"|2030-01-01 20:00|60", // leerer Titel
		"X|kein-datum|60",
		"X|2030-01-01 20:00|0", // Dauer <= 0
		"X|2030-01-01 20:00",   // zu wenig Teile
	} {
		if got := b.cmdAdd(strings.Fields(in), "1"); !strings.HasPrefix(got, "Syntax") {
			t.Errorf("cmdAdd(%q) = %q; want usage", in, got)
		}
	}
	// every ungueltig (5) → Einzeltermin, nicht Serie
	out = b.cmdAdd(strings.Fields("Solo|2030-06-16 20:00|60||5|9"), "1")
	if !strings.HasPrefix(out, "Event #") {
		t.Errorf("every=5: %q; want Einzel-Event", out)
	}
}

func TestCmdPoll(t *testing.T) {
	b := tmpBot(t)
	out := b.cmdPoll(strings.Fields(
		"Raidtag|2030-06-15 20:00|2030-06-16 20:00|2030-06-17 20:00"), "1")
	if !strings.HasPrefix(out, "Umfrage #") {
		t.Fatalf("cmdPoll: %q", out)
	}
	// <2 Optionen → usage
	for _, in := range []string{
		"|2030-01-01 20:00|2030-01-02 20:00", // leerer Titel
		"Nur Eins|2030-01-01 20:00",
		"Titel|kein-datum|2030-01-02 20:00",
	} {
		if got := b.cmdPoll(strings.Fields(in), "1"); !strings.HasPrefix(got, "Syntax") {
			t.Errorf("cmdPoll(%q) = %q; want usage", in, got)
		}
	}
}

// OnEnterHome: Hinweis nur im Home-Channel, rate-limitiert,
// Query-Clients + eigener clid gefiltert.
type fakeQ struct {
	homeCid string
	calCid  string
	self    string
	sent    []string
	pms     []string     // PM-Capture (clid|msg)
	exec    query.Result // optionale vorgegebene Exec-Antwort
}

func (f *fakeQ) Exec(c *query.Command) query.Result {
	if f.exec.OK {
		return f.exec
	}
	return query.Result{OK: true}
}
func (f *fakeQ) SendPM(clid, msg string) query.Result {
	f.pms = append(f.pms, clid+"|"+msg)
	return query.Result{OK: true}
}
func (f *fakeQ) SendChannel(cid, msg string) query.Result {
	f.sent = append(f.sent, cid+"|"+msg)
	return query.Result{OK: true}
}
func (f *fakeQ) PostToChannel(cid string, lines []string) int {
	for _, l := range lines {
		f.sent = append(f.sent, cid+"|"+l)
	}
	return len(lines)
}
func (f *fakeQ) SelfClid() string { return f.self }
func (f *fakeQ) CalCid() string   { return f.calCid }
func (f *fakeQ) HomeCid() string  { return f.homeCid }
func (f *fakeQ) ClientDBID(clid string) (string, string, []string, string) {
	return "", "", nil, "0"
}

func TestOnEnterHome(t *testing.T) {
	s, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer s.Close()
	cfg := &config.Config{}
	cfg.Bot.Lang = "de"
	cfg.Bot.Name = "TS6Suite"
	b := New(config.NewRuntime(cfg), s, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	q := &fakeQ{homeCid: "24", self: "1"}
	b.q = q
	enter := func(ctid, clid string) {
		b.OnEnterHome(map[string]string{
			"ctid": ctid, "clid": clid, "client_type": "0"})
	}
	enter("99", "5") // falscher Channel
	enter("24", "5") // Treffer
	enter("24", "6") // rate-limit: unterdrueckt
	enter("24", "1") // eigener clid
	if len(q.sent) != 1 {
		t.Fatalf("sent=%v", q.sent)
	}
	if !strings.Contains(q.sent[0], "24|") ||
		!strings.Contains(q.sent[0], "TS6Suite") {
		t.Fatalf("hint=%s", q.sent[0])
	}
	// Query-Client-Typ wird uebersprungen
	b.OnEnterHome(map[string]string{
		"ctid": "24", "clid": "7", "client_type": "1"})
	if len(q.sent) != 1 {
		t.Fatalf("query-client geloggt: %v", q.sent)
	}
}

// RedeemTokenFor: Token bleibt bei falschem Nick erhalten
// (Tippfehler im Login-Formular verbrennt kein Einmal-Token).
func TestRedeemTokenFor(t *testing.T) {
	b := tmpBot(t)
	b.tokens["abc"] = loginToken{cldbid: "42", nick: "Min",
		sgs: []string{"22"}, expires: time.Now().Add(time.Minute)}
	if _, _, _, ok := b.RedeemTokenFor("abc", "falsch"); ok {
		t.Fatal("falscher nick akzeptiert")
	}
	if _, found := b.tokens["abc"]; !found {
		t.Fatal("token nach nick-mismatch geloescht")
	}
	c, n, sgs, ok := b.RedeemTokenFor("abc", "min")
	if !ok || c != "42" || n != "Min" || sgs[0] != "22" {
		t.Fatalf("redeem: %v %q %v", ok, c, sgs)
	}
	if _, found := b.tokens["abc"]; found {
		t.Fatal("token nicht konsumiert")
	}
}

// ActionLinks: drei Einmal-Links (yes/maybe/no) mit /auth-URL;
// nil ohne public_url oder cldbid; Tokens sind einloesbar.
func TestActionLinks(t *testing.T) {
	b := tmpBot(t)
	if got := b.ActionLinks("5", "N", nil, 42); got != nil {
		t.Fatalf("ohne public_url: %v", got)
	}
	b.cfg.ApplySetting("web.public_url", "https://x.test/")
	links := b.ActionLinks("5", "N", []string{"7"}, 42)
	if len(links) != 3 {
		t.Fatalf("links: %v", links)
	}
	for _, a := range []string{"yes", "maybe", "no"} {
		want := "https://x.test/auth?e=42&a=" + a + "&t="
		if !strings.HasPrefix(links[a], want) {
			t.Errorf("%s: %q", a, links[a])
		}
	}
	// gemintete Tokens einloesbar, mit sgs
	tok := strings.TrimPrefix(links["yes"],
		"https://x.test/auth?e=42&a=yes&t=")
	c, n, sgs, adm, next, ok := b.RedeemToken(tok)
	if !ok || c != "5" || n != "N" || adm || next != "" ||
		len(sgs) != 1 || sgs[0] != "7" {
		t.Fatalf("redeem: %v %q %q %v %v %q", ok, c, n, sgs, adm, next)
	}
	if got := b.ActionLinks("", "N", nil, 42); got != nil {
		t.Fatalf("leere cldbid: %v", got)
	}
}

// cmdAdmin: Gate = calendar.admins ODER Server-Admin-Gruppe →
// Admin-Token per PM (admin-Flag, 1h TTL); andere → abgelehnt.
func TestCmdAdmin(t *testing.T) {
	s, _ := store.Open(filepath.Join(t.TempDir(), "t.db"))
	defer s.Close()
	cfg := &config.Config{}
	cfg.Bot.Lang = "de"
	cfg.Web.PublicURL = "https://x.test"
	rt := config.NewRuntime(cfg)
	b := New(rt, s, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	q := &fakeQ{exec: query.Result{OK: true,
		Rows: []map[string]string{{"sgid": "6", "name": "Server Admin"}}}}
	b.q = q

	// Weder calendar.admin noch Server-Admin → keine PM.
	if r := b.cmdAdmin("3", "9", "N", []string{"7"}); r == "" ||
		len(q.pms) != 0 {
		t.Fatalf("unberechtigt: reply=%q pms=%v", r, q.pms)
	}

	// Server-Admin-SG → Token + Link per PM.
	b.cmdAdmin("3", "9", "N", []string{"6"})
	if len(q.pms) != 1 || !strings.Contains(q.pms[0], "/auth?t=") {
		t.Fatalf("admin-pm=%v", q.pms)
	}
	rest := q.pms[0][strings.LastIndex(q.pms[0], "t=")+2:]
	tok, _, _ := strings.Cut(rest, "]") // [url=...t=TOK]Label[/url]
	c, n, sgs, adm, _, ok := b.RedeemToken(tok)
	if !ok || !adm || c != "9" || n != "N" {
		t.Fatalf("admin-redeem: %v %v %q %q", ok, adm, c, n)
	}
	_ = sgs

	// calendar.admins reicht ebenfalls (keine SG-Mitgliedschaft).
	rt.ApplySetting("calendar.admins", "9")
	q.pms = nil
	b.cmdAdmin("3", "9", "N", []string{"7"})
	if len(q.pms) != 1 {
		t.Fatalf("calendar.admin-pm=%v", q.pms)
	}
}

// AnnounceEvent: BBCode-Karte im Home-Channel (Titel ge-escapt,
// [url=]-Detail-Link nur mit public_url, CalCid-Fallback).
func TestAnnounceEvent(t *testing.T) {
	b := tmpBot(t)
	q := &fakeQ{homeCid: "10"}
	b.q = q
	ev := &store.Event{ID: 7, Title: "Ony[x]ia", DurationMin: 60,
		StartTS: time.Date(2030, 6, 15, 20, 0, 0, 0, time.Local).Unix()}
	b.AnnounceEvent(ev)
	if len(q.sent) != 1 || !strings.HasPrefix(q.sent[0], "10|") {
		t.Fatalf("posts: %v", q.sent)
	}
	if !strings.Contains(q.sent[0], "[b]Ony(x)ia[/b]") {
		t.Errorf("Titel-Escape: %q", q.sent[0])
	}
	if strings.Contains(q.sent[0], "[url=") {
		t.Errorf("ohne public_url kein Link erwartet: %q", q.sent[0])
	}

	// public_url → Detail-Link; ohne Home → Kalender-Fallback
	b.cfg.ApplySetting("web.public_url", "https://x.test/")
	q.sent, q.homeCid, q.calCid = nil, "", "55"
	b.AnnounceEvent(ev)
	if len(q.sent) != 1 || !strings.HasPrefix(q.sent[0], "55|") {
		t.Fatalf("fallback: %v", q.sent)
	}
	if !strings.Contains(q.sent[0],
		"[url=https://x.test/e/7]#7[/url]") {
		t.Errorf("Link fehlt: %q", q.sent[0])
	}
}
