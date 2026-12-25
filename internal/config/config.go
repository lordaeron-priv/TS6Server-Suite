// Package config laedt und validiert die Service-Konfiguration.
package config

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config = komplette Service-Konfiguration (config.yaml).
type Config struct {
	Query struct {
		Host     string `yaml:"host"`
		Port     int    `yaml:"port"`     // SSH-Query (10022)
		User     string `yaml:"user"`     // z.B. serveradmin
		Password string `yaml:"password"` // Query-Passwort
		Sid      int    `yaml:"sid"`      // virtueller Server
		// SHA256-Fingerprint des Host-Keys ("SHA256:...") — leer = einmalig
		// annehmen und im Log ausgeben (TOFU: danach pinnen!)
		HostKeySHA256 string `yaml:"hostkey_sha256"`
		// Mindestabstand zwischen Query-Kommandos (Anti-Flood), ms
		ThrottleMs int `yaml:"throttle_ms"`
	} `yaml:"query"`

	Bot struct {
		Name     string `yaml:"name"`      // sichtbarer Name des Query-Clients
		Lang     string `yaml:"lang"`      // Default-Sprache de/en
		TokenMin int    `yaml:"token_min"` // Login-Token-TTL (Minuten)
	} `yaml:"bot"`

	Calendar struct {
		ChannelName string `yaml:"channel_name"` // Anzeige-Channel, "" = keiner
		ChannelDesc string `yaml:"channel_desc"` // Topic-Zeile
		// Admin-Rechte (Vollzugriff): cldbids ODER Servergruppen ("sg:N")
		Admins []string `yaml:"admins"`
		// Planer-Rechte (Events anlegen/eigene verwalten): selbes Format
		Planners []string `yaml:"planners"`
	} `yaml:"calendar"`

	Web struct {
		Listen     string `yaml:"listen"`      // z.B. ":8090"
		AdminToken string `yaml:"admin_token"` // Login-Token fuer Admin-Funktionen
		PublicURL  string `yaml:"public_url"`  // externe URL fuer Banner-Links
		// Pfad zum Stylesheet unter /static (alternatives Theme
		// moeglich, z.B. "/static/style-smf.css")
		ThemeCSS string `yaml:"theme_css"`
		// Farb-Variante: wow|horde|alliance|fel|wotlk|legion|pandaria|
		// diablo|xmas (WoW-DK/pbWoW-Vorbild: Fraktions-/Addon-Paletten)
		Theme string `yaml:"theme"`
		// Optionales Header-Artwork (Pfad unter /static, z.B.
		// "/static/banner.jpg") — leer = Default je Theme
		Banner string `yaml:"banner"`
		// Optionales Logo neben dem Titel ("/static/logo.png")
		Logo string `yaml:"logo"`

		// intern: aus themeAssets-Defaults uebernommen (Cookie-Themes
		// duerfen sie tauschen; explizit gesetzte bleiben)
		bannerDefault bool `yaml:"-"`
		logoDefault   bool `yaml:"-"`
	} `yaml:"web"`

	Remind struct {
		DefaultMin int `yaml:"default_min"` // Erinnerung vor Start (Minuten)
		TickSec    int `yaml:"tick_sec"`    // Check-Intervall
	} `yaml:"remind"`

	DBPath string `yaml:"db_path"` // SQLite-Datei
}

// themeAssets bildet web.theme auf {Banner, Logo} ab
// (pbWoW3-Childstyle-Artwork unter internal/web/static, GPL).
var themeAssets = map[string][2]string{
	"wow":      {"/static/bg-wow.jpg", "/static/logo-wow.gif"},
	"horde":    {"/static/bg-horde.jpg", "/static/logo-horde.png"},
	"alliance": {"/static/bg-alliance.jpg", "/static/logo-alliance.png"},
	"fel":      {"/static/bg-fel.jpg", "/static/logo-fel.png"},
	"wotlk":    {"/static/bg-wotlk.jpg", "/static/logo-wotlk.png"},
	"legion":   {"/static/bg-legion.jpg", "/static/logo-legion.png"},
	"pandaria": {"/static/bg-pandaria.jpg", "/static/logo-pandaria.png"},
	"diablo":   {"/static/bg-diablo.jpg", "/static/logo-diablo.png"},
	"xmas":     {"/static/bg-xmas.jpg", "/static/logo-xmas.png"},
}

