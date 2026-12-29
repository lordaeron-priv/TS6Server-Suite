// github.go — GitHub-Webhook-Empfaenger: HMAC-Verifikation,
// Delivery-Dedupe, Event→BBCode-Formatierung → Channel-Post.
package hooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/i18n"
)

// ghPayload = nur die Felder, die das Format braucht
// (push/pull_request/release/issues/ping).
type ghPayload struct {
	Ref        string `json:"ref"`     // push: refs/heads/<branch>
	Compare    string `json:"compare"` // push: Diff-URL
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Pusher struct {
		Name string `json:"name"`
	} `json:"pusher"`
	Commits []struct {
		Message string `json:"message"`
		Author  struct {
			Name string `json:"name"`
		} `json:"author"`
	} `json:"commits"`
	Action      string `json:"action"`
	PullRequest struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		Merged  bool   `json:"merged"`
		User    struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"pull_request"`
	Release struct {
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
		HTMLURL string `json:"html_url"`
	} `json:"release"`
	Issue struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		HTMLURL string `json:"html_url"`
		User    struct {
			Login string `json:"login"`
		} `json:"user"`
	} `json:"issue"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

// handleGitHub verarbeitet eine GitHub-Webhook-Zustellung.
// Ablauf: Signatur → Delivery-Dedupe → Event-Format → Post.
func (s *Service) handleGitHub(w http.ResponseWriter,
	r *http.Request, f *feed) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read", http.StatusBadRequest)
		return
	}
	// HMAC: konfiguriertes Secret ist Pflicht-Check (GitHub-Standard
	// X-Hub-Signature-256). Ohne Secret: offener Endpoint — im Config-
	// Template als Risiko kommentiert.
	if f.Secret != "" {
		sig := r.Header.Get("X-Hub-Signature-256")
		mac := hmac.New(sha256.New, []byte(f.Secret))
		mac.Write(body)
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(sig), []byte(want)) {
			s.log.Warn("webhook: falsche signatur", "feed", f.Name)
			http.Error(w, "bad signature", http.StatusForbidden)
			return
		}
	}
	// Dedupe auf GitHub-Delivery-GUID → Retries sind idempotent.
	// WICHTIG: erst NACH erfolgreichem Post markieren — sonst frisst
	// die Dedupe ein Event, dessen SendChannel fehlschlug.
	guid := r.Header.Get("X-GitHub-Delivery")
	if guid != "" && s.st.FeedSeen(f.Name, guid) {
		w.WriteHeader(http.StatusOK)
		return
	}

	event := r.Header.Get("X-GitHub-Event")
	var p ghPayload
	if event != "ping" {
		if err := json.Unmarshal(body, &p); err != nil {
			http.Error(w, "json", http.StatusBadRequest)
			return
		}
	}
	lines := s.formatGitHub(event, &p)
	if len(lines) == 0 {
		if guid != "" {
			s.st.FeedMark(f.Name, guid)
		}
		w.WriteHeader(http.StatusOK) // unbekanntes/ping: ack, kein Post
		return
	}
	if s.post(f, lines) < len(lines) {
		// 502 → GitHub liefert erneut; Dedupe greift dann korrekt.
		http.Error(w, "channel post failed", http.StatusBadGateway)
		return
	}
	if guid != "" {
		s.st.FeedMark(f.Name, guid)
	}
	w.WriteHeader(http.StatusOK)
}

// formatGitHub = Event → 0..n BBCode-Zeilen (0 = nichts posten).
func (s *Service) formatGitHub(event string, p *ghPayload) []string {
	l := s.lang()
	repo := bbSafe(p.Repository.FullName)
	switch event {
	case "push":
		if len(p.Commits) == 0 {
			return nil // z.B. Branch-Loeschung — nichts postenswertes
		}
		branch := strings.TrimPrefix(p.Ref, "refs/heads/")
		msgs := []string{}
		for _, c := range p.Commits {
			// nur erste Commit-Zeile (Subjects, keine Bodies)
			subj := cut(bbSafe(strings.SplitN(c.Message, "\n", 2)[0]), 80)
			msgs = append(msgs, subj)
			if len(msgs) == 3 {
				break
			}
		}
		sum := strings.Join(msgs, " · ")
		if rest := len(p.Commits) - len(msgs); rest > 0 {
			sum += " " + i18n.T(l, "hook.more", rest)
		}
		line := i18n.T(l, "hook.push", repo, len(p.Commits),
			bbSafe(branch), bbSafe(p.Pusher.Name), sum)
		if p.Compare != "" {
			line += " " + i18n.T(l, "hook.link",
				urlSafe(p.Compare), i18n.T(l, "hook.compare"))
		}
		return []string{line}
	case "pull_request":
		act := p.Action
		if act == "closed" && p.PullRequest.Merged {
			act = "merged"
		}
		if act != "opened" && act != "closed" && act != "merged" &&
			act != "reopened" {
			return nil // edited/labeled/assigned etc. = Rauschen
		}
		line := i18n.T(l, "hook.pr", repo, p.PullRequest.Number,
			i18n.T(l, "hook.act."+act), bbSafe(p.PullRequest.Title),
			bbSafe(p.Sender.Login))
		line += " " + i18n.T(l, "hook.link",
			urlSafe(p.PullRequest.HTMLURL), "PR")
		return []string{line}
	case "release":
		if p.Action != "published" && p.Action != "created" {
			return nil
		}
		name := p.Release.Name
		if name == "" || name == p.Release.TagName {
			name = p.Release.TagName
		} else {
			name += " (" + p.Release.TagName + ")"
		}
		line := i18n.T(l, "hook.rel", repo, bbSafe(name),
			bbSafe(p.Sender.Login))
		line += " " + i18n.T(l, "hook.link",
			urlSafe(p.Release.HTMLURL), "release")
		return []string{line}
	case "issues":
		if p.Action != "opened" && p.Action != "closed" &&
			p.Action != "reopened" {
			return nil
		}
		line := i18n.T(l, "hook.issue", repo, p.Issue.Number,
			i18n.T(l, "hook.act."+p.Action), bbSafe(p.Issue.Title),
			bbSafe(p.Sender.Login))
		line += " " + i18n.T(l, "hook.link",
			urlSafe(p.Issue.HTMLURL), "issue")
		return []string{line}
	}
	return nil
}
