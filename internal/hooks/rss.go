// rss.go — RSS/Atom-Poller: periodischer Fetch, Dedupe via
// feed_items, neue Items → Channel-Post. Erster Lauf seedet
// nur die Dedupe (kein Alter-Items-Spam beim Start).
package hooks

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
)

var httpClient = &http.Client{Timeout: 15 * time.Second}

// rssItem = ein Feed-Eintrag (RSS <item> / Atom <entry>).
type rssItem struct {
	GUID  string
	Title string
	Link  string
}

// pollLoop = ein RSS-Feed: erst seeden, dann periodisch neue
// Items posten (aeltestes zuerst — Channel-Chronologie).
func (s *Service) pollLoop(ctx context.Context, f *feed) {
	items, err := fetchFeed(f.URL)
	if err != nil {
		s.log.Warn("rss-fetch", "feed", f.Name, "err", err)
	} else {
		for _, it := range items {
			if guid := dedupeKey(it); guid != "" {
				s.st.FeedMark(f.Name, guid)
			}
		}
		s.log.Info("rss-feed geseedet", "feed", f.Name,
			"items", len(items))
	}
	tick := time.NewTicker(time.Duration(f.IntervalMin) * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		items, err := fetchFeed(f.URL)
		if err != nil {
			s.log.Warn("rss-fetch", "feed", f.Name, "err", err)
			continue
		}
		// Feeds liefern neueste zuerst → fuer die Ausgabe umdrehen,
		// damit die Chronologie im Channel stimmt.
		var fresh []rssItem
		for i := len(items) - 1; i >= 0; i-- {
			it := items[i]
			guid := dedupeKey(it)
			if guid == "" || s.st.FeedSeen(f.Name, guid) {
				continue
			}
			fresh = append(fresh, it)
		}
		const maxBurst = 5 // Flut-Deckel pro Poll
		if len(fresh) > maxBurst {
			skip := len(fresh) - maxBurst
			for _, it := range fresh[:skip] {
				if guid := dedupeKey(it); guid != "" {
					s.st.FeedMark(f.Name, guid)
				}
			}
			fresh = fresh[skip:]
			s.post(f, []string{i18n.T(s.lang(), "hook.rss.skip",
				f.Name, skip)})
		}
		// Erst posten, dann markieren — sonst frisst die Dedupe
		// Items, deren SendChannel fehlschlug (Retry naechster Poll).
		for _, it := range fresh {
			if !s.post(f, []string{i18n.T(s.lang(), "hook.rss",
				f.Name, cut(bbSafe(it.Title), 140),
				it.Link, "link")}) {
				break // Channel down → Rest naechster Poll
			}
			if guid := dedupeKey(it); guid != "" {
				s.st.FeedMark(f.Name, guid)
			}
		}
	}
}

// dedupeKey = stabiler Item-Schluessel (guid > link > title).
func dedupeKey(it rssItem) string {
	if it.GUID != "" {
		return it.GUID
	}
	if it.Link != "" {
		return it.Link
	}
	return it.Title
}

// fetchFeed laedt + parst RSS2 oder Atom (minimal, local-name-
// basiert — Namespaces werden ignoriert).
func fetchFeed(url string) ([]rssItem, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "TS6Server-Suite/+rss")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseFeed(data)
}

func parseFeed(data []byte) ([]rssItem, error) {
	// RSS 2.0
	var rss struct {
		Channel struct {
			Items []struct {
				GUID  string `xml:"guid"`
				Title string `xml:"title"`
				Link  string `xml:"link"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(data, &rss); err == nil &&
		len(rss.Channel.Items) > 0 {
		var out []rssItem
		for _, it := range rss.Channel.Items {
			out = append(out, rssItem{
				GUID: it.GUID, Title: it.Title, Link: it.Link})
		}
		return out, nil
	}
	// Atom
	var atom struct {
		Entries []struct {
			ID    string `xml:"id"`
			Title string `xml:"title"`
			Links []struct {
				Href string `xml:"href,attr"`
				Rel  string `xml:"rel,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(data, &atom); err != nil {
		return nil, err
	}
	var out []rssItem
	for _, e := range atom.Entries {
		link := ""
		for _, l := range e.Links {
			if l.Rel == "" || l.Rel == "alternate" {
				link = l.Href
				break
			}
		}
		if link == "" && len(e.Links) > 0 {
			link = e.Links[0].Href
		}
		out = append(out, rssItem{GUID: e.ID, Title: e.Title,
			Link: link})
	}
	return out, nil
}
