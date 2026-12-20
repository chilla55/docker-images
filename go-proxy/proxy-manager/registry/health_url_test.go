package registry

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func TestBuildHealthURL(t *testing.T) {
	cases := []struct{ backend, path, want string }{
		{"http://10.251.1.68:49581", "/manifest.json", "http://10.251.1.68:49581/manifest.json"},
		{"http://10.251.1.68:49581", "manifest.json", "http://10.251.1.68:49581/manifest.json"},
		{"http://backend:80/", "/alive", "http://backend:80/alive"},
		{"http://backend:80/", "alive", "http://backend:80/alive"},
		{"http://backend:80", "", "http://backend:80/"},
		{"http://backend:80", "/", "http://backend:80/"},
		{"https://backend:443/api/", "/health/ready", "https://backend:443/api/health/ready"},
		{"http://backend:80/api", "health?verbose=true", "http://backend:80/api/health?verbose=true"},
		{"http://backend:80/base?old=1", "/health?new=2", "http://backend:80/base/health?new=2"},
		{"http://backend:80/a%2Fb", "/c%2Fd", "http://backend:80/a%2Fb/c%2Fd"},
		{"http://[::1]:8080", "//health", "http://[::1]:8080/health"},
	}
	for _, tc := range cases {
		t.Run(tc.backend+" "+tc.path, func(t *testing.T) {
			got, err := buildHealthURL(tc.backend, tc.path)
			if err != nil || got != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
		})
	}
	for _, tc := range []struct{ backend, path string }{{"not-a-url", "/health"}, {"ftp://backend", "/health"}, {"http://backend", "/%zz"}, {"http://backend", "/health#fragment"}} {
		if _, err := buildHealthURL(tc.backend, tc.path); err == nil {
			t.Errorf("accepted invalid URL: %+v", tc)
		}
	}
}

func TestRegistryHealthURLOnApply(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hc := &mockHealthChecker{}
	reg := NewRegistryV2(0, &mockProxy{}, false, 100*time.Millisecond, hc)
	server, client := net.Pipe()
	defer client.Close()
	defer server.Close()
	go reg.handleConnectionV2(ctx, server)
	command := func(cmd string) string {
		t.Helper()
		_ = client.SetDeadline(time.Now().Add(time.Second))
		resp, err := send(client, cmd)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	ack := command("REGISTER|health-test|instance|8080|{}")
	if !strings.HasPrefix(ack, "ACK|") {
		t.Fatal(ack)
	}
	sid := strings.TrimPrefix(ack, "ACK|")
	route := command("ROUTE_ADD|" + sid + "|example.com|/|http://10.251.1.68:49581|10")
	if !strings.HasPrefix(route, "ROUTE_OK|") {
		t.Fatal(route)
	}
	id := strings.TrimPrefix(route, "ROUTE_OK|")
	if got := command("HEALTH_SET|" + sid + "|" + id + "|/manifest.json|30s|5s"); got != "HEALTH_OK" {
		t.Fatal(got)
	}
	if got := command("CONFIG_APPLY|" + sid); got != "OK" {
		t.Fatal(got)
	}
	// The server completed the write before sending the apply acknowledgement.
	if len(hc.addCalls) != 1 || hc.addCalls[0].url != "http://10.251.1.68:49581/manifest.json" {
		t.Fatalf("incorrect health check: %+v", hc.addCalls)
	}
}
