package audit

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

type fakeRes struct {
	clients []map[string]string
	posts   []string // "cid|line" feed-posts
}

func (f *fakeRes) PostToChannel(cid string, lines []string) int {
	for _, l := range lines {
		f.posts = append(f.posts, cid+"|"+l)
	}
	return len(lines)
}

func (f *fakeRes) ChannelCid(name string) string { return "66" }

func (f *fakeRes) Exec(c *query.Command) query.Result {
	if c.Name == "clientlist" {
		return query.Result{OK: true, Code: 0, Rows: f.clients}
	}
	return query.Result{OK: true, Code: 0}
}

func (f *fakeRes) ClientDBID(clid string) (string, string, []string, string) {
	return "77" + clid, "Nick-" + clid, nil, "0"
}

func svc(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	c := &config.Config{}
	c.Audit.RetentionDays = 180
	rc := config.NewRuntime(c)
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(rc, st, slog.New(slog.NewTextHandler(
		io.Discard, nil)),
		func() time.Time { return time.Now().Add(-time.Minute) },
		&fakeRes{}), st
}

func last(t *testing.T, st *store.Store) store.AuditEvent {
	t.Helper()
	ev := st.AuditList("", "", 1, 0)
	if len(ev) != 1 {
		t.Fatalf("audit list = %v", ev)
	}
	return ev[0]
}

func TestJoinLogged(t *testing.T) {
	s, st := svc(t)
	s.OnEnter(map[string]string{
		"clid": "5", "client_database_id": "775",
		"client_nickname": "Gast"})
	e := last(t, st)
	if e.Kind != Join || e.TargetCldbid != "775" ||
		e.TargetNick != "Gast" {
		t.Fatalf("e=%+v", e)
	}
}

// reasonid-Mapping: kick/ban mit Invoker + bantime.
func TestLeaveReasons(t *testing.T) {
	s, st := svc(t)
	cases := []struct{ reason, want string }{
		{"0", Leave}, {"3", Timeout}, {"4", KickChannel},
		{"5", Kick}, {"6", Ban}, {"8", Leave},
	}
	for _, c := range cases {
		s.OnLeave(map[string]string{
			"clid": "5", "client_database_id": "775",
			"client_nickname": "Gast", "reasonid": c.reason,
			"invokername": "Boss", "invokercldbid": "999",
			"reasonmsg": "weg", "bantime": "300"})
		e := last(t, st)
		if e.Kind != c.want {
			t.Fatalf("reason %s: kind=%s", c.reason, e.Kind)
		}
		if e.ActorNick != "Boss" || e.ActorCldbid != "999" {
			t.Fatalf("actor=%+v", e)
		}
	}
	// bantime landet im detail
	e := last(t, st)
	if e.Detail == "" {
		t.Fatal("kein detail")
	}
}

func TestMoveAndChannel(t *testing.T) {
	s, st := svc(t)
	s.OnMoved(map[string]string{
		"client_nickname": "Gast", "ctid": "42"})
	e := last(t, st)
	if e.Kind != Move || e.Detail != "ctid=42" {
		t.Fatalf("e=%+v", e)
	}
	s.OnChannel("notifychannelcreated", map[string]string{
		"cid": "60", "channel_name": "Neu",
		"invokername": "Boss"})
	e = last(t, st)
	if e.Kind != ChanCreate || e.TargetNick != "Neu" {
		t.Fatalf("e=%+v", e)
	}
	// unbekannte notifies ignoriert
	s.OnChannel("notifyfoobar", map[string]string{})
	if last(t, st).Kind != ChanCreate {
		t.Fatal("unbekannte notify geschrieben")
	}
}

// AuditList-Filter: kind + Suche + Pagination.
func TestListFilters(t *testing.T) {
	s, st := svc(t)
	s.Log(Join, "", "", "1", "Anna", "")
	s.Log(Ban, "9", "Boss", "2", "Bernd", "spam")
	s.Log(Join, "", "", "3", "Clara", "")
	if got := st.AuditList(Ban, "", 10, 0); len(got) != 1 ||
		got[0].TargetNick != "Bernd" {
		t.Fatalf("kind-filter: %v", got)
	}
	if got := st.AuditList("", "ann", 10, 0); len(got) != 1 {
		t.Fatalf("search-filter: %v", got)
	}
	if got := st.AuditList("", "", 2, 1); len(got) != 2 {
		t.Fatalf("pagination: %v", got)
	}
}

// Burst-Grace: enterviews im Connect-Fenster nur cachen, nicht loggen;
// Cache liefert trotzdem Nick beim spaeteren leftview.
func TestBurstGraceCaches(t *testing.T) {
	c := &config.Config{}
	c.Audit.RetentionDays = 180
	rc := config.NewRuntime(c)
	st, _ := store.Open(t.TempDir() + "/t.db")
	defer st.Close()
	s := New(rc, st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		time.Now, &fakeRes{}) // "gerade verbunden" → Grace aktiv
	s.OnEnter(map[string]string{"clid": "5",
		"client_database_id": "775", "client_nickname": "Gast",
		"client_type": "0"})
	if n := len(st.AuditList("", "", 10, 0)); n != 0 {
		t.Fatalf("burst-join geloggt: %d", n)
	}
	// Spaeterer leftview: Nick aus dem Cache, nicht aus Props.
	s.OnLeave(map[string]string{"clid": "5", "reasonid": "8"})
	e := st.AuditList("", "", 1, 0)[0]
	if e.TargetNick != "Gast" || e.TargetCldbid != "775" {
		t.Fatalf("cache-Aufloesung: %+v", e)
	}
}

