// Package cal = Domain-Helfer (Formatierung, State-Parsing) —
// absichtlich frei von query/store-Details wo moeglich.
package cal

import (
	"fmt"
	"strings"
	"time"

	"github.com/lordaeron-priv/ts6-calbot/internal/store"
)

// ParseState mappt Nutzereingaben (de/en) auf den internen State.
func ParseState(s string) (string, bool) {
	switch strings.ToLower(s) {
	case "yes", "ja", "y", "j":
		return "yes", true
	case "no", "nein", "n":
		return "no", true
	case "maybe", "vielleicht", "m", "v":
		return "maybe", true
	}
	return "", false
}

// FormatEvent rendert ein Event mit RSVP-Liste fuer PM-Antworten.
func FormatEvent(lang string, e *store.Event, rsvps []store.RSVP) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("#%d %s — %s, %d min",
		e.ID, e.Title, time.Unix(e.StartTS, 0).Format("02.01.2006 15:04"),
		e.DurationMin))
	if e.Description != "" {
		sb.WriteString("\n" + e.Description)
	}
	if e.State != "open" {
		sb.WriteString(" [" + e.State + "]")
	}
	var yes, no, maybe []string
	for _, r := range rsvps {
		s := r.Name
		if r.Note != "" {
			s += " (" + r.Note + ")"
		}
		switch r.State {
		case "yes":
			yes = append(yes, s)
		case "no":
			no = append(no, s)
		default:
			maybe = append(maybe, s)
		}
	}
	put := func(label string, l []string) {
		if len(l) > 0 {
			sb.WriteString("\n" + label + ": " + strings.Join(l, ", "))
		}
	}
	put("✅", yes)
	put("❔", maybe)
	put("❌", no)
	return sb.String()
}
