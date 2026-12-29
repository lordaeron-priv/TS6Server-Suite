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
	dbids   map[string]string   // clid → cldbid (sonst "77"+clid)
	ctypes  map[string]string   // clid → client_type (sonst "0")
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
func (f *fakeQ) ClientDBID(clid string) (string, string, []string, string) {
	id := "77" + clid
	if f.dbids[clid] != "" {
		id = f.dbids[clid]
	}
	ct := "0"
	if c, ok := f.ctypes[clid]; ok {
		ct = c
	}
	return id, "Nick-" + clid, f.infos[clid], ct
}
func (f *fakeQ) ServerGroupAddClient(sgid, cldbid string) query.Result {
	if f.failSG {
		return query.Result{OK: false, Code: 2568, Message: "dup"}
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
func (f *fakeQ) ConnectedAt() time.Time {
	if !f.conAt.IsZero() {
		return f.conAt
	}
	return time.Now().Add(-time.Minute)
}

func svc(t *testing.T, mut func(*config.Config)) (*Service, *fakeQ) {
	t.Helper()
	c := &config.Config{}
	c.Bot.Lang = "de"
	c.Features.Onboard = true
	c.Onboard.Mode = "agree"
	c.Onboard.MemberGroup = 12
	c.Onboard.CooldownH = 24
	c.Onboard.VouchQuorum = 1
	c.Onboard.VouchMaxOpen = 5
	c.Onboard.VouchExpiryDays = 7
	c.Calendar.Admins = []string{"sg:6", "999"}
	if mut != nil {
		mut(c)
	}
	rc := config.NewRuntime(c)
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	q := &fakeQ{infos: map[string][]string{},
		dbids: map[string]string{}, ctypes: map[string]string{}}
	return New(rc, st, q, testLog()), q
}

func joinProps(clid string) map[string]string {
	return map[string]string{"clid": clid, "cfid": "0",
		"ctid": "1", "reasonid": "0",
		"client_nickname": "Nick-" + clid,
	}
}

func reply() (func(string), *[]string) {
	var out []string
	return func(l string) { out = append(out, l) }, &out
}

func TestJoinWelcome(t *testing.T) {
	s, q := svc(t, nil)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"},
		{"clid": "1", "client_type": "1"},
	}
	s.OnEnter(joinProps("5"))
	if len(q.pms) == 0 || !strings.Contains(q.pms[0], "5|") ||
		!strings.Contains(q.pms[0], "Nick-5") {
		t.Fatalf("welcome pm = %v", q.pms)
	}
	found := false
	for _, pm := range q.pms {
		if strings.Contains(pm, "!agree") {
			found = true
		}
	}
	if !found {
		t.Fatalf("kein agree-Hinweis in %v", q.pms)
	}
	// Rejoin → Cooldown
	s.OnEnter(joinProps("5"))
	if len(q.pms) != 2 {
		t.Fatalf("cooldown ignoriert: %v", q.pms)
	}
}

func TestJoinSkipsQueryAndMember(t *testing.T) {
	s, q := svc(t, nil)
	q.ctypes["5"] = "1" // Query-Client
	s.OnEnter(joinProps("5"))
	if len(q.pms) != 0 {
		t.Fatalf("query-client begruesst: %v", q.pms)
	}
	q.infos["6"] = []string{"9", "12"} // schon Member
	s.OnEnter(joinProps("6"))
	if len(q.pms) != 0 {
		t.Fatalf("member begruesst: %v", q.pms)
	}
}

// Snapshot-Burst nach Connect → skip.
func TestConnectGraceSkipsBurst(t *testing.T) {
	s, q := svc(t, nil)
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"}}
	q.conAt = time.Now()
	s.OnEnter(joinProps("5"))
	if len(q.pms) != 0 {
		t.Fatalf("burst-enterview begruesst: %v", q.pms)
	}
}

func TestCooldownExpiry(t *testing.T) {
	s, q := svc(t, func(c *config.Config) { c.Onboard.Mode = "none"; c.Onboard.MemberGroup = 0 })
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0"}}
	s.OnEnter(joinProps("5"))
	first := len(q.pms)
	if first == 0 {
		t.Fatal("keine welcome pm")
	}
	if err := s.st.WelcomedSet("775",
		time.Now().Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	s.OnEnter(joinProps("5"))
	if len(q.pms) <= first {
		t.Fatal("cooldown-expiry begruesst nicht erneut")
	}
}

// !agree markiert nur — kein Member-Grant (Admin-Gate).
func TestAgreeMarksOnly(t *testing.T) {
	s, q := svc(t, nil)
	fn, out := reply()
	s.CmdHook("5", "775", "N", []string{"9"}, "agree", nil, fn)
	if len(q.groups) != 0 {
		t.Fatalf("agree vergab Gruppe: %v", q.groups)
	}
	if _, ok := s.st.AgreedAt("775"); !ok {
		t.Fatal("agreed nicht markiert")
	}
	if len(*out) != 1 || !strings.Contains((*out)[0], "akzeptiert") {
		t.Fatalf("reply=%v", *out)
	}
	// nochmal → "bereits"
	*out = nil
	s.CmdHook("5", "775", "N", []string{"9"}, "agree", nil, fn)
	if !strings.Contains((*out)[0], "bereits") {
		t.Fatalf("reply=%v", *out)
	}
}

// Vouch-Grundfluss: Member stimmt → Quorum 1 → Grant + PMs.
func TestVouchGrantsAtQuorum(t *testing.T) {
	s, q := svc(t, nil)
	// Gast 5 hat agreed, Member 7 in member_group 12
	s.st.AgreedMark("775")
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0",
			"client_nickname": "Gast"},
		{"clid": "7", "client_type": "0",
			"client_nickname": "Mem"},
	}
	fn, out := reply()
	s.CmdHook("7", "777", "Mem", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if len(q.groups) != 1 || q.groups[0] != "12:775" {
		t.Fatalf("groups=%v", q.groups)
	}
	if !strings.Contains((*out)[0], "Member") {
		t.Fatalf("reply=%v", *out)
	}
	// Gast bekam member_pm
	gotMemberPM := false
	for _, pm := range q.pms {
		if strings.Contains(pm, "5|") &&
			strings.Contains(pm, "Member") {
			gotMemberPM = true
		}
	}
	if !gotMemberPM {
		t.Fatalf("keine member-pm: %v", q.pms)
	}
}

// Vouch-Guards: nicht-member, self, nicht-agreed, dup.
func TestVouchGuards(t *testing.T) {
	s, q := svc(t, func(c *config.Config) {
		c.Onboard.VouchQuorum = 2 // kein sofort-Grant
	})
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0",
			"client_nickname": "Gast"},
		{"clid": "7", "client_type": "0",
			"client_nickname": "Mem"},
	}
	fn, out := reply()

	// Caller kein Member
	s.CmdHook("8", "778", "X", []string{"9"}, "vouch",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "Nur Member") {
		t.Fatalf("nomember reply=%v", *out)
	}
	// Self
	*out = nil
	s.CmdHook("5", "775", "Gast", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "selbst") {
		t.Fatalf("self reply=%v", *out)
	}
	// Nicht agreed
	*out = nil
	s.CmdHook("7", "777", "Mem", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "akzeptiert") {
		t.Fatalf("notagreed reply=%v", *out)
	}
	// Jetzt agreed → vouch zaehlt (1/2)
	s.st.AgreedMark("775")
	*out = nil
	s.CmdHook("7", "777", "Mem", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "(1/2") ||
		len(q.groups) != 0 {
		t.Fatalf("vote reply=%v groups=%v", *out, q.groups)
	}
	// Dup
	*out = nil
	s.CmdHook("7", "777", "Mem", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "bereits") {
		t.Fatalf("dup reply=%v", *out)
	}
	// Zweite Stimme → Quorum → Grant
	*out = nil
	s.CmdHook("8", "778", "Mem2", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if len(q.groups) != 1 || q.groups[0] != "12:775" {
		t.Fatalf("quorum groups=%v", q.groups)
	}
}

