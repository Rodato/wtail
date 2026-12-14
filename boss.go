package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/rivo/tview"
)

// Boss is the full-screen fake `tail -f` shown with ctrl-b / f12.
type Boss struct {
	app  *tview.Application
	view *tview.TextView

	mu   sync.Mutex
	stop chan struct{}
	seed bool
}

func NewBoss(app *tview.Application) *Boss {
	v := tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetMaxLines(600)
	return &Boss{app: app, view: v}
}

func (b *Boss) Start() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop != nil {
		return
	}
	if !b.seed {
		b.seed = true
		// Backfill so the newest seeded line is "now" and live lines follow without a gap.
		gaps := make([]time.Duration, 120)
		var total time.Duration
		for i := range gaps {
			gaps[i] = time.Duration(200+rand.IntN(700)) * time.Millisecond
			total += gaps[i]
		}
		var sb strings.Builder
		t := time.Now().Add(-total)
		for _, g := range gaps {
			t = t.Add(g)
			sb.WriteString(fakeLine(t) + "\n")
		}
		b.view.SetText(sb.String())
	}
	b.view.ScrollToEnd()
	stop := make(chan struct{})
	b.stop = stop
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(120+rand.IntN(1100)) * time.Millisecond):
			}
			burst := 1 + rand.IntN(3)
			b.app.QueueUpdateDraw(func() {
				for range burst {
					fmt.Fprintln(b.view, fakeLine(time.Now()))
				}
				b.view.ScrollToEnd()
			})
		}
	}()
}

func (b *Boss) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stop != nil {
		close(b.stop)
		b.stop = nil
	}
}

var (
	services = []string{"scheduler", "ingest", "api-gw", "etl", "auth", "billing-sync", "indexer", "cache", "export", "notifier"}
	routes   = []string{"orders", "invoices", "customers/search", "reports/daily", "health", "metrics", "auth/refresh", "jobs", "exports"}
	tables   = []string{"fact_orders", "dim_customer", "stg_events", "fact_payments", "dim_product", "agg_daily_kpis"}
)

func fakeLine(t time.Time) string {
	r := rand.IntN(100)
	level := "INFO "
	color := "[#6c6c6c]"
	switch {
	case r < 2:
		level, color = "ERROR", "[#d78787]"
	case r < 9:
		level, color = "WARN ", "[#d7af5f]"
	case r < 25:
		level = "DEBUG"
	}
	svc := services[rand.IntN(len(services))]
	var msg string
	switch level {
	case "ERROR":
		msg = pick(
			fmt.Sprintf("upstream timeout after %dms route=/api/v2/%s retry=scheduled", 3000+rand.IntN(4000), routes[rand.IntN(len(routes))]),
			fmt.Sprintf("job=%s-%d failed: context deadline exceeded (attempt %d/5)", svc, rand.IntN(40), 1+rand.IntN(4)),
		)
	case "WARN ":
		msg = pick(
			fmt.Sprintf("slow query table=%s duration=%dms rows=%d", tables[rand.IntN(len(tables))], 800+rand.IntN(3000), rand.IntN(90000)),
			fmt.Sprintf("retrying request attempt=%d backoff=%dms", 1+rand.IntN(3), 100*(1+rand.IntN(16))),
			fmt.Sprintf("connection pool near limit size=%d idle=%d waiting=%d", 32, rand.IntN(3), 1+rand.IntN(9)),
		)
	default:
		msg = pick(
			fmt.Sprintf("job=%s-%d status=ok duration=%dms rows=%d", svc, rand.IntN(40), 40+rand.IntN(900), rand.IntN(60000)),
			fmt.Sprintf("GET /api/v2/%s 200 %dms", routes[rand.IntN(len(routes))], 3+rand.IntN(180)),
			fmt.Sprintf("POST /api/v2/%s 201 %dms", routes[rand.IntN(len(routes))], 8+rand.IntN(240)),
			fmt.Sprintf("flushed %d records to s3://dw-raw/%s/part-%05d.parquet", 500+rand.IntN(20000), tables[rand.IntN(len(tables))], rand.IntN(99999)),
			fmt.Sprintf("cache hit_ratio=%.2f keys=%d evictions=%d", 0.80+rand.Float64()*0.19, 10000+rand.IntN(90000), rand.IntN(400)),
			fmt.Sprintf("checkpoint committed offset=%d partition=%d", 1_000_000+rand.IntN(9_000_000), rand.IntN(12)),
			fmt.Sprintf("gc pause=%dµs heap=%dMB goroutines=%d", 80+rand.IntN(900), 120+rand.IntN(400), 40+rand.IntN(300)),
			fmt.Sprintf("merged %d rows into %s (%d updated, %d inserted)", 100+rand.IntN(9000), tables[rand.IntN(len(tables))], rand.IntN(900), rand.IntN(4000)),
		)
	}
	return fmt.Sprintf("[#4e4e4e]%s[-] %s%s[-] [#87afaf]%s[-] %s",
		t.UTC().Format("2006-01-02T15:04:05.000Z"), color, level, tview.Escape("["+svc+"]"), tview.Escape(msg))
}

func pick(opts ...string) string { return opts[rand.IntN(len(opts))] }
