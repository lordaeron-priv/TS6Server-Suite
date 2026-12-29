package automod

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

// fakeRes = Resolver-Fake: Exec dispatcht auf clientlist/
// servergrouplist/clientinfo; Gruppen-Calls + PMs werden aufgezeichnet.
type fakeRes struct {
	self      string
	pms       []string
	sgAdded   []string
	sgDeleted []string
	kicked    []string
	banned    []string
	clients   []map[string]string // clientlist -uid -groups Rows
	groups    []map[string]string // servergrouplist Rows
	dbid      map[string][]string // clid → {cldbid,nick,sgs,ctype}
	infos     map[string]string   // clid → uid (clientinfo-Fallback)
}

func (f *fakeRes) Exec(c *query.Command) query.Result {
	arg := func(k string) string {
		for _, p := range c.Params {
			if p[0] == k {
				return p[1]
			}
		}
		return ""
	}
	// Raw-Kommandos (servergrouplist) haben leeren Name → RawStr
	// auswerten (gleiche Semantik wie beim echten Client).
	name := c.Name
	if name == "" {
		name = strings.Fields(c.RawStr)[0]
	}
	switch name {
	case "clientlist":
		return query.Result{OK: true, Rows: f.clients}
	case "servergrouplist":
		return query.Result{OK: true, Rows: f.groups}
	case "clientinfo":
		rows := []map[string]string{}
		if uid := f.infos[arg("clid")]; uid != "" {
			rows = append(rows,
				map[string]string{"client_unique_identifier": uid})
		}
		return query.Result{OK: true, Rows: rows}
	case "servergroupaddclient":
		f.sgAdded = append(f.sgAdded,
			arg("sgid")+"/"+arg("cldbid"))
		return query.Result{OK: true}
	case "servergroupdelclient":
		f.sgDeleted = append(f.sgDeleted,
			arg("sgid")+"/"+arg("cldbid"))
		return query.Result{OK: true}
	case "clientkick":
		f.kicked = append(f.kicked, arg("clid"))
		return query.Result{OK: true}
	case "banadd":
		f.banned = append(f.banned, arg("uid"))
		return query.Result{OK: true}
	}
	return query.Result{OK: true}
}

func (f *fakeRes) SendPM(clid, msg string) query.Result {
	f.pms = append(f.pms, clid+"|"+msg)
	return query.Result{OK: true}
}
func (f *fakeRes) PostToChannel(cid string, lines []string) int {
	return len(lines)
}
func (f *fakeRes) ChannelCid(name string) string { return "0" }
func (f *fakeRes) ServerGroupAddClient(sgid, cldbid string) query.Result {
	f.sgAdded = append(f.sgAdded, sgid+"/"+cldbid)
	return query.Result{OK: true}
}
func (f *fakeRes) ServerGroupDelClient(sgid, cldbid string) query.Result {
	f.sgDeleted = append(f.sgDeleted, sgid+"/"+cldbid)
	return query.Result{OK: true}
}
func (f *fakeRes) SelfClid() string { return f.self }
func (f *fakeRes) HomeCid() string  { return "24" }
func (f *fakeRes) ClientDBID(clid string) (string, string,
	[]string, string) {
	if v, ok := f.dbid[clid]; ok {
		return v[0], v[1], strings.Split(v[2], ","), v[3]
	}
	return "", "", nil, "0"
}

// fakeAudit zeichnet audit.Log-Calls auf.
type fakeAudit struct{ rows []string }

func (f *fakeAudit) Log(kind, ac, an, tc, tn, detail string) {
	f.rows = append(f.rows, kind+"|"+detail)
}

type fakeLinks struct{ minted []string }

func (f *fakeLinks) AdminLink(cldbid, nick string, sgs []string,
	next string) string {
	f.minted = append(f.minted, cldbid+"→"+next)
	return "https://x.test/auth?t=TOK" + cldbid
}

func tmpSvc(t *testing.T) (*Service, *fakeRes, *fakeAudit, *fakeLinks) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{}
	cfg.Bot.Lang = "de"
	cfg.Web.PublicURL = "https://x.test"
	cfg.AutoMod = config.AutoModConf{
		RaidJoins: 4, RaidWindow: 60, KnownFactor: 30,
		MutedGroup: 12, MuteMin: 30,
		FloodMsgs: 3, FloodWindow: 30}
	res := &fakeRes{self: "1"}
	au := &fakeAudit{}
	ln := &fakeLinks{}
	sv := New(config.NewRuntime(cfg), st, res,
		slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	sv.Audit, sv.Links = au, ln
	return sv, res, au, ln
}

