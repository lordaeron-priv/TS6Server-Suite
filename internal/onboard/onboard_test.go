package onboard

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

func testLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeQ struct {
	pms     []string // "clid|msg"
	posts   []string // "cid|msg"
	groups  []string // "sgid:cldbid" vergebene Gruppen
	keys    []string // vergebene Privilege-Keys
	clients []map[string]string
	infos   map[string][]string // clid → sgs
	failSG  bool
	conAt   time.Time // 0 = "vor 1min connected"
}

func (f *fakeQ) Exec(c *query.Command) query.Result {
	if c.Name == "clientlist" {
		return query.Result{OK: true, Code: 0, Rows: f.clients}
	}
	return query.Result{OK: true, Code: 0}
}
func (f *fakeQ) SendPM(clid, msg string) query.Result {
	f.pms = append(f.pms, clid+"|"+msg)
	return query.Result{OK: true, Code: 0}
}
func (f *fakeQ) PostToChannel(cid string, lines []string) int {
	for _, l := range lines {
		f.posts = append(f.posts, cid+"|"+l)
	}
	return len(lines)
}
func (f *fakeQ) ClientDBID(clid string) (string, string, []string) {
	return "77", "Nick-" + clid, f.infos[clid]
}
func (f *fakeQ) ServerGroupAddClient(sgid, cldbid string) query.Result {
	if f.failSG {
		return query.Result{OK: false, Code: 2568, Message: "duplicate"}
	}
	f.groups = append(f.groups, sgid+":"+cldbid)
	return query.Result{OK: true, Code: 0}
}
func (f *fakeQ) PrivilegeKeyAdd(sgid, desc string) (string, error) {
	f.keys = append(f.keys, sgid+":"+desc)
	return "KEY-" + sgid, nil
}
func (f *fakeQ) ChannelCid(name string) string { return "9" }
func (f *fakeQ) SelfClid() string              { return "1" }

// ConnectedAt: "vor einer Minute verbunden" — enterviews gelten
// als echte Joins; conAt ueberschreibt (Snapshot-Burst-Test).
func (f *fakeQ) ConnectedAt() time.Time {
	if !f.conAt.IsZero() {
		return f.conAt
	}
	return time.Now().Add(-time.Minute)
}

func svc(t *testing.T, mode string, group int,
	cooldownH int) (*Service, *fakeQ) {
	t.Helper()
	c := &config.Config{}
	c.Bot.Lang = "de"
	c.Features.Onboard = true
	c.Onboard.Mode = mode
	c.Onboard.MemberGroup = group
	c.Onboard.CooldownH = cooldownH
	rc := config.NewRuntime(c)
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	q := &fakeQ{infos: map[string][]string{}}
	return New(rc, st, q, testLog()), q
}

func joinProps(clid string) map[string]string {
	return map[string]string{"clid": clid, "cfid": "0",
		"ctid": "1", "reasonid": "0",
		"client_nickname": "Nick-" + clid,
	}
}

func TestJoinWelcome(t *testing.T) {
	s, q := svc(t, "agree", 12, 24)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"},
		{"clid": "1", "client_type": "1"}, // wir selbst
	}
	s.OnEnter(joinProps("5"))
	if len(q.pms) == 0 || !strings.Contains(q.pms[0], "5|") ||
		!strings.Contains(q.pms[0], "Nick-5") {
		t.Fatalf("welcome pm = %v", q.pms)
	}
	// agree-Hinweis muss mitgeschickt werden
	found := false
	for _, pm := range q.pms {
		if strings.Contains(pm, "!agree") {
			found = true
		}
	}
	if !found {
		t.Fatalf("kein agree-Hinweis in %v", q.pms)
	}
	// Rejoin sofort danach → Cooldown, keine neue PM
	s.OnEnter(joinProps("5"))
	if len(q.pms) != 2 { // welcome(1) + agree-Hint(1)
		t.Fatalf("cooldown ignoriert: %v", q.pms)
	}
}

