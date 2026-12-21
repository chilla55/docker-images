package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Config struct {
	Mode          string  `json:"mode"`
	MetricsListen string  `json:"metrics_listen,omitempty"`
	Textfile      string  `json:"textfile,omitempty"`
	Checks        []Check `json:"checks"`
}

type Check struct {
	Name              string             `json:"name"`
	Type              string             `json:"type"`
	Interval          string             `json:"interval,omitempty"`
	Timeout           string             `json:"timeout,omitempty"`
	FailureThreshold  int                `json:"failure_threshold,omitempty"`
	PingURLFile       string             `json:"ping_url_file,omitempty"`
	URL               string             `json:"url,omitempty"`
	Address           string             `json:"address,omitempty"`
	Host              string             `json:"host,omitempty"`
	DNSServer         string             `json:"dns_server,omitempty"`
	ExpectedIP        string             `json:"expected_ip,omitempty"`
	ExpectedStatus    int                `json:"expected_status,omitempty"`
	JSONEquals        map[string]any     `json:"json_equals,omitempty"`
	MetricEquals      map[string]float64 `json:"metric_equals,omitempty"`
	TokenFile         string             `json:"token_file,omitempty"`
	CAFile            string             `json:"ca_file,omitempty"`
	Unit              string             `json:"unit,omitempty"`
	Interface         string             `json:"interface,omitempty"`
	Mountpoint        string             `json:"mountpoint,omitempty"`
	FSTypes           []string           `json:"fs_types,omitempty"`
	interval, timeout time.Duration
}

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$`)
var metricPattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
var unitPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.@:-]{0,254}$`)

func loadConfig(path string) (Config, error) {
	var c Config
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2<<20+1))
	if err != nil {
		return c, err
	}
	if len(b) > 2<<20 {
		return c, fmt.Errorf("config exceeds 2 MiB")
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	d.UseNumber()
	if err = d.Decode(&c); err != nil {
		return c, fmt.Errorf("invalid config: %w", err)
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return c, fmt.Errorf("unexpected trailing config data")
	}
	return c, c.validate()
}

func validURL(raw string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("invalid HTTP(S) URL")
	}
	return u, nil
}
func absolute(path string) bool { return path != "" && filepath.IsAbs(path) }
func validAddress(s string) bool {
	h, p, e := net.SplitHostPort(s)
	if e != nil || h == "" {
		return false
	}
	n, e := net.LookupPort("tcp", p)
	return e == nil && n > 0
}
func (c *Config) validate() error {
	if c.Mode != "host" && c.Mode != "kubernetes" {
		return fmt.Errorf("mode must be host or kubernetes")
	}
	if c.Textfile != "" && (c.Mode != "host" || !absolute(c.Textfile) || filepath.Ext(c.Textfile) != ".prom") {
		return fmt.Errorf("textfile requires host mode and an absolute .prom path")
	}
	if c.MetricsListen != "" {
		if _, p, e := net.SplitHostPort(c.MetricsListen); e != nil || p == "" {
			return fmt.Errorf("invalid metrics_listen")
		}
	}
	if len(c.Checks) == 0 || len(c.Checks) > 128 {
		return fmt.Errorf("configure 1 to 128 checks")
	}
	names := map[string]bool{}
	files := map[string]bool{}
	for i := range c.Checks {
		p := &c.Checks[i]
		bad := func(reason string) error { return fmt.Errorf("check %q: %s", p.Name, reason) }
		if !namePattern.MatchString(p.Name) || names[p.Name] {
			return bad("invalid or duplicate name")
		}
		names[p.Name] = true
		if p.Interval == "" {
			p.Interval = "1m"
		}
		if p.Timeout == "" {
			p.Timeout = "5s"
		}
		var e error
		p.interval, e = time.ParseDuration(p.Interval)
		if e != nil || p.interval < time.Second || p.interval > 24*time.Hour {
			return bad("interval must be 1s to 24h")
		}
		p.timeout, e = time.ParseDuration(p.Timeout)
		if e != nil || p.timeout < time.Millisecond || p.timeout > time.Minute || p.timeout >= p.interval {
			return bad("timeout must be positive, at most 1m and shorter than interval")
		}
		if p.FailureThreshold == 0 {
			p.FailureThreshold = 2
		}
		if p.FailureThreshold < 1 || p.FailureThreshold > 20 {
			return bad("failure_threshold must be 1 to 20")
		}
		if p.PingURLFile != "" {
			if !absolute(p.PingURLFile) || files[p.PingURLFile] {
				return bad("ping_url_file must be an absolute, unique path")
			}
			files[p.PingURLFile] = true
		}
		if p.PingURLFile == "" && c.MetricsListen == "" && c.Textfile == "" {
			return bad("no reporting destination configured")
		}
		switch p.Type {
		case "heartbeat":
		case "http", "kubernetes-deployment":
			u, e := validURL(p.URL)
			if e != nil {
				return bad("invalid URL")
			}
			if p.TokenFile != "" && (!absolute(p.TokenFile) || u.Scheme != "https") {
				return bad("token_file requires HTTPS and an absolute path")
			}
			if p.CAFile != "" && (!absolute(p.CAFile) || u.Scheme != "https") {
				return bad("ca_file requires HTTPS and an absolute path")
			}
			if p.ExpectedStatus == 0 {
				p.ExpectedStatus = 200
			}
			if p.ExpectedStatus < 100 || p.ExpectedStatus > 599 {
				return bad("invalid expected_status")
			}
			for k, v := range p.JSONEquals {
				if k != "" && !strings.HasPrefix(k, "/") {
					return bad("json_equals keys must be JSON pointers")
				}
				switch v.(type) {
				case nil, string, bool, json.Number, float64:
				default:
					return bad("json_equals supports scalar values only")
				}
			}
			if len(p.MetricEquals) > 0 && (len(p.JSONEquals) > 0 || p.Type != "http") {
				return bad("metric_equals requires HTTP and cannot be combined with JSON assertions")
			}
			for name, value := range p.MetricEquals {
				if !metricPattern.MatchString(name) || math.IsNaN(value) || math.IsInf(value, 0) {
					return bad("invalid metric assertion")
				}
			}
			if p.Type == "kubernetes-deployment" && (u.Scheme != "https" || p.ExpectedStatus != 200) {
				return bad("deployment probe requires HTTPS and status 200")
			}
		case "tcp":
			if !validAddress(p.Address) {
				return bad("address must be host:port")
			}
		case "dns":
			if p.Host == "" || strings.ContainsAny(p.Host, " /\t\n") {
				return bad("invalid DNS host")
			}
			if p.DNSServer != "" && !validAddress(p.DNSServer) {
				return bad("dns_server must be host:port")
			}
			if p.ExpectedIP != "" && net.ParseIP(p.ExpectedIP) == nil {
				return bad("expected_ip must be an IP")
			}
		case "systemd":
			if c.Mode != "host" || !unitPattern.MatchString(p.Unit) {
				return bad("systemd requires host mode and valid unit")
			}
		case "interface":
			if c.Mode != "host" || !namePattern.MatchString(p.Interface) {
				return bad("interface requires host mode and valid name")
			}
		case "mount":
			if c.Mode != "host" || !absolute(p.Mountpoint) || len(p.FSTypes) == 0 {
				return bad("mount requires host mode, absolute mountpoint and fs_types")
			}
		default:
			return bad("unknown probe type")
		}
	}
	return nil
}