func enter(clid, cldbid, nick string) map[string]string {
	return map[string]string{"clid": clid,
		"client_database_id": cldbid, "client_nickname": nick,
		"client_type": "0", "client_unique_identifier": "uid" + clid}
}

// Raid-Detektor: Schwellen-Alarm → Audit + Admin-PMs + Flagged-Set.
func TestRaidAlarm(t *testing.T) {
	sv, res, au, ln := tmpSvc(t)
	res.groups = []map[string]string{{"sgid": "6", "name": "Server Admin"}}
	// Online: ein Server-Admin (sg 6), ein Normalo, ein Query-Client.
	res.clients = []map[string]string{
		{"clid": "50", "client_database_id": "100",
			"client_nickname": "Root", "client_type": "0",
			"client_servergroups": "6"},
		{"clid": "51", "client_database_id": "101",
			"client_nickname": "Bob", "client_type": "0",
			"client_servergroups": "9"},
		{"clid": "52", "client_database_id": "",
			"client_nickname": "query", "client_type": "1"}}
	// 4 unbekannte Joins → Alarm (Schwelle raid_joins=4).
	sv.OnEnter(enter("10", "200", "r1"))
	sv.OnEnter(enter("11", "201", "r2"))
	sv.OnEnter(enter("12", "202", "r3"))
	if len(res.pms) != 0 {
		t.Fatalf("vorzeitiger Alarm: %v", res.pms)
	}
	sv.OnEnter(enter("13", "203", "r4"))
	if len(res.pms) != 1 || !strings.Contains(res.pms[0], "50|") {
		t.Fatalf("admin-pm: %v", res.pms)
	}
	if !strings.Contains(res.pms[0], "Raid-Verdacht") ||
		!strings.Contains(res.pms[0], "auth?t=") {
		t.Fatalf("pm-inhalt: %q", res.pms[0])
	}
	if len(ln.minted) != 1 || ln.minted[0] != "100→/automod" {
		t.Fatalf("admin-link: %v", ln.minted)
	}
	if len(sv.Flagged()) != 4 {
		t.Fatalf("flagged: %v", sv.Flagged())
	}
	found := false
	for _, r := range au.rows {
		if strings.HasPrefix(r, "raid|") {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit: %v", au.rows)
	}
}

// Bekannte Joiner (welcomed) zaehlen nur known_factor → keine
// Fehlalarme beim normalen Gilden-Login.
func TestRaidKnownWeight(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	res.clients = []map[string]string{
		{"clid": "50", "client_database_id": "100",
			"client_nickname": "Root", "client_type": "0",
			"client_servergroups": "6"}}
	res.groups = []map[string]string{{"sgid": "6", "name": "Server Admin"}}
	st := sv.st
	for _, db := range []string{"200", "201", "202"} {
		st.WelcomedMark(db)
	}
	sv.OnEnter(enter("10", "200", "m1"))
	sv.OnEnter(enter("11", "201", "m2"))
	sv.OnEnter(enter("12", "202", "m3"))
	// 3 bekannte ×0.3 = 0.9 → weit unter Schwelle 4
	if load := sv.WindowLoad(); load > 1.0 {
		t.Fatalf("window: %v", load)
	}
	// plus 3 Fremde = 3 + 0.9 → noch kein Alarm
	sv.OnEnter(enter("13", "300", "r1"))
	sv.OnEnter(enter("14", "301", "r2"))
	sv.OnEnter(enter("15", "302", "r3"))
	if len(res.pms) != 0 {
		t.Fatalf("fehlalarm: %v", res.pms)
	}
	// ein vierter Fremder → 3.9 + 1.0 = 4.9 ≥ 4 → Alarm
	sv.OnEnter(enter("16", "303", "r4"))
	if len(res.pms) == 0 {
		t.Fatalf("alarm fehlt")
	}
}

// Mute/Unmute: Gruppe zu/weg + Tabellenzeile + Audit + PM an Ziel.
func TestMuteUnmute(t *testing.T) {
	sv, res, au, _ := tmpSvc(t)
	res.clients = []map[string]string{
		{"clid": "50", "client_database_id": "9",
			"client_nickname": "Frodo", "client_type": "0"}}
	if err := sv.Mute("9", "Frodo", 15, "spam", "1", "Root"); err != nil {
		t.Fatalf("mute: %v", err)
	}
	if len(res.sgAdded) != 1 || res.sgAdded[0] != "12/9" {
		t.Fatalf("sgadd: %v", res.sgAdded)
	}
	muted := sv.Muted()
	if len(muted) != 1 || muted[0].Cldbid != "9" ||
		muted[0].Reason != "spam" || muted[0].Until == 0 {
		t.Fatalf("muted: %+v", muted)
	}
	// PM ans Ziel (online)
	pmOK := false
	for _, p := range res.pms {
		if strings.HasPrefix(p, "50|") {
			pmOK = true
		}
	}
	if !pmOK {
		t.Fatalf("keine ziel-pm: %v", res.pms)
	}
	if err := sv.Unmute("9", "1", "Root"); err != nil {
		t.Fatalf("unmute: %v", err)
	}
	if len(res.sgDeleted) != 1 || res.sgDeleted[0] != "12/9" {
		t.Fatalf("sgdel: %v", res.sgDeleted)
	}
	if len(sv.Muted()) != 0 {
		t.Fatalf("immer noch muted")
	}
	// Audit: mute + unmute
	var kinds []string
	for _, r := range au.rows {
		kinds = append(kinds, strings.Split(r, "|")[0])
	}
	if len(kinds) != 2 || kinds[0] != "mute" || kinds[1] != "unmute" {
		t.Fatalf("audit-kinds: %v", kinds)
	}
}

// Mute ohne muted_group = sauberer Fehler statt stiller Wirkungslos.
func TestMuteNoGroup(t *testing.T) {
	sv, _, _, _ := tmpSvc(t)
	sv.cfg.ApplySetting("automod.muted_group", "0")
	if err := sv.Mute("9", "F", 0, "", "", ""); err == nil {
		t.Fatalf("mute ohne gruppe muss fehlschlagen")
	}
}

// Auto-Unmute: abgelaufene Zeilen werden vom Ticker weggeraeumt —
// hier direkt MutesDue + Unmute (Ticker-Intervall in Run getestet
// waere flake-anfaellig).
func TestMuteExpiry(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	st := sv.st
	st.MuteAdd(&store.Mute{Cldbid: "9", Nick: "F",
		Until: time.Now().Unix() - 10, TS: 1})
	due := st.MutesDue(time.Now().Unix())
	if len(due) != 1 || due[0].Cldbid != "9" {
		t.Fatalf("due: %v", due)
	}
	for _, m := range due {
		sv.Unmute(m.Cldbid, "", "")
	}
	if len(sv.Muted()) != 0 || len(res.sgDeleted) != 1 {
		t.Fatalf("nach auto-unmute: %v %v", sv.Muted(), res.sgDeleted)
	}
}

// Flood: flood_msgs+1 Msgs → Warn-PM; Wiederholung im Fenster →
// Auto-Mute. Admins sind davon ausgenommen.
func TestFlood(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	res.dbid = map[string][]string{"9": {"77", "Spammer", "9", "0"}}
	msg := func(clid string) {
		sv.OnText(map[string]string{"invokerid": clid,
			"targetmode": "2", "msg": "hallo"})
	}
	msg("9")
	msg("9")
	msg("9")
	if len(res.pms) != 0 {
		t.Fatalf("fruehwarnung: %v", res.pms)
	}
	msg("9") // 4 > flood_msgs=3 → Warnung
	if len(res.pms) != 1 || !strings.Contains(res.pms[0], "9|") {
		t.Fatalf("warn: %v", res.pms)
	}
	msg("9") // Wiederholer im Fenster → Auto-Mute (cldbid 77)
	if len(res.sgAdded) != 1 || res.sgAdded[0] != "12/77" {
		t.Fatalf("auto-mute: %v", res.sgAdded)
	}
}

// Admin-Flood ist kein Verstoss (kein Auto-Mute).
func TestFloodAdminExempt(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	res.groups = []map[string]string{{"sgid": "6", "name": "Server Admin"}}
	res.dbid = map[string][]string{"9": {"100", "Root", "6", "0"}}
	msg := func() {
		sv.OnText(map[string]string{"invokerid": "9",
			"targetmode": "2", "msg": "x"})
	}
	for i := 0; i < 6; i++ {
		msg()
	}
	if len(res.sgAdded) != 0 {
		t.Fatalf("admin gemutet: %v", res.sgAdded)
	}
}

// Wortfilter: Blockliste trifft → Warnung statt Channel-Aktion.
func TestWordFilter(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	sv.cfg.ApplySetting("automod.words", "idiot,nazi")
	sv.OnText(map[string]string{"invokerid": "9",
		"targetmode": "2", "msg": "du IDIOT"})
	if len(res.pms) != 1 || !strings.Contains(res.pms[0], "9|") {
		t.Fatalf("wort-warn: %v", res.pms)
	}
}

// !mute/!unmute/!muted: Gate + Nick-Aufloesung + Liste.
func TestCmdMute(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	res.groups = []map[string]string{{"sgid": "6", "name": "Server Admin"}}
	res.clients = []map[string]string{
		{"clid": "50", "client_database_id": "9",
			"client_nickname": "Frodo", "client_type": "0"}}
	var replies []string
	reply := func(l string) { replies = append(replies, l) }

	// Normalo → abgelehnt
	if !sv.CmdHook("5", "7", "User", []string{"9"}, "mute",
		[]string{"Frodo"}, reply) ||
		replies[0] != "Keine Berechtigung." {
		t.Fatalf("gate: %v", replies)
	}
	replies = nil
	// Admin per SG → mute per Nick
	sv.CmdHook("5", "7", "Mod", []string{"6"}, "mute",
		[]string{"Frodo", "10", "spammen"}, reply)
	if len(res.sgAdded) != 1 || res.sgAdded[0] != "12/9" {
		t.Fatalf("mute: %v %v", res.sgAdded, replies)
	}
	// !muted zeigt den Eintrag
	replies = nil
	sv.CmdHook("5", "7", "Mod", []string{"6"}, "muted", nil, reply)
	if len(replies) != 1 || !strings.Contains(replies[0], "Frodo") {
		t.Fatalf("muted: %v", replies)
	}
	// !unmute per Nick
	replies = nil
	sv.CmdHook("5", "7", "Mod", []string{"6"}, "unmute",
		[]string{"fro"}, reply) // Substring-Match
	if len(res.sgDeleted) != 1 {
		t.Fatalf("unmute: %v %v", res.sgDeleted, replies)
	}
	// unbekanntes Kommando → Hook laesst durch
	if sv.CmdHook("5", "7", "M", []string{"6"}, "kalender",
		nil, reply) {
		t.Fatalf("hook muss false fuer fremde cmds")
	}
}

// Batch-Aktionen: kick prueft die Identitaet am clid gegen
// clientlist (clid-Reuse-Schutz), ban nutzt die gespeicherte uid
// (greift auch offline); uid-Fallback via clientlist.
func TestBatch(t *testing.T) {
	sv, res, _, _ := tmpSvc(t)
	sv.OnEnter(enter("10", "200", "r1"))
	sv.OnEnter(enter("11", "201", "r2"))
	sv.OnEnter(enter("12", "202", "r3"))
	sv.OnEnter(enter("13", "203", "r4")) // → Alarm, flagged=4
	// Nach-Alarm-Joiner ohne uid im Notify → flagged via raidActive
	sv.OnEnter(map[string]string{"clid": "14",
		"client_database_id": "204", "client_nickname": "r5",
		"client_type": "0"})
	if len(sv.Flagged()) != 5 {
		t.Fatalf("flagged: %v", sv.Flagged())
	}
	// Zum Klick-Zeitpunkt: r1/r2 online, r3 weg, clid 13 inzwischen
	// ein ANDERER Client (Reuse), r5 online mit uid.
	res.clients = []map[string]string{
		{"clid": "10", "client_database_id": "200",
			"client_unique_identifier": "uid10", "client_type": "0"},
		{"clid": "11", "client_database_id": "201",
			"client_unique_identifier": "uid11", "client_type": "0"},
		{"clid": "13", "client_database_id": "999",
			"client_unique_identifier": "uidX", "client_type": "0"},
		{"clid": "14", "client_database_id": "204",
			"client_unique_identifier": "uid14", "client_type": "0"}}
	// kick: nur Identitaets-Matches am clid → 10, 11, 14
	if n := sv.KickFlagged("1", "Root"); n != 3 ||
		len(res.kicked) != 3 {
		t.Fatalf("kick: %d %v", n, res.kicked)
	}
	for _, cl := range res.kicked {
		if cl == "13" {
			t.Fatalf("clid-reuse gekickt: %v", res.kicked)
		}
	}
	// ban: alle 5 — uids aus flag bzw. clientlist-Fallback (r3/r4
	// offline trotzdem gebannt, uid = Identitaet).
	if n := sv.BanFlagged("1", "Root"); n != 5 ||
		len(res.banned) != 5 {
		t.Fatalf("ban: %d %v", n, res.banned)
	}
}
