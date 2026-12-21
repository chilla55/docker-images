package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
)

const maxBody = 2 << 20

func probe(ctx context.Context, c Check) error {
	switch c.Type {
	case "heartbeat":
		return nil
	case "http", "kubernetes-deployment":
		return httpProbe(ctx, c)
	case "tcp":
		conn, e := (&net.Dialer{}).DialContext(ctx, "tcp", c.Address)
		if e != nil {
			return errors.New("TCP connection failed")
		}
		return conn.Close()
	case "dns":
		r := &net.Resolver{PreferGo: true}
		if c.DNSServer != "" {
			r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, c.DNSServer)
			}
		}
		ips, e := r.LookupIPAddr(ctx, c.Host)
		if e != nil || len(ips) == 0 {
			return errors.New("DNS lookup failed")
		}
		if c.ExpectedIP != "" {
			for _, ip := range ips {
				if ip.IP.Equal(net.ParseIP(c.ExpectedIP)) {
					return nil
				}
			}
			return errors.New("DNS address mismatch")
		}
		return nil
	case "systemd":
		b, e := exec.CommandContext(ctx, "systemctl", "is-active", "--", c.Unit).Output()
		if e != nil || strings.TrimSpace(string(b)) != "active" {
			return errors.New("systemd unit not active")
		}
		return nil
	case "interface":
		i, e := net.InterfaceByName(c.Interface)
		if e != nil || i.Flags&net.FlagUp == 0 {
			return errors.New("network interface not up")
		}
		return nil
	case "mount":
		b, e := exec.CommandContext(ctx, "findmnt", "--noheadings", "--output", "FSTYPE", "--mountpoint", c.Mountpoint).Output()
		if e != nil {
			return errors.New("mount not found")
		}
		// When automount and a real mount overlap, findmnt may return multiple types.
		for _, actual := range strings.Fields(string(b)) {
			for _, wanted := range c.FSTypes {
				if actual == wanted {
					return nil
				}
			}
		}
		return errors.New("unexpected filesystem type")
	default:
		return errors.New("unsupported probe")
	}
}

func newHTTPClient(caFile string) (*http.Client, error) {
	// Start from a clean transport: don't inherit proxy environment variables.
	t := &http.Transport{DialContext: (&net.Dialer{}).DialContext, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true, MaxIdleConns: 4, MaxIdleConnsPerHost: 2, MaxResponseHeaderBytes: 1 << 20}
	if caFile != "" {
		pem, e := os.ReadFile(caFile)
		if e != nil {
			return nil, errors.New("cannot read CA file")
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid CA file")
		}
		t.TLSClientConfig.RootCAs = roots
	}
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

func httpProbe(ctx context.Context, c Check) error {
	client, e := newHTTPClient(c.CAFile)
	if e != nil {
		return e
	}
	defer client.CloseIdleConnections()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if e != nil {
		return errors.New("invalid probe request")
	}
	if c.TokenFile != "" {
		token, e := os.ReadFile(c.TokenFile)
		if e != nil || strings.TrimSpace(string(token)) == "" {
			return errors.New("cannot read bearer token")
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	}
	resp, e := client.Do(req)
	if e != nil {
		return errors.New("HTTP request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != c.ExpectedStatus {
		return fmt.Errorf("HTTP status %d, expected %d", resp.StatusCode, c.ExpectedStatus)
	}
	if len(c.JSONEquals) == 0 && len(c.MetricEquals) == 0 && c.Type != "kubernetes-deployment" {
		return nil
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if e != nil || len(b) > maxBody {
		return errors.New("response unreadable or larger than 2 MiB")
	}
	if len(c.MetricEquals) > 0 {
		return metricAssertions(b, c.MetricEquals)
	}
	var val any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if d.Decode(&val) != nil {
		return errors.New("response is not valid JSON")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return errors.New("response has trailing JSON")
	}
	for pointer, expected := range c.JSONEquals {
		actual, found := jsonPointer(val, pointer)
		if !found || !reflect.DeepEqual(actual, expected) {
			return errors.New("JSON assertion failed")
		}
	}
	if c.Type == "kubernetes-deployment" {
		return deploymentReady(b)
	}
	return nil
}

func jsonPointer(root any, p string) (any, bool) {
	if p == "" {
		return root, true
	}
	if !strings.HasPrefix(p, "/") {
		return nil, false
	}
	for _, part := range strings.Split(p[1:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		switch node := root.(type) {
		case map[string]any:
			var ok bool
			root, ok = node[part]
			if !ok {
				return nil, false
			}
		case []any:
			n, e := strconv.Atoi(part)
			if e != nil || n < 0 || n >= len(node) || strconv.Itoa(n) != part {
				return nil, false
			}
			root = node[n]
		default:
			return nil, false
		}
	}
	return root, true
}

func deploymentReady(b []byte) error {
	var d struct {
		Metadata struct{ Generation int64 }
		Spec     struct{ Replicas *int32 }
		Status   struct {
			ObservedGeneration                                int64
			UpdatedReplicas, AvailableReplicas, ReadyReplicas int32
		}
	}
	if json.Unmarshal(b, &d) != nil || d.Metadata.Generation < 1 || d.Spec.Replicas == nil {
		return errors.New("invalid deployment response")
	}
	n := *d.Spec.Replicas
	if n < 1 || d.Status.ObservedGeneration < d.Metadata.Generation || d.Status.UpdatedReplicas < n || d.Status.AvailableReplicas < n || d.Status.ReadyReplicas < n {
		return errors.New("deployment not fully available")
	}
	return nil
}

// Metric assertions intentionally support only unlabelled samples, sufficient
// for blackbox_exporter's probe_success. Missing or duplicate samples fail.
func metricAssertions(b []byte, expected map[string]float64) error {
	found := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		want, ok := expected[fields[0]]
		if !ok {
			continue
		}
		got, e := strconv.ParseFloat(fields[1], 64)
		if e != nil || got != want || found[fields[0]] {
			return errors.New("metric assertion failed")
		}
		found[fields[0]] = true
	}
	for name := range expected {
		if !found[name] {
			return errors.New("required metric missing")
		}
	}
	return nil
}
