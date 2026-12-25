// Package i18n = kleine Uebersetzungs-Registry (de Default, en, weitere
// via eingebetteter JSON-Kataloge).
package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed de.json en.json
var catalogs embed.FS

var langs = map[string]map[string]string{}

func init() {
	for _, lang := range []string{"de", "en"} {
		data, err := catalogs.ReadFile(lang + ".json")
		if err != nil {
			panic("i18n: " + err.Error())
		}
		m := map[string]string{}
		if err := json.Unmarshal(data, &m); err != nil {
			panic("i18n " + lang + ": " + err.Error())
		}
		langs[lang] = m
	}
}

// T uebersetzt key in lang (Fallback: de → key selbst).
func T(lang, key string, args ...interface{}) string {
	m, ok := langs[lang]
	if !ok {
		m = langs["de"]
	}
	s, ok := m[key]
	if !ok {
		if s, ok = langs["de"][key]; !ok {
			s = key
		}
	}
	if len(args) > 0 {
		return fmt.Sprintf(s, args...)
	}
	return s
}
