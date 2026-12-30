package hooks

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

func testLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeQ struct {
	sent  []string
	moves []string
	cids  map[string]string
	fail  bool // simuliert Send-Fehler
}

// PostToChannel emuliert die Session: Fremd-cid → move hin/zurueck,
// Zeilen-Ausfall stoppt den Rest.
func (f *fakeQ) PostToChannel(cid string, lines []string) int {
	foreign := cid != "" && cid != f.CalCid()
	if foreign {
		f.moves = append(f.moves, cid)
	}
	sent := 0
	for _, l := range lines {
		if f.fail {
			break
		}
		f.sent = append(f.sent, cid+"|"+l)
		sent++
	}
	if foreign {
		f.moves = append(f.moves, f.CalCid())
	}
	return sent
}
func (f *fakeQ) ChannelCid(name string) string { return f.cids[name] }
func (f *fakeQ) CalCid() string                { return "42" }

func svc(t *testing.T, feeds []config.FeedConf) (*Service, *fakeQ) {
	t.Helper()
	c := &config.Config{}
	c.Bot.Lang = "de"
	c.Webhooks.Feeds = feeds
	rc := config.NewRuntime(c)
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	q := &fakeQ{cids: map[string]string{"dev-feed": "7"}}
	return New(rc, st, q, testLog()), q
}

func TestBBSafe(t *testing.T) {
	got := bbSafe("fix [url]x[/url]\nnew  line\ttab")
	if strings.ContainsAny(got, "[]\n\t") {
		t.Fatalf("bbSafe left unsafe chars: %q", got)
	}
	if got != "fix (url)x(/url) new line tab" {
		t.Fatalf("bbSafe = %q", got)
	}
}

func TestFormatPush(t *testing.T) {
	s, _ := svc(t, nil)
	var p ghPayload
	p.Repository.FullName = "org/repo"
	p.Ref = "refs/heads/main"
	p.Pusher.Name = "dev-user"
	p.Compare = "https://example/c"
	for _, m := range []string{"a", "b", "c", "d", "e"} {
		p.Commits = append(p.Commits, struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
			} `json:"author"`
		}{Message: m})
	}
	lines := s.formatGitHub("push", &p)
	if len(lines) != 1 {
		t.Fatalf("lines=%v", lines)
	}
	l := lines[0]
	for _, want := range []string{"org/repo", "+5", "main", "dev-user",
		"a · b · c", "+2", "[url=https://example/c]"} {
		if !strings.Contains(l, want) {
			t.Fatalf("push line %q missing %q", l, want)
		}
	}
	// ping + unbekanntes Event → kein Post
	if s.formatGitHub("ping", &p) != nil ||
		s.formatGitHub("create", &p) != nil {
		t.Fatal("ping/create sollten keine Zeilen liefern")
	}
	// PR-Rauschen (labeled) → nil
	p.Action = "labeled"
	if s.formatGitHub("pull_request", &p) != nil {
		t.Fatal("labeled-PR sollte nicht posten")
	}
}

func TestPostResolvesChannel(t *testing.T) {
	feeds := []config.FeedConf{
		{Name: "dev", Type: "github", Channel: "dev-feed"},
		{Name: "nochan", Type: "github"},
	}
	s, q := svc(t, feeds)
	s.post(s.feeds["dev"], []string{"x"})
	s.post(s.feeds["nochan"], []string{"y"})
	if len(q.sent) != 2 || q.sent[0] != "7|x" || q.sent[1] != "42|y" {
		t.Fatalf("sent=%v", q.sent)
	}
	// Fremd-Channel = move hin (7) + zurueck (42); Heimat = kein Move
	if len(q.moves) != 2 || q.moves[0] != "7" || q.moves[1] != "42" {
		t.Fatalf("moves=%v", q.moves)
	}
	// Teilfehler → nur gesendete Zeilen gemeldet + cid-Cache invalidiert
	q.fail = true
	if n := s.post(s.feeds["dev"], []string{"a", "b"}); n != 0 {
		t.Fatalf("post bei Fehler = %d", n)
	}
	q.fail = false
	if s.feeds["dev"].cid != "" {
		t.Fatal("cid-Cache sollte nach Fehler invalidiert sein")
	}
}

func TestFeedDedupe(t *testing.T) {
	s, _ := svc(t, nil)
	st := s.st
	if st.FeedSeen("dev", "g1") {
		t.Fatal("unbekannte guid als seen")
	}
	st.FeedMark("dev", "g1")
	if !st.FeedSeen("dev", "g1") {
		t.Fatal("guid nach Mark nicht seen")
	}
	// anderes feed = eigenstaendiger Raum
	if st.FeedSeen("other", "g1") {
		t.Fatal("guid leckt zwischen feeds")
	}
}

func TestParseFeedRSS(t *testing.T) {
	doc := `<?xml version="1.0"?><rss version="2.0"><channel>
		<item><guid>g1</guid><title>Erster</title><link>https://a/1</link></item>
		<item><title>Zweiter</title><link>https://a/2</link></item>
		</channel></rss>`
	items, err := parseFeed([]byte(doc))
	if err != nil || len(items) != 2 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if items[0].GUID != "g1" || items[1].Link != "https://a/2" {
		t.Fatalf("parse=%+v", items)
	}
	if dedupeKey(items[1]) != "https://a/2" {
		t.Fatal("guid-Fallback link")
	}
}

func TestParseFeedAtom(t *testing.T) {
	doc := `<?xml version="1.0"?>
	<feed xmlns="http://www.w3.org/2005/Atom">
		<entry><id>urn:1</id><title>Eins</title>
			<link rel="self" href="https://a/self"/>
			<link rel="alternate" href="https://a/1"/></entry>
	</feed>`
	items, err := parseFeed([]byte(doc))
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if items[0].Link != "https://a/1" {
		t.Fatalf("atom link = %q (alternate sollte gewinnen)",
			items[0].Link)
	}
}