func TestJoinSkipsQueryAndMember(t *testing.T) {
	s, q := svc(t, "agree", 12, 24)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "1"}, // Query-Client
		{"clid": "6", "client_type": "0"},
	}
	s.OnEnter(joinProps("5"))
	if len(q.pms) != 0 {
		t.Fatalf("query-client begruesst: %v", q.pms)
	}
	// bereits Member (sgid 12 in Liste) → kein Onboarding
	q.infos["6"] = []string{"9", "12"}
	s.OnEnter(joinProps("6"))
	if len(q.pms) != 0 {
		t.Fatalf("member begruesst: %v", q.pms)
	}
}

func TestTokenMode(t *testing.T) {
	s, q := svc(t, "token", 12, 24)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"}}
	s.OnEnter(joinProps("5"))
	if len(q.keys) != 1 || q.keys[0] != "12:onboard Nick-5" {
		t.Fatalf("keys=%v", q.keys)
	}
	found := false
	for _, pm := range q.pms {
		if strings.Contains(pm, "KEY-12") {
			found = true
		}
	}
	if !found {
		t.Fatalf("kein Key in PMs %v", q.pms)
	}
}

func TestAgree(t *testing.T) {
	s, q := svc(t, "agree", 12, 24)
	var replies []string
	replyFn := func(l string) { replies = append(replies, l) }

	// fremdes Kommando → nicht behandelt
	if s.CmdHook("5", "77", "N", nil, "foo", nil, replyFn) {
		t.Fatal("fremdes cmd behandelt")
	}
	// !agree → servergroupaddclient
	if !s.CmdHook("5", "77", "N", []string{"9"}, "agree", nil, replyFn) {
		t.Fatal("agree nicht behandelt")
	}
	if len(q.groups) != 1 || q.groups[0] != "12:77" {
		t.Fatalf("groups=%v", q.groups)
	}
	if len(replies) != 1 || !strings.Contains(replies[0], "akzeptiert") {
		t.Fatalf("replies=%v", replies)
	}
	// bereits Member → already
	replies = nil
	s.CmdHook("5", "77", "N", []string{"12"}, "agree", nil, replyFn)
	if len(replies) != 1 ||
		!strings.Contains(replies[0], "bereits Member") {
		t.Fatalf("already replies=%v", replies)
	}
	// Fehlerfall
	q.failSG = true
	replies = nil
	s.CmdHook("9", "88", "X", []string{"9"}, "agree", nil, replyFn)
	if len(replies) != 1 || !strings.Contains(replies[0], "fehlgeschlagen") {
		t.Fatalf("fail replies=%v", replies)
	}
	// token-Modus → Hinweis statt Vergabe
	s2, _ := svc(t, "token", 12, 24)
	replies = nil
	s2.CmdHook("5", "77", "N", nil, "agree", nil, replyFn)
	if len(replies) != 1 || !strings.Contains(replies[0], "Privilege") {
		t.Fatalf("token replies=%v", replies)
	}
}

// Snapshot-Burst: enterviews innerhalb der Grace nach Connect
// werden uebersprungen (Reconnect wuerde sonst alle begruessen).
func TestConnectGraceSkipsBurst(t *testing.T) {
	s, q := svc(t, "agree", 12, 24)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"}}
	q.conAt = time.Now() // "gerade erst verbunden"
	s.OnEnter(joinProps("5"))
	if len(q.pms) != 0 {
		t.Fatalf("burst-enterview begruesst: %v", q.pms)
	}
}

func TestCooldownExpiry(t *testing.T) {
	s, q := svc(t, "none", 0, 24)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"}}
	s.OnEnter(joinProps("5"))
	first := len(q.pms)
	if first == 0 {
		t.Fatal("keine welcome pm")
	}
	// Timestamp zuruecksetzen → Cooldown abgelaufen → erneute PM
	if err := s.st.WelcomedSet("77",
		time.Now().Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	s.OnEnter(joinProps("5"))
	if len(q.pms) <= first {
		t.Fatal("cooldown-expiry begruesst nicht erneut")
	}
}
