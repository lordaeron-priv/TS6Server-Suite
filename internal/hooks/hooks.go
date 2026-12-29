// Package hooks = Webhook-Modul der Suite: eingehende Events
// (GitHub-Push via HTTP, RSS/Atom via Poller) → formatierte
// Posts in TS-Channeln. Aktiv ueber features.webhooks.
package hooks

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// QueryAPI = die vom Modul genutzte Session-Fassade.
type QueryAPI interface {
	// PostToChannel postet Zeilen in cid (atomarer clientmove) —
	// Rueckgabe = Anzahl gesendeter Zeilen.
	PostToChannel(cid string, lines []string) int
	ChannelCid(name string) string
	CalCid() string
}

type feed struct {
	config.FeedConf
	cid string // lazy aufgeloeste Channel-id (cids sind stabil)
}

// Service verwaltet die konfigurierten Feeds.
type Service struct {
	cfg   *config.Runtime
	st    *store.Store
	q     QueryAPI
	log   *slog.Logger
	mu    sync.Mutex // schuetzt feed.cid
	feeds map[string]*feed
}

func New(cfg *config.Runtime, st *store.Store, q QueryAPI,
	log *slog.Logger) *Service {
	s := &Service{cfg: cfg, st: st, q: q, log: log,
		feeds: map[string]*feed{}}
	for _, fc := range cfg.Snapshot().Webhooks.Feeds {
		if fc.Type == "github" && fc.Secret == "" {
			log.Warn("webhooks: github-feed ohne secret — " +
				"endpoint ungeschuetzt", "feed", fc.Name)
		}
		s.feeds[fc.Name] = &feed{FeedConf: fc}
	}
	// Dedupe-Tabelle deckeln: Eintraege >90 Tage purgen.
	if n, err := st.FeedPrune(90 * 24 * time.Hour); err == nil && n > 0 {
		log.Info("feed_items gepurged", "rows", n)
	}
	return s
}

// lang = aktuelle Bot-Sprache (Channel-Posts sind serverweit,
// nicht pro User).
func (s *Service) lang() string { return s.cfg.Snapshot().Bot.Lang }

// channelCid = Ziel-cid des Feeds (lazy, gecacht; "" → Kalender-
// Channel als Default).
func (s *Service) channelCid(f *feed) string {
	if f.Channel == "" {
		return s.q.CalCid()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.cid == "" {
		f.cid = s.q.ChannelCid(f.Channel)
	}
	return f.cid
}

// post sendet fertig formatierte Zeilen in den Feed-Channel —
// Rueckgabe = gesendete Zeilen. TS6 ignoriert `target` bei
// targetmode=2 → die Session moved atomar (move→send→home,
// posMu blockiert andere Channel-Sends).
func (s *Service) post(f *feed, lines []string) int {
	cid := s.channelCid(f)
	if cid == "" {
		s.log.Warn("feed-post: channel nicht auffindbar",
			"feed", f.Name, "channel", f.Channel)
		return 0
	}
	sent := s.q.PostToChannel(cid, lines)
	if sent < len(lines) {
		// cid-Cache verwerfen (Channel koennte umbenannt worden
		// sein) — naechster Post loest neu auf.
		s.mu.Lock()
		f.cid = ""
		s.mu.Unlock()
	}
	return sent
}

// Handle = HTTP-Endpoint POST /hooks/{name} (Push-Feeds, z.B.
// GitHub). Wird vom Web-Server als Extra-Route gemountet.
func (s *Service) Handle(w http.ResponseWriter, r *http.Request) {
	f := s.feeds[r.PathValue("name")]
	if f == nil || f.Type != "github" {
		http.NotFound(w, r)
		return
	}
	s.handleGitHub(w, r, f)
}

// Run startet die RSS-Poller (blockierend bis ctx endet).
// Push-Feeds (github) brauchen keinen Loop.
func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, f := range s.feeds {
		if f.Type != "rss" {
			continue
		}
		wg.Add(1)
		go func(f *feed) {
			defer wg.Done()
			s.pollLoop(ctx, f)
		}(f)
	}
	wg.Wait()
}

// bbSafe macht Fremd-Text BBCode-sicher fuer den Channel-Chat:
// [ ] werden zu ( ), Steuerzeilen/Newlines fallen flach.
func bbSafe(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '[':
			return '('
		case ']':
			return ')'
		case '\n', '\r', '\t':
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// cut kuerzt s hart auf n Runen (mit Ellipse).
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// urlSafe haertet URLs fuer [url=...]: [ ] und Steuerzeichen werden
// percent-encodiert — sonst koennte ein Feed/Payload BBCode in den
// Channel-Chat injizieren (IPv6-Literale bleiben funktional).
var urlEscaper = strings.NewReplacer(
	"[", "%5B", "]", "%5D", " ", "%20", "\n", "", "\r", "", "\t", "")

func urlSafe(u string) string { return urlEscaper.Replace(u) }