// unvouch zieht Stimme zurueck.
func TestUnvouch(t *testing.T) {
	s, q := svc(t, func(c *config.Config) {
		c.Onboard.VouchQuorum = 3
	})
	s.st.AgreedMark("775")
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0",
			"client_nickname": "Gast"},
	}
	fn, out := reply()
	s.CmdHook("7", "777", "Mem", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	s.CmdHook("7", "777", "Mem", []string{"12"}, "unvouch",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[1], "zurückgezogen") {
		t.Fatalf("unvouch reply=%v", *out)
	}
	if len(s.st.VouchList("775", 24*time.Hour)) != 0 {
		t.Fatal("vouch nicht entfernt")
	}
}

// approve/memberkey = Admin-only.
func TestAdminPaths(t *testing.T) {
	s, q := svc(t, nil)
	s.st.AgreedMark("775")
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0",
			"client_nickname": "Gast"},
	}
	fn, out := reply()
	// Nicht-Admin → admin_only
	s.CmdHook("7", "777", "X", []string{"9"}, "approve",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "Berechtigung") {
		t.Fatalf("nonadmin reply=%v", *out)
	}
	// Admin (cldbid 999 in admins)
	*out = nil
	s.CmdHook("7", "999", "Boss", []string{"9"}, "approve",
		[]string{"Gast"}, fn)
	if len(q.groups) != 1 || q.groups[0] != "12:775" {
		t.Fatalf("approve groups=%v", q.groups)
	}
	// Gast ist jetzt Member → memberkey sagt "bereits Member"
	q.infos["5"] = []string{"12"}
	*out = nil
	s.CmdHook("7", "999", "Boss", []string{"9"}, "memberkey",
		[]string{"Gast"}, fn)
	if !strings.Contains((*out)[0], "bereits") {
		t.Fatalf("ismember reply=%v", *out)
	}
	// memberkey an neuen Gast → Key per PM
	q.clients = append(q.clients, map[string]string{
		"clid": "6", "client_type": "0",
		"client_nickname": "Gast2"})
	s.CmdHook("7", "999", "Boss", []string{"9"}, "memberkey",
		[]string{"Gast2"}, fn)
	if len(q.keys) != 1 || q.keys[0] != "12:onboard-key" {
		t.Fatalf("keys=%v", q.keys)
	}
}

