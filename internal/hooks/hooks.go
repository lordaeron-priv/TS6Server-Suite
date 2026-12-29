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

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// QueryAPI = die vom Modul genutzte Session-Fassade.
type QueryAPI interface {
	SendChannel(cid, msg string) query.Result
	ChannelCid(name string) string
	CalCid() string
	ClientMove(cid string) query.Result
}

type feed struct {
	config.FeedConf
	cid string // lazy aufgeloeste Channel-id (cids sind stabil)
}

// Service verwaltet die konfigurierten Feeds.
type Service struct {
	cfg    *config.Runtime
	st     *store.Store
	q      QueryAPI
	log    *slog.Logger
	mu     sync.Mutex // schuetzt feed.cid
	postMu sync.Mutex // serialisiert ALLE Channel-Posts (Move-Atomik)
	feeds  map[string]*feed
}

func New(cfg *config.Runtime, st *store.Store, q QueryAPI,
	log *slog.Logger) *Service {
	s := &Service{cfg: cfg, st: st, q: q, log: log,
		feeds: map[string]*feed{}}
	for _, fc := range cfg.Snapshot().Webhooks.Feeds {
		s.feeds[fc.Name] = &feed{FeedConf: fc}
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
// true = alles raus. TS6 ignoriert `target` bei targetmode=2:
// Posts gehen in den Channel, in dem der Query-Client SITZT.
// Fremd-Channel → clientmove hin, posten, clientmove zurueck
// (serialisiert ueber postMu — parallele Feeds duerfen die
// Position nicht racen).
func (s *Service) post(f *feed, lines []string) bool {
	cid := s.channelCid(f)
	if cid == "" {
		s.log.Warn("feed-post: channel nicht auffindbar",
			"feed", f.Name, "channel", f.Channel)
		return false
	}
	home := s.q.CalCid()
	s.postMu.Lock()
	defer s.postMu.Unlock()
	moved := false
	if home != cid {
		if r := s.q.ClientMove(cid); !r.OK {
			s.log.Warn("feed-post: move zu channel fehlgeschlagen",
				"feed", f.Name, "cid", cid, "err", r.Message)
			return false
		}
		moved = true
	}
	ok := true
	for _, l := range lines {
		if r := s.q.SendChannel(cid, l); !r.OK {
			s.mu.Lock()
			f.cid = ""
			s.mu.Unlock()
			s.log.Warn("feed-post fehlgeschlagen",
				"feed", f.Name, "err", r.Message)
			ok = false
			break
		}
	}
	// zurueck in den Heimat-Channel (Kalender-Notify + Bedienung)
	if moved && home != "" {
		if r := s.q.ClientMove(home); !r.OK {
			s.log.Warn("feed-post: rueck-move fehlgeschlagen",
				"home", home, "err", r.Message)
		}
	}
	return ok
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
