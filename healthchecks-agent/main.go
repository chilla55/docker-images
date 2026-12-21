package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

var version = "dev"

func main() {
	path := flag.String("config", "/etc/healthchecks-agent/config.json", "JSON configuration")
	validate := flag.Bool("check-config", false, "validate configuration and exit (does not contact targets)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	c, e := loadConfig(*path)
	if e != nil {
		log.Fatal(e)
	}
	if *validate {
		fmt.Printf("Configuration valid (%s, %d checks)\n", c.Mode, len(c.Checks))
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e = run(ctx, c); e != nil {
		log.Fatal(e)
	}
}
func run(ctx context.Context, c Config) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := newMetrics(c)
	if e := m.writeTextfile(); e != nil {
		return fmt.Errorf("initial metrics textfile: %w", e)
	}
	client, e := newHTTPClient("")
	if e != nil {
		return e
	}
	defer client.CloseIdleConnections()
	var srv *http.Server
	serverErr := make(chan error, 1)
	if c.MetricsListen != "" {
		listener, e := net.Listen("tcp", c.MetricsListen)
		if e != nil {
			return e
		}
		mux := http.NewServeMux()
		mux.HandleFunc("GET /metrics", m.serve)
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
		srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32 << 10}
		go func() {
			if e := srv.Serve(listener); e != nil && !errors.Is(e, http.ErrServerClosed) {
				serverErr <- e
			}
		}()
	}
	var wg sync.WaitGroup
	for _, check := range c.Checks {
		wg.Add(1)
		go func(c Check) { defer wg.Done(); worker(ctx, c, m, client) }(check)
	}
	log.Printf("healthchecks agent %s started (%s, %d checks)", version, c.Mode, len(c.Checks))
	var err error
	select {
	case <-ctx.Done():
	case err = <-serverErr:
	}
	cancel()
	if srv != nil {
		shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(shutdown)
		done()
		_ = srv.Close()
	}
	wg.Wait()
	return err
}
func worker(ctx context.Context, c Check, m *metrics, client *http.Client) {
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()
	previousFailures := -1
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		pctx, cancel := context.WithTimeout(ctx, c.timeout)
		err := probe(pctx, c)
		cancel()
		if ctx.Err() != nil {
			return
		}
		s := m.observe(c.Name, err, time.Since(started))
		if s.Failures == 0 && previousFailures != 0 {
			log.Printf("check %s: healthy", c.Name)
		}
		if s.Failures == 1 || s.Failures == c.FailureThreshold {
			if err != nil {
				log.Printf("check %s: failed (%d consecutive): %s", c.Name, s.Failures, err)
			}
		}
		previousFailures = s.Failures
		// During the transient-failure window, don't send a misleading success.
		if c.PingURLFile != "" && (s.OK || s.Failures >= c.FailureThreshold) {
			rctx, cancel := context.WithTimeout(ctx, c.timeout)
			e := sendPing(rctx, client, c, !s.OK)
			cancel()
			if ctx.Err() != nil {
				return
			}
			m.report(c.Name, e)
			if e != nil {
				log.Printf("check %s: %s", c.Name, e)
			}
		}
		if e := m.writeTextfile(); e != nil {
			log.Printf("check %s: cannot publish metrics textfile", c.Name)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