// ThemeNames = alle bekannten Themes (fuer den UI-Umschalter).
func ThemeNames() []string {
	out := make([]string, 0, len(themeAssets))
	for k := range themeAssets {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ValidTheme = Theme mit eigenem Artwork vorhanden.
func ValidTheme(name string) bool {
	_, ok := themeAssets[name]
	return ok
}

// ThemeLook = {Banner, Logo} fuer ein Theme — explizit in config.yaml
// gesetzte Werte schlagen die Theme-Defaults; sonst Theme-Default.
func (c *Config) ThemeLook(theme string) (banner, logo string) {
	if theme == c.Web.Theme {
		return c.Web.Banner, c.Web.Logo
	}
	if a, ok := themeAssets[theme]; ok {
		banner, logo = a[0], a[1]
	}
	if !c.Web.bannerDefault {
		banner = c.Web.Banner
	}
	if !c.Web.logoDefault {
		logo = c.Web.Logo
	}
	return banner, logo
}

// Load liest + validiert eine config.yaml.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("config.yaml: %w", err)
	}
	// Defaults
	if c.Query.Port == 0 {
		c.Query.Port = 10022
	}
	if c.Query.ThrottleMs <= 0 {
		c.Query.ThrottleMs = 120 // konservativ vs. Anti-Flood
	}
	if c.Bot.Name == "" {
		c.Bot.Name = "RaidKalender"
	}
	if c.Bot.Lang == "" {
		c.Bot.Lang = "de"
	}
	if c.Bot.TokenMin <= 0 {
		c.Bot.TokenMin = 60
	}
	if c.Remind.DefaultMin <= 0 {
		c.Remind.DefaultMin = 15
	}
	if c.Remind.TickSec <= 0 {
		c.Remind.TickSec = 30
	}
	if c.DBPath == "" {
		c.DBPath = "raidcal.db"
	}
	if c.Web.ThemeCSS == "" {
		c.Web.ThemeCSS = "/static/style.css"
	}
	switch c.Web.Theme {
	case "horde", "alliance", "fel", "wotlk", "legion", "pandaria",
		"diablo", "xmas":
	default:
		c.Web.Theme = "wow"
	}
	// Theme-Defaults: echte pbWoW3-Childstyle-Assets (GPL,
	// avatharbe/PBWoW3style) je Theme; unbekannte Themes bekommen
	// das prozedurale SVG-Banner.
	if c.Web.Banner == "" {
		if a, ok := themeAssets[c.Web.Theme]; ok {
			c.Web.Banner = a[0]
			c.Web.bannerDefault = true
			if c.Web.Logo == "" {
				c.Web.Logo = a[1]
				c.Web.logoDefault = true
			}
		} else {
			c.Web.Banner = "/static/banner-" + c.Web.Theme + ".svg"
			c.Web.bannerDefault = true
		}
	}
	if c.Web.Banner == "none" {
		c.Web.Banner = ""
	}
	// Pflichtfelder
	var miss []string
	if c.Query.Host == "" {
		miss = append(miss, "query.host")
	}
	if c.Query.User == "" {
		miss = append(miss, "query.user")
	}
	if c.Query.Password == "" {
		miss = append(miss, "query.password")
	}
	if c.Query.Sid == 0 {
		miss = append(miss, "query.sid")
	}
	if len(miss) > 0 {
		return nil, fmt.Errorf("config.yaml: Pflichtfelder fehlen: %s",
			strings.Join(miss, ", "))
	}
	return &c, nil
}

// SettingKeys = per Admin-Center (DB-Overlay) ueberschreibbare Keys.
// Nicht dabei: query.* (Reconnect-Risiko), web.listen (Bind),
// web.admin_token (nur per Regenerate-Route).
var SettingKeys = []string{
	"web.theme", "web.theme_css", "web.banner", "web.logo",
	"web.public_url", "bot.lang", "bot.token_min", "calendar.channel_name",
	"calendar.channel_desc", "calendar.admins", "calendar.planners",
	"remind.default_min",
}

