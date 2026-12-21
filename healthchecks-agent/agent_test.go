package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testConfig() Config {
	return Config{Mode: "kubernetes", MetricsListen: "127.0.0.1:0", Checks: []Check{{Name: "test", Type: "heartbeat"}}}
}
func TestValidation(t *testing.T) {
	c := testConfig()
	if e := c.validate(); e != nil {
		t.Fatal(e)
	}
	if c.Checks[0].interval != time.Minute || c.Checks[0].timeout != 5*time.Second || c.Checks[0].FailureThreshold != 2 {
		t.Fatal(c)
	}
	cases := []func(*Config){
		func(c *Config) { c.Mode = "bad" },
		func(c *Config) { c.Checks[0].Type = "systemd"; c.Checks[0].Unit = "k3s.service" },
		func(c *Config) { c.Checks[0].Interval = "5s"; c.Checks[0].Timeout = "5s" },
		func(c *Config) { c.Checks = append(c.Checks, c.Checks[0]) },
		func(c *Config) { c.Checks[0].PingURLFile = "relative" },
		func(c *Config) { c.MetricsListen = "" },
		func(c *Config) {
			c.Checks[0].Type = "http"
			c.Checks[0].URL = "http://example.test"
			c.Checks[0].TokenFile = "/secret"
		},
		func(c *Config) { c.Checks[0].Type = "http"; c.Checks[0].URL = "https://user:password@example.test" },
		func(c *Config) { c.Checks[0].FailureThreshold = -1 },
	}
	for i, f := range cases {
		c := testConfig()
		f(&c)
		if c.validate() == nil {
			t.Fatalf("invalid case %d accepted", i)
		}
	}
}
func TestStrictConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, raw := range []string{
		`{"mode":"host","metrics_listen":"127.0.0.1:0","checks":[{"name":"test","type":"heartbeat","typo":1}]}`,
		`{"mode":"host","metrics_listen":"127.0.0.1:0","checks":[{"name":"test","type":"heartbeat"}]}{}`,
	} {
		if e := os.WriteFile(path, []byte(raw), 0600); e != nil {
			t.Fatal(e)
		}
		if _, e := loadConfig(path); e == nil {
			t.Fatal("invalid config accepted")
		}
	}
}
func TestHTTPProbe(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/ok", 302)
		case "/fail":
			w.WriteHeader(503)
		case "/trailing":
			fmt.Fprint(w, `{"ok":true}{}`)
		default:
			fmt.Fprint(w, `{"ok":true,"data":[{"value":1}],"a/b":{"~":null}}`)
		}
	}))
	defer s.Close()
	c := Check{Type: "http", URL: s.URL + "/ok", ExpectedStatus: 200, JSONEquals: map[string]any{"/ok": true, "/data/0/value": json.Number("1"), "/a~1b/~0": nil}}
	if e := httpProbe(context.Background(), c); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"/redirect", "/fail", "/trailing"} {
		c.URL = s.URL + p
		if httpProbe(context.Background(), c) == nil {
			t.Fatalf("%s passed", p)
		}
	}
	c.URL = s.URL + "/ok"
	c.JSONEquals = map[string]any{"/missing": nil}
	if httpProbe(context.Background(), c) == nil {
		t.Fatal("missing pointer accepted")
	}
	c.JSONEquals = map[string]any{"/ok": false}
	if httpProbe(context.Background(), c) == nil {
		t.Fatal("bad value accepted")
	}
}
func TestHTTPTimeoutAndTLS(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if httpProbe(ctx, Check{Type: "http", URL: s.URL, ExpectedStatus: 200}) == nil {
		t.Fatal("timeout passed")
	}
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer tls.Close()
	if httpProbe(context.Background(), Check{Type: "http", URL: tls.URL, ExpectedStatus: 200}) == nil {
		t.Fatal("untrusted CA passed")
	}
}
func TestDeploymentReady(t *testing.T) {
	good := `{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"observedGeneration":2,"updatedReplicas":1,"availableReplicas":1,"readyReplicas":1}}`
	if e := deploymentReady([]byte(good)); e != nil {
		t.Fatal(e)
	}
	for _, x := range []string{strings.Replace(good, `"observedGeneration":2`, `"observedGeneration":1`, 1), strings.Replace(good, `"readyReplicas":1`, `"readyReplicas":0`, 1), strings.Replace(good, `"replicas":1`, `"replicas":0`, 1), `{}`} {
		if deploymentReady([]byte(x)) == nil {
			t.Fatal("unready deployment passed")
		}
	}
}
func TestTCP(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	c := Check{Type: "tcp", Address: l.Addr().String()}
	if e = probe(context.Background(), c); e != nil {
		t.Fatal(e)
	}
	l.Close()
	if probe(context.Background(), c) == nil {
		t.Fatal("closed port passed")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestPing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ping")
	c := Check{PingURLFile: p}
	const base = "https://hc-ping.com/12345678-1234-1234-1234-123456789abc"
	if e := os.WriteFile(p, []byte(base+"\n"), 0600); e != nil {
		t.Fatal(e)
	}
	var got string
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		if r.Method != "POST" {
			t.Fatal(r.Method)
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})}
	if e := sendPing(context.Background(), client, c, false); e != nil || got != base {
		t.Fatal(e, got)
	}
	if e := sendPing(context.Background(), client, c, true); e != nil || got != base+"/fail" {
		t.Fatal(e, got)
	}
	for _, bad := range []string{"http://hc-ping.com/x", "https://hc-ping.com.evil.test/x", base + "/fail", base + "?x=y", "https://x@hc-ping.com/x"} {
		os.WriteFile(p, []byte(bad), 0600)
		if _, e := pingURL(p, false); e == nil {
			t.Fatal("accepted invalid ping URL")
		}
	}
}
func TestConcurrentMetrics(t *testing.T) {
	c := testConfig()
	c.Mode = "host"
	c.Textfile = filepath.Join(t.TempDir(), "agent.prom")
	m := newMetrics(c)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				m.observe("test", nil, time.Millisecond)
				m.report("test", nil)
				if e := m.writeTextfile(); e != nil {
					t.Error(e)
				}
				_ = m.render()
			}
		}()
	}
	wg.Wait()
	b, e := os.ReadFile(c.Textfile)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(b), `healthchecks_agent_check_success{check="test"} 1`) {
		t.Fatal(string(b))
	}
}
func TestFailureThresholdAndRecovery(t *testing.T) {
	c := testConfig()
	c.Checks[0].Type = "http"
	c.Checks[0].FailureThreshold = 2
	c.Checks[0].ExpectedStatus = 200
	c.Checks[0].interval = 20 * time.Millisecond
	c.Checks[0].timeout = 15 * time.Millisecond
	p := filepath.Join(t.TempDir(), "ping")
	os.WriteFile(p, []byte("https://hc-ping.com/12345678-1234-1234-1234-123456789abc"), 0600)
	c.Checks[0].PingURLFile = p
	var mu sync.Mutex
	calls := 0
	var reports []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n <= 2 {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(200)
		}
	}))
	defer s.Close()
	c.Checks[0].URL = s.URL
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		reports = append(reports, r.URL.Path)
		n := len(reports)
		mu.Unlock()
		if n >= 2 {
			cancel()
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})}
	worker(ctx, c.Checks[0], newMetrics(c), client)
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 || !strings.HasSuffix(reports[0], "/fail") || strings.HasSuffix(reports[1], "/fail") {
		t.Fatal(reports)
	}
}
func TestReporterErrorDoesNotExposeURL(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ping")
	os.WriteFile(file, []byte("https://hc-ping.com/12345678-1234-1234-1234-123456789abc"), 0600)
	client := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })}
	e := sendPing(context.Background(), client, Check{PingURLFile: file}, false)
	if e == nil || strings.Contains(e.Error(), "12345678") {
		t.Fatal(e)
	}
}
func TestExampleConfigs(t *testing.T) {
	for _, p := range []string{"examples/kubernetes.json", "examples/host.json"} {
		if _, e := loadConfig(p); e != nil {
			t.Fatalf("%s: %v", p, e)
		}
	}
}

func TestTLSWithCAAndBearer(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mock-token" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	token := filepath.Join(dir, "token")
	if e := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(token, []byte("mock-token\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := httpProbe(context.Background(), Check{Type: "http", URL: server.URL, CAFile: ca, TokenFile: token, ExpectedStatus: 200}); e != nil {
		t.Fatal(e)
	}
}
func TestMetricAssertions(t *testing.T) {
	expected := map[string]float64{"probe_success": 1}
	if e := metricAssertions([]byte("# HELP probe_success example\nprobe_success 1\n"), expected); e != nil {
		t.Fatal(e)
	}
	for _, body := range []string{"probe_success 0\n", "probe_success 1\nprobe_success 0\n", "probe_success{target=\"example\"} 1\n", "missing 1\n"} {
		if metricAssertions([]byte(body), expected) == nil {
			t.Fatal("failed metric passed")
		}
	}
}