// Seed befuellt den Cache per clientlist (Post-Connect-Roster).
func TestSeed(t *testing.T) {
	c := &config.Config{}
	c.Audit.RetentionDays = 180
	rc := config.NewRuntime(c)
	st, _ := store.Open(t.TempDir() + "/t.db")
	defer st.Close()
	s := New(rc, st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func() time.Time { return time.Now().Add(-time.Minute) },
		&fakeRes{clients: []map[string]string{
			{"clid": "9", "client_database_id": "999",
				"client_nickname": "Boss", "client_type": "0"},
		}})
	s.Seed()
	s.OnLeave(map[string]string{"clid": "9", "reasonid": "5",
		"invokername": "Admin", "reasonmsg": "weg damit"})
	e := st.AuditList("", "", 1, 0)[0]
	if e.Kind != Kick || e.TargetNick != "Boss" ||
		e.TargetCldbid != "999" || e.ActorNick != "Admin" {
		t.Fatalf("seeded leave: %+v", e)
	}
}

// OnMoved schreibt die per Resolver nachgeladene Identitaet zurueck
// in den seen-Cache — Folge-Events duerfen nicht re-resolven.
func TestMovedCacheRefill(t *testing.T) {
	s, _ := svc(t)
	s.OnMoved(map[string]string{"clid": "9", "ctid": "5"})
	s.mu.Lock()
	id, ok := s.seen["9"]
	s.mu.Unlock()
	if !ok || id.nick != "Nick-9" || id.cldbid != "779" {
		t.Fatalf("cache nach moved: %+v ok=%v", id, ok)
	}
}

// reasonid=4 (Channel-Kick): Client bleibt online → Cache-Eintrag
// darf nicht geloescht werden (OnLeave kann offline nicht aufloesen).
func TestChannelKickKeepsCache(t *testing.T) {
	s, st := svc(t)
	s.OnEnter(map[string]string{"clid": "5",
		"client_database_id": "775", "client_nickname": "Gast",
		"client_type": "0"})
	s.OnLeave(map[string]string{"clid": "5", "reasonid": "4"})
	s.OnLeave(map[string]string{"clid": "5", "reasonid": "8"})
	e := st.AuditList("", "", 1, 0)[0]
	if e.TargetNick != "Gast" {
		t.Fatalf("nick nach channel-kick verloren: %+v", e)
	}
}

// Feed: laute kinds posten ins Channel, leise (join) nicht;
// feed_kinds-Config ersetzt das Default-Set.
func TestFeed(t *testing.T) {
	c := &config.Config{}
	c.Audit.RetentionDays = 180
	c.Audit.FeedChannel = "modlog"
	rc := config.NewRuntime(c)
	st, _ := store.Open(t.TempDir() + "/t.db")
	defer st.Close()
	res := &fakeRes{}
	s := New(rc, st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func() time.Time { return time.Now().Add(-time.Minute) }, res)
	s.Log(Kick, "9", "Boss", "2", "Bernd", "spam")
	s.Log(Join, "", "", "1", "Anna", "")
	if len(res.posts) != 1 || res.posts[0][:3] != "66|" {
		t.Fatalf("posts=%v", res.posts)
	}
	// Config-Override: nur join → kick stumm.
	c.Audit.FeedKinds = "join"
	rc2 := config.NewRuntime(c)
	s2 := New(rc2, st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func() time.Time { return time.Now().Add(-time.Minute) }, res)
	res.posts = nil
	s2.Log(Kick, "9", "Boss", "2", "Bernd", "")
	s2.Log(Join, "", "", "1", "Anna", "")
	if len(res.posts) != 1 {
		t.Fatalf("posts override=%v", res.posts)
	}
}

// CmdHook !audit: Admin-Gate + Ausgabe.
func TestCmdHook(t *testing.T) {
	c := &config.Config{}
	c.Audit.RetentionDays = 180
	c.Calendar.Admins = []string{"25"}
	rc := config.NewRuntime(c)
	st, _ := store.Open(t.TempDir() + "/t.db")
	defer st.Close()
	s := New(rc, st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func() time.Time { return time.Now().Add(-time.Minute) },
		&fakeRes{})
	replies := []string{}
	reply := func(m string) { replies = append(replies, m) }
	// Fremdes Kommando: kein Griff.
	if s.CmdHook("1", "25", "A", nil, "ban", nil, reply) {
		t.Fatal("fremdes cmd gefangen")
	}
	// Nicht-Admin: admin_only.
	s.CmdHook("1", "77", "A", nil, "audit", nil, reply)
	if len(replies) != 1 || replies[0] == "" {
		t.Fatalf("gate: %v", replies)
	}
	st.AuditAdd(Kick, "9", "Boss", "2", "Bernd", "spam")
	st.AuditAdd(Join, "", "", "1", "Anna", "")
	replies = nil
	s.CmdHook("1", "25", "A", nil, "audit",
		[]string{"kick"}, reply)
	if len(replies) != 1 {
		t.Fatalf("kind-filter replies=%v", replies)
	}
	replies = nil
	s.CmdHook("1", "25", "A", nil, "audit", nil, reply)
	if len(replies) != 2 {
		t.Fatalf("alle replies=%v", replies)
	}
}

// Retention-Prune: negative age → cutoff in Zukunft → alles weg;
// grosse age → nichts weg.
func TestPrune(t *testing.T) {
	_, st := svc(t)
	st.AuditAdd(Join, "", "", "1", "x", "")
	if n, _ := st.AuditPrune(180 * 24 * time.Hour); n != 0 {
		t.Fatalf("frischer eintrag gepurged: %d", n)
	}
	if n, _ := st.AuditPrune(-time.Hour); n != 1 {
		t.Fatalf("prune(-1h)=%d", n)
	}
}