// ApplySetting setzt einen effektiven Wert live in der Config
// (Caller loest DB-Overlay vs. yaml-Default auf).
func (c *Config) ApplySetting(key, val string) {
	switch key {
	case "web.theme":
		if ValidTheme(val) {
			c.Web.Theme = val
			// Asset-Defaults ans neue Theme anpassen
			if a, ok := themeAssets[val]; ok {
				if c.Web.bannerDefault {
					c.Web.Banner = a[0]
				}
				if c.Web.logoDefault {
					c.Web.Logo = a[1]
				}
			} else if c.Web.bannerDefault {
				c.Web.Banner = "/static/banner-" + val + ".svg"
			}
		}
	case "web.theme_css":
		if val != "" {
			c.Web.ThemeCSS = val
		}
	case "web.banner":
		if val == "" {
			// "" = Theme-Default-Modus wiederherstellen
			c.Web.bannerDefault = true
			if a, ok := themeAssets[c.Web.Theme]; ok {
				c.Web.Banner = a[0]
			} else {
				c.Web.Banner = "/static/banner-" + c.Web.Theme + ".svg"
			}
		} else {
			c.Web.Banner = val
			c.Web.bannerDefault = false
			if val == "none" {
				c.Web.Banner = ""
			}
		}
	case "web.logo":
		if val == "" {
			c.Web.logoDefault = true
			if a, ok := themeAssets[c.Web.Theme]; ok {
				c.Web.Logo = a[1]
			} else {
				c.Web.Logo = ""
			}
		} else {
			c.Web.Logo = val
			c.Web.logoDefault = false
		}
	case "web.public_url":
		c.Web.PublicURL = val
	case "bot.lang":
		if val == "de" || val == "en" {
			c.Bot.Lang = val
		}
	case "bot.token_min":
		if n, err := strconv.Atoi(val); err == nil && n > 0 && n <= 10080 {
			c.Bot.TokenMin = n
		}
	case "calendar.channel_name":
		c.Calendar.ChannelName = val
	case "calendar.channel_desc":
		c.Calendar.ChannelDesc = val
	case "calendar.admins":
		c.Calendar.Admins = splitList(val)
	case "calendar.planners":
		c.Calendar.Planners = splitList(val)
	case "remind.default_min":
		if n, err := strconv.Atoi(val); err == nil && n > 0 && n <= 10080 {
			c.Remind.DefaultMin = n
		}
	case "web.admin_token":
		c.Web.AdminToken = val
	}
}

// Value = aktueller Wert eines Setting-Keys (fuer Admin-Formular
// + yaml-Snapshot-Anzeige). Listen kommasepariert.
func (c Config) Value(key string) string {
	switch key {
	case "web.theme":
		return c.Web.Theme
	case "web.theme_css":
		return c.Web.ThemeCSS
	case "web.banner":
		return c.Web.Banner
	case "web.logo":
		return c.Web.Logo
	case "web.public_url":
		return c.Web.PublicURL
	case "bot.lang":
		return c.Bot.Lang
	case "bot.token_min":
		return strconv.Itoa(c.Bot.TokenMin)
	case "calendar.channel_name":
		return c.Calendar.ChannelName
	case "calendar.channel_desc":
		return c.Calendar.ChannelDesc
	case "calendar.admins":
		return strings.Join(c.Calendar.Admins, ",")
	case "calendar.planners":
		return strings.Join(c.Calendar.Planners, ",")
	case "remind.default_min":
		return strconv.Itoa(c.Remind.DefaultMin)
	case "web.admin_token":
		return c.Web.AdminToken
	}
	return ""
}

// splitList: "a, b ,c" → [a b c] (Admins/Planners-Listen).
func splitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// inList: cldbid direkt genannt, Mitglied in einer "sg:N"-Gruppe,
// oder (nur wenn allowStar) "*" = jeder eingeloggte User.
// allowStar=false fuer Admins: "*" dort waere Vollzugriff fuer alle.
func inList(list []string, cldbid string, sgs []string,
	allowStar bool) bool {
	for _, a := range list {
		if a == "*" {
			if allowStar {
				return true
			}
			continue
		}
		if a == cldbid {
			return true
		}
		if strings.HasPrefix(a, "sg:") {
			for _, s := range sgs {
				if s == strings.TrimPrefix(a, "sg:") {
					return true
				}
			}
		}
	}
	return false
}

// IsAdmin = Vollzugriff (Hoster). Kein "*" hier —
// das waere Volladmin fuer jeden Eingeloggten.
func (c *Config) IsAdmin(cldbid string, clientSgs []string) bool {
	return inList(c.Calendar.Admins, cldbid, clientSgs, false)
}

// IsPlanner = darf Events anlegen + eigene verwalten
// (Admins implizit eingeschlossen; "*" offen fuer alle).
func (c *Config) IsPlanner(cldbid string, clientSgs []string) bool {
	return c.IsAdmin(cldbid, clientSgs) ||
		inList(c.Calendar.Planners, cldbid, clientSgs, true)
}
