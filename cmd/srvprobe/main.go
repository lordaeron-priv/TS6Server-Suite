// srvprobe: one-off serverinfo probe (diagnostics, not shipped).
package main

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
)

func main() {
	cfg, err := config.Load("suite.yaml")
	if err != nil {
		fmt.Println("config:", err)
		os.Exit(1)
	}
	q := query.New(cfg.Query.Host, cfg.Query.Port, cfg.Query.User,
		cfg.Query.Password, cfg.Query.HostKeySHA256, 100,
		slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err := q.Connect(); err != nil {
		fmt.Println("connect:", err)
		os.Exit(1)
	}
	defer q.Close()
	if cfg.Query.Sid > 0 {
		if r := q.Exec(query.Raw(fmt.Sprintf("use sid=%d", cfg.Query.Sid))); !r.OK {
			fmt.Println("use:", r.Message)
			os.Exit(1)
		}
	}
	r := q.Exec(query.Raw("serverinfo"))
	if !r.OK {
		fmt.Println("serverinfo:", r.Message)
		os.Exit(1)
	}
	want := []string{"virtualserver_password", "virtualserver_has_password",
		"virtualserver_maxclients", "virtualserver_clientsonline",
		"virtualserver_antiflood_points_tick_reduce",
		"virtualserver_antiflood_points_needed_command_block",
		"virtualserver_antiflood_points_needed_ip_block",
		"virtualserver_antiflood_points_needed_plugin_block"}
	for _, row := range r.Rows {
		for _, k := range want {
			if v, ok := row[k]; ok {
				fmt.Printf("%s = %s\n", k, v)
			}
		}
	}
	// also dump any key containing password/antiflood we missed
	for _, row := range r.Rows {
		for k, v := range row {
			if strings.Contains(k, "password") || strings.Contains(k, "antiflood") {
				fmt.Printf("raw: %s = %s\n", k, v)
			}
		}
	}
	// Servergruppen: id, name, talk_power (Muted-Gruppe suchen)
	fmt.Println("--- servergrouplist ---")
	if r := q.Exec(query.Raw("servergrouplist")); r.OK {
		for _, row := range r.Rows {
			fmt.Printf("sgid=%s name=%s type=%s\n",
				row["sgid"], row["name"], row["type"])
		}
	}
	// Guest-Gruppe (sgid 5): talk_power + mute-relevante Perms
	fmt.Println("--- perms guest (sgid 5) ---")
	if r := q.Exec(query.Raw(
		"servergrouppermlist sgid=5 -permsid")); r.OK {
		for _, row := range r.Rows {
			if strings.Contains(row["permsid"], "talk_power") ||
				strings.Contains(row["permsid"], "mute") ||
				strings.Contains(row["permsid"], "poke") {
				fmt.Printf("  %s = %s\n",
					row["permsid"], row["permvalue"])
			}
		}
	} else {
		fmt.Println("  err:", r.Message)
	}
	// Channels: needed_talk_power via channelinfo (erster Channel)
	fmt.Println("--- channelinfo needed_talk_power ---")
	if r := q.Exec(query.Raw("channellist")); r.OK {
		for _, row := range r.Rows {
			fmt.Printf("cid=%s name=%s\n",
				row["cid"], row["channel_name"])
		}
	}
	if r := q.Exec(query.Raw("channelinfo cid=24")); r.OK &&
		len(r.Rows) > 0 {
		for k, v := range r.Rows[0] {
			if strings.Contains(k, "talk_power") ||
				strings.Contains(k, "needed") {
				fmt.Printf("  c24 %s = %s\n", k, v)
			}
		}
	}
	// Muted-Gruppe anlegen (einmalig) + talk_power=-1 —
	// existiert schon eine Gruppe namens "Muted", nur melden
	// (kein zweites Anlegen bei Re-Run).
	fmt.Println("--- create Muted ---")
	exists := false
	if gl := q.Exec(query.Raw("servergrouplist")); gl.OK {
		for _, row := range gl.Rows {
			if strings.EqualFold(row["name"], "muted") {
				fmt.Println("  exists: sgid=" + row["sgid"])
				exists = true
			}
		}
	}
	if exists {
		return
	}
	r = q.Exec(query.Raw("servergroupadd name=Muted type=0"))
	if r.OK && len(r.Rows) > 0 {
		fmt.Println("  sgid:", r.Rows[0]["sgid"])
		sgid := r.Rows[0]["sgid"]
		p := q.Exec(query.Raw(
			"servergroupaddperm sgid=" + sgid +
				" permsid=i_client_talk_power permvalue=-1 permnegated=0 permskip=0"))
		fmt.Println("  talk_power perm:", p.OK, p.Message)
	} else {
		fmt.Println("  err:", r.Message)
	}
}
