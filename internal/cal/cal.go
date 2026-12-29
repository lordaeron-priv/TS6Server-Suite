// Package cal = Domain-Helfer (Formatierung, State-Parsing) —
// absichtlich frei von query/store-Details wo moeglich.
package cal

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

// Classes = waehlbare WoW-Klassen (Classic/Forever) — geteilt von
// Web (Select-Optionen) und Bot (Chat-Args).
var Classes = []string{"warrior", "paladin", "hunter", "rogue",
	"priest", "shaman", "mage", "warlock", "druid"}

// classAliases: Chat-Eingaben (en+de) → kanonischer Klassenname.
var classAliases = map[string]string{
	"warrior": "warrior", "krieger": "warrior",
	"paladin": "paladin", "pala": "paladin",
	"hunter": "hunter", "jaeger": "hunter", "jäger": "hunter",
	"rogue": "rogue", "schurke": "rogue",
	"priest": "priest", "priester": "priest", "prie": "priest",
	"shaman": "shaman", "schamane": "shaman",
	"mage": "mage", "magier": "mage",
	"warlock": "warlock", "hexenmeister": "warlock", "lock": "warlock",
	"druid": "druid", "druide": "druid",
}

// ParseClass mappt eine Eingabe auf die kanonische Klasse ("" = keine).
func ParseClass(s string) string { return classAliases[strings.ToLower(s)] }

// ValidClass = kanonischer Klassenname (fuer Form-Validierung).
func ValidClass(s string) bool { return slices.Contains(Classes, s) }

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
	if e.MaxAttendees > 0 {
		sb.WriteString(fmt.Sprintf(" [Limit %d]", e.MaxAttendees))
	}
	if e.SoftresID != "" {
		sb.WriteString("\n📋 SR: https://softres.it/raid/" + e.SoftresID)
	}
	var yes, standby, pending, no, maybe, denied []string
	for _, r := range rsvps {
		s := BBSafe(r.Name) + roleTag(r.Role, r.Class)
		if r.Note != "" {
			s += " (" + BBSafe(r.Note) + ")"
		}
		switch {
		case r.Status == "denied":
			denied = append(denied, s)
		case r.State == "yes" && r.Status == "standby":
			standby = append(standby, s)
		case r.State == "yes" && r.Status == "pending":
			pending = append(pending, s)
		case r.State == "yes":
			yes = append(yes, s)
		case r.State == "no":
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
	put("⏳", standby)
	put("🕐", pending)
	put("❔", maybe)
	put("❌", no)
	put("⛔", denied)
	return sb.String()
}

// BBSafe = BBCode-Neutralisierung fuer User-Text — [ ] werden zu
// ( ). Doppelter Nutzen: Output (PM-Listen, Channel-Flaechen) UND
// Input (Titel/Notizen beim Schreiben neutralisieren, damit keine
// rohen [b]-Tags im Web-UI kleben bleiben). Idempotent.
var bbEscaper = strings.NewReplacer("[", "(", "]", ")")

func BBSafe(s string) string { return bbEscaper.Replace(s) }

// BBStrip = BBCode-Tags beim Schreiben entfernen, Text behalten —
// "[b]Fett[/b]" → "Fett", "[url=x]Klick[/url]" → "Klick".
// Klammern ohne Tag-Muster ("[Gruppe A]", "[1d6]") bleiben stehen.
// Sauberer fuer die Web-Anzeige als BBSafe (keine (b)-Reste).
func BBStrip(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	isAlpha := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for i := 0; i < len(s); {
		if s[i] != '[' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i + 1
		if j < len(s) && s[j] == '/' {
			j++
		}
		k := j
		if k < len(s) && isAlpha(s[k]) {
			k++
			for k < len(s) && (isAlpha(s[k]) || s[k] >= '0' && s[k] <= '9') {
				k++
			}
			if k < len(s) && s[k] == '=' {
				for k < len(s) && s[k] != ']' {
					k++
				}
			}
			if k < len(s) && s[k] == ']' {
				i = k + 1 // komplettes Tag entfernen
				continue
			}
		}
		b.WriteByte('[') // kein Tag — Klammer als Text behalten
		i++
	}
	return b.String()
}

// roleTag = Rolle/Klasse als Text hinter dem Namen (" [heal/priest]").
func roleTag(r, class string) string {
	switch {
	case r == "":
		if class == "" {
			return ""
		}
		return " [" + class + "]"
	case class == "":
		return " [" + r + "]"
	}
	return " [" + r + "/" + class + "]"
}
