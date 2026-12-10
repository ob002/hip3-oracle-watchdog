// Command watchdog polls one HIP-3 dex on Hyperliquid and raises oracle and market-health alerts.
//
//	go run ./cmd/watchdog -dex io            # run forever, serve :9108
//	go run ./cmd/watchdog -dex io -once      # one pass, print findings, exit
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ob002/hip3-oracle-watchdog/internal/alert"
	"github.com/ob002/hip3-oracle-watchdog/internal/hl"
	"github.com/ob002/hip3-oracle-watchdog/internal/server"
	"github.com/ob002/hip3-oracle-watchdog/internal/watch"
)

func main() {
	def := watch.DefaultConfig()
	var (
		dex       = flag.String("dex", "io", "HIP-3 dex to watch (io = Entropy)")
		refsFlag  = flag.String("refs", "auto", `dexes used as price reference: "auto" (all others), "none", or a comma list`)
		interval  = flag.Duration("interval", 20*time.Second, "poll interval for the watched dex")
		refEvery  = flag.Int("ref-every", 6, "refresh reference dexes and dex config every N polls (keeps API weight low)")
		listen    = flag.String("listen", ":9108", "address for /status, /metrics, /healthz; empty disables")
		webhook   = flag.String("webhook", os.Getenv("WATCHDOG_WEBHOOK"), "Slack/Discord webhook URL (or WATCHDOG_WEBHOOK)")
		cooldown  = flag.Duration("cooldown", 15*time.Minute, "minimum time between repeats of the same market+rule alert")
		once      = flag.Bool("once", false, "poll once, print findings, exit (staleness and jumps need two polls)")
		apiURL    = flag.String("api", hl.MainnetURL, "Hyperliquid info endpoint")
		markBps   = flag.Float64("max-oracle-mark-bps", def.MaxOracleMarkBps, "")
		jumpBps   = flag.Float64("max-jump-bps", def.MaxJumpBps, "")
		stale     = flag.Duration("stale-after", def.StaleAfter, "")
		funding   = flag.Float64("max-funding-hourly", def.MaxFundingHourly, "")
		impactBps = flag.Float64("max-impact-spread-bps", def.MaxImpactSpreadBps, "")
		crossBps  = flag.Float64("max-cross-venue-bps", def.MaxCrossVenueBps, "")
		minOI     = flag.Float64("min-oi", def.MinOI, "skip markets with less open interest")
	)
	flag.Parse()

	cfg := watch.Config{MaxOracleMarkBps: *markBps, MaxJumpBps: *jumpBps, StaleAfter: *stale,
		MaxFundingHourly: *funding, MaxImpactSpreadBps: *impactBps, MaxCrossVenueBps: *crossBps, MinOI: *minOI}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := hl.New(*apiURL)
	engine := watch.NewEngine(cfg)
	state := server.NewState()
	notifier := &alert.Notifier{Sinks: []alert.Sink{&alert.Stdout{W: os.Stdout}}, Cooldown: *cooldown}
	if *webhook != "" {
		notifier.Sinks = append(notifier.Sinks, &alert.Webhook{URL: *webhook})
	}

	if *listen != "" && !*once {
		srv := &http.Server{Addr: *listen, Handler: state.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			log.Printf("serving /status /metrics /healthz on %s", *listen)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatal(err)
			}
		}()
		defer srv.Shutdown(context.Background())
	}

	p := &poller{client: client, engine: engine, state: state, notifier: notifier,
		dex: *dex, refsFlag: *refsFlag}

	for n := 0; ; n++ {
		if err := p.poll(ctx, n%*refEvery == 0); err != nil {
			log.Printf("poll error: %v", err)
			state.Update(func(s *server.Snapshot) { s.PollErrors++ })
		}
		if *once {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(*interval):
		}
	}
}

type poller struct {
	client   *hl.Client
	engine   *watch.Engine
	state    *server.State
	notifier *alert.Notifier
	dex      string
	refsFlag string
	refDexes []string
	logged   bool
}

func (p *poller) poll(ctx context.Context, withRefs bool) error {
	now := time.Now().UTC()
	var findings []watch.Finding
	var refs map[string][]float64

	if withRefs {
		dexes, err := p.client.PerpDexs(ctx)
		if err != nil {
			return fmt.Errorf("perpDexs: %w", err)
		}
		found := false
		for _, d := range dexes {
			findings = append(findings, p.engine.CheckDex(now, d)...)
			if d.Name == p.dex {
				found = true
				shared := watch.SharedUpdaters(p.dex, dexes)
				p.state.Update(func(s *server.Snapshot) {
					s.Deployer = d.Deployer
					s.OracleUpdater = ""
					if d.OracleUpdater != nil {
						s.OracleUpdater = *d.OracleUpdater
					}
					s.SharedUpdater = shared
				})
				if !p.logged {
					log.Printf("dex %q (%s) deployer=%s oracleUpdater=%v sharedUpdaterWith=%v",
						d.Name, d.FullName, d.Deployer, deref(d.OracleUpdater), shared)
					p.logged = true
				}
			}
		}
		if !found {
			return fmt.Errorf("dex %q not found in perpDexs", p.dex)
		}
		p.refDexes = pickRefs(p.refsFlag, p.dex, dexes)
		refs = map[string][]float64{}
		for _, rd := range p.refDexes {
			meta, ctxs, err := p.client.MetaAndAssetCtxs(ctx, rd)
			if err != nil {
				log.Printf("ref dex %s: %v", rd, err)
				continue
			}
			ms, err := watch.FromAPI(rd, meta, ctxs)
			if err != nil {
				log.Printf("ref dex %s: %v", rd, err)
				continue
			}
			for _, m := range ms {
				if !m.Delisted && m.Oracle > 0 {
					refs[m.Symbol] = append(refs[m.Symbol], m.Oracle)
				}
			}
		}
	}

	meta, ctxs, err := p.client.MetaAndAssetCtxs(ctx, p.dex)
	if err != nil {
		return err
	}
	markets, err := watch.FromAPI(p.dex, meta, ctxs)
	if err != nil {
		return err
	}
	findings = append(findings, p.engine.Evaluate(now, markets, refs)...)

	views := make([]server.MarketView, len(markets))
	for i, m := range markets {
		age, _ := p.engine.OracleAge(m.Name, now)
		views[i] = server.MarketView{Market: m, OracleMarkBps: watch.Bps(m.Mark, m.Oracle), OracleAgeSeconds: age.Seconds()}
	}
	p.state.Update(func(s *server.Snapshot) {
		s.Dex, s.PolledAt, s.Markets = p.dex, now, views
	})
	p.state.Record(findings)
	if _, errs := p.notifier.Notify(ctx, findings); len(errs) > 0 {
		log.Printf("alert delivery: %v", errs[0])
	}
	return nil
}

func pickRefs(flag, target string, dexes []hl.PerpDex) []string {
	switch flag {
	case "none", "":
		return nil
	case "auto":
		var out []string
		for _, d := range dexes {
			if d.Name != target {
				out = append(out, d.Name)
			}
		}
		return out
	}
	var out []string
	for _, s := range strings.Split(flag, ",") {
		if s = strings.TrimSpace(s); s != "" && s != target {
			out = append(out, s)
		}
	}
	return out
}

func deref(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}
