// suite — TS6 Server Community Suite (Kalender + Community-Module).
//
// Eigenstaendiger Service auf reiner ServerQuery-Basis (SSH).
// Kein Server-/Client-Plugin, keine Client-Modifikation.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/lordaeron-priv/TS6Server-Suite/internal/audit"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/automod"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/bot"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/config"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/hooks"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/licwatch"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/onboard"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/query"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/remind"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/session"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/store"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/syncui"
	"github.com/lordaeron-priv/TS6Server-Suite/internal/web"
)

func main() {
	cfgPath := flag.String("config", "suite.yaml", "Pfad zur suite.yaml")
	dbg := flag.Bool("debug", false, "Debug-Logging (inkl. Query-Rohzeilen)")
	flag.Parse()

	lvl := slog.LevelInfo
	if *dbg {
		lvl = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr,
		&slog.HandlerOptions{Level: lvl}))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		log.Error("db", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	// Verdrahtung
	rc := config.NewRuntime(cfg)
	sess := session.New(rc, log)
	sy := syncui.New(rc, st, sess, log)
	b := bot.New(rc, st, sess, log)

	// Audit-Modul: append-only Event-Log (server/channel-Notifies
	// + Suite-interne Grants) → /audit-Seite (adminOnly).
	var au *audit.Service
	if cfg.Features.Audit {
		au = audit.New(rc, st, log, sess.ConnectedAt, sess)
	}

	// Onboard-Modul: Welcome-PM beim Join + !agree → Member-Gate.
	var ob *onboard.Service
	if cfg.Features.Onboard {
		ob = onboard.New(rc, st, sess, log)
		ob.Audit = au // nil wenn audit aus — auditLog ist nil-safe
	}

	// Automod-Modul: Raid-Detektor (schlafende Versicherung) +
	// Moderations-Werkzeug (!mute/!unmute/!muted, /automod).
	var am *automod.Service
	if cfg.Features.AutoMod {
		am = automod.New(rc, st, sess, log, sess.ConnectedAt)
		am.Audit = au // nil-safe: audit aus = kein Log
		am.Links = b  // Admin-Einmal-Links in Alarm-PMs
	}
	// CmdHook-Kette: onboard faengt zuerst, dann audit (!audit),
	// dann automod (!mute/!unmute/!muted). Muss auch ohne onboard
	// greifen — sonst ist !audit bei audit-only-Konfiguration tot.
	if ob != nil || au != nil || am != nil {
		b.CmdHook = func(clid, cldbid, nick string, sgs []string,
			cmd string, args []string, replyFn func(string)) bool {
			if ob != nil && ob.CmdHook(clid, cldbid, nick, sgs,
				cmd, args, replyFn) {
				return true
			}
			if au != nil && au.CmdHook(clid, cldbid, nick, sgs,
				cmd, args, replyFn) {
				return true
			}
			if am != nil {
				return am.CmdHook(clid, cldbid, nick, sgs, cmd,
					args, replyFn)
			}
			return false
		}
	}

	sess.NotifyFunc = func(name string, props map[string]string) {
		switch name {
		case "notifytextmessage":
			if am != nil {
				am.OnText(props) // Flood-/Wort-Zaehler (vor Command-Parse)
			}
			b.HandleTextMessage(props)
		case "notifycliententerview":
			if ob != nil {
				ob.OnEnter(props)
			}
			if au != nil {
				au.OnEnter(props)
			}
			if am != nil {
				am.OnEnter(props) // Raid-Zaehler
			}
			b.OnEnterHome(props) // Home-Channel-Hinweis (intern rate-limitiert)
		case "notifyclientleftview":
			if au != nil {
				au.OnLeave(props)
			}
		case "notifyclientmoved":
			// Channel-Wechsel INS Home = gleicher Hint-Trigger wie
			// Server-Join (ctid-Match; moved liefert kein ctype —
			// Self-Filter + Rate-Limit decken den Rest).
			b.OnEnterHome(props)
			// Eigene Moves des Query-Clients (Home-Channel,
			// PostToChannel) sind Log-Rauschen — filtern.
			if au != nil && props["clid"] != sess.SelfClid() {
				au.OnMoved(props)
			}
		case "notifyserveredited":
			if au != nil {
				au.OnServerEdit(props)
			}
		default:
			if au != nil {
				au.OnChannel(name, props)
			}
		}
	}
	trigger := sy.RequestRender
	b.OnChange = trigger
	sess.ConnectedFunc = func() {
		trigger()
		if au != nil {
			au.Seed() // Identitaets-Cache (Burst lief vor cur.Store)
		}
	}

	webSrv, err := web.New(rc, st, b, log)
	if err != nil {
		log.Error("web", "err", err)
		os.Exit(1)
	}
	webSrv.OnChange = trigger
	webSrv.OnEventEdit = sy.UpdateTempChannel
	if ob != nil {
		webSrv.Community = ob // /community-Admin-Seite
	}
	if am != nil {
		webSrv.AutoMod = am // /automod-Moderations-Seite
	}
	webSrv.QueryInfo = func() web.QueryStatus {
		st := web.QueryStatus{Connected: sess.IsOpen(),
			Since:   sess.ConnectedAt(),
			HomeCid: sess.HomeCid(), CalCid: sess.CalCid()}
		if r := sess.Exec((&query.Command{Name: "clientlist"}).
			F("-uid")); r.OK {
			for _, row := range r.Rows {
				if row["client_type"] != "1" {
					st.Online++
				}
			}
		}
		return st
	}

	// Webhooks-Modul: GitHub-Push-Endpoints (+ RSS-Poller) →
	// Channel-Posts. GitHub-Feeds brauchen den Web-Listener.
	var hk *hooks.Service
	if cfg.Features.Webhooks {
		hk = hooks.New(rc, st, sess, log)
		webSrv.Extra = append(webSrv.Extra, web.ExtraRoute{
			Pattern: "POST /hooks/{name}", Handler: hk.Handle})
		hasGH := false
		for _, f := range cfg.Webhooks.Feeds {
			if f.Type == "github" {
				hasGH = true
			}
		}
		if hasGH && cfg.Web.Listen == "" {
			log.Warn("webhooks: github-feeds ohne web.listen " +
				"nicht erreichbar")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	go sess.Run(ctx)
	if hk != nil {
		go hk.Run(ctx)
	}
	if cfg.Web.Listen != "" {
		go func() {
			if err := webSrv.Run(); err != nil {
				log.Error("web", "err", err)
			}
		}()
	}
	rem := remind.New(rc, st, sess, sy, log)
	rem.Links = b // personalisierte One-Click-Links in Reminder-PMs
	go rem.Run()
	if am != nil {
		go am.Run(ctx) // Auto-Unmute-Ticker
	}

	// License/upstream watchdog: warns before the beta license expires
	// and when new TS6 server releases appear (daily; status in /admin).
	lw := licwatch.New(rc, log)
	webSrv.LicStatus = lw.Status
	go lw.Run(ctx, sess)

	log.Info("suite laeuft", "db", cfg.DBPath)
	<-ctx.Done()
	log.Info("shutdown")
	rem.Stop()
}
