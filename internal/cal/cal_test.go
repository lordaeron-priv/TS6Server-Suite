package cal

import (
	"strings"
	"testing"
	"time"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
)

func TestParseState(t *testing.T) {
	for in, want := range map[string]string{
		"yes": "yes", "ja": "yes", "y": "yes", "j": "yes", "JA": "yes",
		"no": "no", "nein": "no", "n": "no", "NEIN": "no",
		"maybe": "maybe", "vielleicht": "maybe", "m": "maybe", "v": "maybe",
	} {
		if got, ok := ParseState(in); !ok || got != want {
			t.Errorf("ParseState(%q) = %q,%v; want %q,true", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "yo", "vll", "x", "yesno"} {
		if got, ok := ParseState(in); ok {
			t.Errorf("ParseState(%q) = %q,true; want _,false", in, got)
		}
	}
}

func TestParseClass(t *testing.T) {
	for in, want := range map[string]string{
		"warrior": "warrior", "Krieger": "warrior",
		"pala": "paladin", "PALADIN": "paladin",
		"jaeger": "hunter", "jäger": "hunter",
		"schurke": "rogue", "priester": "priest", "prie": "priest",
		"schamane": "shaman", "magier": "mage",
		"hexenmeister": "warlock", "lock": "warlock", "druide": "druid",
	} {
		if got := ParseClass(in); got != want {
			t.Errorf("ParseClass(%q) = %q; want %q", in, got, want)
		}
	}
	for _, in := range []string{"", "dk", "demonhunter", "xyz"} {
		if got := ParseClass(in); got != "" {
			t.Errorf("ParseClass(%q) = %q; want \"\"", in, got)
		}
	}
}

func TestValidClass(t *testing.T) {
	for _, c := range Classes {
		if !ValidClass(c) {
			t.Errorf("ValidClass(%q) = false; kanonischer Name muss valide sein", c)
		}
	}
	if len(Classes) != 9 {
		t.Errorf("len(Classes) = %d; want 9 (Classic-Set)", len(Classes))
	}
	for _, in := range []string{"pala", "Krieger", "", "dk"} {
		if ValidClass(in) {
			t.Errorf("ValidClass(%q) = true; nur kanonisch lowercase erlaubt", in)
		}
	}
}

func TestFormatEvent(t *testing.T) {
	e := &store.Event{
		ID: 7, Title: "MC-Run", StartTS: time.Date(2027, 1, 5, 20, 0, 0, 0, time.Local).Unix(),
		DurationMin: 120, State: "open", MaxAttendees: 40, SoftresID: "abc123",
	}
	rsvps := []store.RSVP{
		{Name: "Tanky", State: "yes", Role: "tank", Class: "warrior"},
		{Name: "Healy", State: "yes", Status: "pending", Role: "heal"},
		{Name: "Lateguy", State: "yes", Status: "standby", Role: "dps", Note: "afk 21"},
		{Name: "Unsure", State: "maybe", Class: "mage"},
		{Name: "Nope", State: "no"},
		{Name: "Banned", State: "yes", Status: "denied"},
	}
	out := FormatEvent("de", e, rsvps)

	for _, want := range []string{
		"#7 MC-Run", "05.01.2027 20:00", "120 min", "[Limit 40]",
		"https://softres.it/raid/abc123",
		"✅: Tanky [tank/warrior]",
		"⏳: Lateguy [dps] (afk 21)",
		"🕐: Healy [heal]",
		"❔: Unsure [mage]",
		"❌: Nope",
		"⛔: Banned",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("FormatEvent fehlt %q\n---\n%s", want, out)
		}
	}
	// denied unterdrueckt den yes-Status komplett
	if strings.Contains(out, "✅: Tanky [tank/warrior], Banned") {
		t.Error("denied-RSVP darf nicht unter ✅ landen")
	}

	e2 := &store.Event{ID: 1, Title: "X", State: "cancelled"}
	out2 := FormatEvent("de", e2, nil)
	if !strings.Contains(out2, "[cancelled]") || strings.Contains(out2, "✅") {
		t.Errorf("cancelled-Event ohne RSVPs falsch formatiert:\n%s", out2)
	}
}

func TestBBStrip(t *testing.T) {
	cases := map[string]string{
		"[b]Fett[/b] Raid":          "Fett Raid",
		"[url=https://x]KLICK[/url]": "KLICK",
		"[color=#ff0]gelb[/color]":   "gelb",
		"[img]pic.png[/img]":         "pic.png",
		"[Gruppe A] trifft sich":     "[Gruppe A] trifft sich",
		"Wuerfel [1d6]":              "Wuerfel [1d6]",
		"[b]unclosed":                "unclosed",
		"plain text":                 "plain text",
		"[b][i]nested[/i][/b]":       "nested",
	}
	for in, want := range cases {
		if got := BBStrip(in); got != want {
			t.Errorf("BBStrip(%q) = %q, want %q", in, got, want)
		}
	}
}
