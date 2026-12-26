// Package softres = Minimal-Client fuer die oeffentliche softres.it-API.
// Endpoints (unauthenticated): GET /api/instances (Katalog),
// POST /api/raid (anlegen → id + admin_token), GET /api/raid/{id}
// (Reservierungen). admin_token sichern — er ist die Management-
// Berechtigung des Raids.
package softres

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const Base = "https://softres.it"

// Instance = ein Raid in der softres.it-Edition (aus /api/instances).
type Instance struct {
	ID      int    `json:"id"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	Slots   int    `json:"slots"`
	Edition string `json:"edition"`
}

// RaidInfo = der oeffentlich lesbare Teil eines Raids.
// Reserves als RawMessage: nur die Anzahl wird genutzt, das Item-Schema
// ist intern und kann sich aendern.
type RaidInfo struct {
	ID       string            `json:"id"`
	Locked   bool              `json:"locked"`
	Reserves []json.RawMessage `json:"reserves"`
}

// CreateOpts = Pflichtfelder des Create-Endpoints.
type CreateOpts struct {
	Name         string
	Edition      string // z.B. "wotlk", "tbc", "classic"
	InstanceIDs  []int
	Faction      string // "alliance" | "horde" (Pflicht — kein "both")
	ReserveLimit int    // SRs pro Charakter (1..10)
	Notes        bool
}

type Client struct {
	hc *http.Client
}

func New() *Client {
	return &Client{hc: &http.Client{Timeout: 8 * time.Second}}
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9]{8}$`)

var urlIDRe = regexp.MustCompile(`(?:^|/)raid/([A-Za-z0-9]{8})(?:[/?#]|$)`)

// ParseID nimmt eine softres.it-URL oder eine rohe Raid-ID und
// liefert die 8-stellige ID ("" wenn nichts passt).
func ParseID(s string) string {
	s = strings.TrimSpace(s)
	if idRe.MatchString(s) {
		return s
	}
	if m := urlIDRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// URL zur Raid-Seite (fuer Event-Links).
func URL(id string) string { return Base + "/raid/" + id }

// Instances laedt den oeffentlichen Instanz-Katalog (slug → Instance).
func (c *Client) Instances(ctx context.Context) ([]Instance, error) {
	req, err := http.NewRequestWithContext(ctx, "GET",
		Base+"/api/instances", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	var m map[string]Instance
	if err := c.do(req, &m); err != nil {
		return nil, err
	}
	out := make([]Instance, 0, len(m))
	for _, in := range m {
		if in.ID > 0 {
			out = append(out, in)
		}
	}
	return out, nil
}

// RaidInfo liest einen Raid (Reservierungen inklusive).
func (c *Client) RaidInfo(ctx context.Context, id string) (*RaidInfo, error) {
	req, err := http.NewRequestWithContext(ctx, "GET",
		Base+"/api/raid/"+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	var ri RaidInfo
	if err := c.do(req, &ri); err != nil {
		return nil, err
	}
	return &ri, nil
}

// CreateRaid legt ein Softres-Sheet an. Liefert Raid-ID + Admin-Token.
func (c *Client) CreateRaid(ctx context.Context, o CreateOpts) (id, adminToken string, err error) {
	payload := map[string]interface{}{
		"raid_name":          o.Name,
		"edition":            o.Edition,
		"instances":          o.InstanceIDs,
		"faction":            o.Faction,
		"protection":         false, // true wuerde discord_id verlangen
		"limit_characters":   false,
		"reserve_limit":      o.ReserveLimit,
		"item_limit":         0,
		"item_reserve_limit": 0,
		"hide_reserves":      false,
		"notes_enabled":      o.Notes,
		"class_restrictions": true,
		"allow_duplicate":    false,
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, "POST",
		Base+"/api/raid", strings.NewReader(string(body)))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	var resp struct {
		ID         string `json:"id"`
		AdminToken string `json:"admin_token"`
	}
	if err := c.do(req, &resp); err != nil {
		return "", "", err
	}
	if resp.ID == "" {
		return "", "", fmt.Errorf("softres: keine Raid-ID in der Antwort")
	}
	return resp.ID, resp.AdminToken, nil
}

func (c *Client) do(req *http.Request, out interface{}) error {
	res, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		json.NewDecoder(res.Body).Decode(&e)
		if e.Message != "" {
			return fmt.Errorf("softres %d: %s", res.StatusCode, e.Message)
		}
		return fmt.Errorf("softres: HTTP %d", res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}
