// probe — einmaliger Query-Testlauf (Channel anlegen etc.).
// Nur fuer Live-Tests, nicht Teil des Produkts.
package main

import (
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
)

func main() {
	cfgPath := flag.String("config", "suite.yaml", "config")
	chName := flag.String("mkchannel", "", "Channel anlegen (Name)")
	flag.Parse()
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Println("config:", err)
		os.Exit(1)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr,
		&slog.HandlerOptions{Level: slog.LevelWarn}))
	cl := query.New(cfg.Query.Host, cfg.Query.Port, cfg.Query.User,
		cfg.Query.Password, cfg.Query.HostKeySHA256,
		cfg.Query.ThrottleMs, log)
	if err := cl.Connect(); err != nil {
		fmt.Println("connect:", err)
		os.Exit(1)
	}
	defer cl.Close()
	if r := cl.Exec((&query.Command{Name: "use"}).P("sid",
		fmt.Sprint(cfg.Query.Sid))); !r.OK {
		fmt.Println("use:", r.Message)
		os.Exit(1)
	}
	cl.Exec((&query.Command{Name: "clientupdate"}).
		P("client_nickname", "TS6Probe"))

	if *chName != "" {
		r := cl.Exec((&query.Command{Name: "channelcreate"}).
			P("channel_name", *chName).
			P("channel_flag_permanent", "1").
			P("channel_topic", "GitHub/RSS Feed — powered by TS6Suite"))
		fmt.Printf("channelcreate %q: ok=%v code=%d msg=%s rows=%v\n",
			*chName, r.OK, r.Code, r.Message, r.Rows)
	}
}