// mode none: !agree → na.
func TestAgreeNA(t *testing.T) {
	s, _ := svc(t, func(c *config.Config) { c.Onboard.Mode = "none" })
	fn, out := reply()
	s.CmdHook("5", "775", "N", nil, "agree", nil, fn)
	if !strings.Contains((*out)[0], "nicht aktiv") {
		t.Fatalf("reply=%v", *out)
	}
}

// B1-Regression: WelcomedMark darf agreed nicht zuruecksetzen.
func TestAgreedSurvivesWelcomeMark(t *testing.T) {
	s, _ := svc(t, nil)
	s.st.AgreedMark("775")
	if err := s.st.WelcomedMark("775"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.st.AgreedAt("775"); !ok {
		t.Fatal("WelcomedMark loeschte agreed")
	}
}

// B2-Regression: vouch funktioniert in mode=none (kein agreed-Gate).
func TestVouchModeNone(t *testing.T) {
	s, q := svc(t, func(c *config.Config) { c.Onboard.Mode = "none" })
	q.clients = []map[string]string{
		{"clid": "5", "client_type": "0",
			"client_nickname": "Gast"},
	}
	fn, out := reply()
	s.CmdHook("7", "777", "Mem", []string{"12"}, "vouch",
		[]string{"Gast"}, fn)
	if len(q.groups) != 1 || q.groups[0] != "12:775" {
		t.Fatalf("mode none vouch groups=%v reply=%v", q.groups, *out)
	}
}

// H1: leere cldbid → keine DB-Writes, Fehler-Reply.
func TestEmptyCldbidGuard(t *testing.T) {
	s, _ := svc(t, nil)
	fn, out := reply()
	s.CmdHook("5", "", "N", nil, "agree", nil, fn)
	if !strings.Contains((*out)[0], "aufgelöst") {
		t.Fatalf("reply=%v", *out)
	}
	if _, ok := s.st.AgreedAt(""); ok {
		t.Fatal("agreed-Zeile mit leerer cldbid geschrieben")
	}
}
