package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Read ping URLs on every report so Kubernetes Secret rotation is supported.
// Never emit the URL, token, or response body in logs.
var uuidPathPattern = regexp.MustCompile(`^/[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func pingURL(path string, failed bool) (string, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return "", errors.New("cannot read ping URL file")
	}
	u, e := url.Parse(strings.TrimSpace(string(b)))
	if e != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "hc-ping.com") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || !strings.HasPrefix(u.Path, "/") || strings.Count(u.Path, "/") != 1 || !uuidPathPattern.MatchString(u.Path) {
		return "", errors.New("invalid Healthchecks ping URL (expected https://hc-ping.com/<uuid>)")
	}
	if failed {
		u.Path += "/fail"
	}
	return u.String(), nil
}
func sendPing(ctx context.Context, client *http.Client, c Check, failed bool) error {
	endpoint, e := pingURL(c.PingURLFile, failed)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if e != nil {
		return errors.New("invalid ping request")
	}
	resp, e := client.Do(req)
	if e != nil {
		return errors.New("Healthchecks request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Healthchecks HTTP status %d", resp.StatusCode)
	}
	return nil
}

type state struct {
	LastRun, LastSuccess, LastReport time.Time
	OK, ReportOK                     bool
	Failures                         int
	Duration                         float64
}
type metrics struct {
	mu      sync.RWMutex
	values  map[string]state
	checks  []Check
	file    string
	started time.Time
}

func newMetrics(c Config) *metrics {
	return &metrics{values: map[string]state{}, checks: c.Checks, file: c.Textfile, started: time.Now()}
}
func (m *metrics) observe(name string, err error, duration time.Duration) state {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.values[name]
	s.LastRun = time.Now()
	s.OK = err == nil
	s.Duration = duration.Seconds()
	if s.OK {
		s.Failures = 0
		s.LastSuccess = s.LastRun
	} else {
		s.Failures++
	}
	m.values[name] = s
	return s
}
func (m *metrics) report(name string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.values[name]
	s.ReportOK = err == nil
	if err == nil {
		s.LastReport = time.Now()
	}
	m.values[name] = s
}
func boolGauge(b bool) int {
	if b {
		return 1
	}
	return 0
}
func timestamp(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
func (m *metrics) render() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.renderLocked()
}
func (m *metrics) renderLocked() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# TYPE healthchecks_agent_start_timestamp_seconds gauge\nhealthchecks_agent_start_timestamp_seconds %d\n", timestamp(m.started))
	names := make([]string, 0, len(m.checks))
	for _, c := range m.checks {
		names = append(names, c.Name)
	}
	sort.Strings(names)
	defs := []struct {
		name  string
		value func(state) any
	}{
		{"last_run_timestamp_seconds", func(s state) any { return timestamp(s.LastRun) }},
		{"last_success_timestamp_seconds", func(s state) any { return timestamp(s.LastSuccess) }},
		{"success", func(s state) any { return boolGauge(s.OK) }},
		{"consecutive_failures", func(s state) any { return s.Failures }},
		{"duration_seconds", func(s state) any { return s.Duration }},
		{"last_report_success_timestamp_seconds", func(s state) any { return timestamp(s.LastReport) }},
		{"report_success", func(s state) any { return boolGauge(s.ReportOK) }},
	}
	for _, d := range defs {
		fmt.Fprintf(&b, "# TYPE healthchecks_agent_check_%s gauge\n", d.name)
		for _, name := range names {
			s := m.values[name]
			fmt.Fprintf(&b, "healthchecks_agent_check_%s{check=%q} %v\n", d.name, name, d.value(s))
		}
	}
	return b.String()
}
func (m *metrics) writeTextfile() error {
	if m.file == "" {
		return nil
	}
	// Serialize file snapshots across concurrent workers. Rename is atomic on the same filesystem.
	m.mu.Lock()
	defer m.mu.Unlock()
	f, e := os.CreateTemp(filepath.Dir(m.file), ".healthchecks-agent-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = f.Chmod(0644); e != nil {
		return e
	}
	if _, e = f.WriteString(m.renderLocked()); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), m.file)
}
func (m *metrics) serve(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = io.WriteString(w, m.render())
}
