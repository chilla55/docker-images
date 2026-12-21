# Healthchecks Agent (0.1.0)

One dependency-free Go application for Kubernetes infrastructure monitoring and
native Linux host monitoring. Each check independently runs a bounded probe,
optionally posts its result to Healthchecks.io, and exposes Prometheus metrics.
No central database, privileged container, Docker socket or Kubernetes client
library is required.

## Build and test

```sh
make test
make build
./healthchecks-agent -version
./healthchecks-agent -check-config -config examples/kubernetes.json
make linux
```

The workflow tests the module, uploads amd64 and arm64 native binaries and
their SHA256SUMS, and builds a multi-platform GHCR image. Main/tag builds push
version, SHA and latest tags; branch builds push SHA and nightly tags; PRs do
not publish. Pin the deployment to the reviewed image digest.

## Configuration

JSON (standard library only). Unknown fields, invalid intervals and unsupported
probe types fail startup. Configuration is read at startup; restart/roll out
on changes. The ping URL and bearer-token files are read each time they are used,
so mounted secret updates are picked up without restarts.

Each check has `name`, `type`, optional `interval` (default 1m), `timeout` (5s,
applies separately to the probe and ping), `failure_threshold` (2), and
`ping_url_file` (omit for Prometheus-only checks). Configure a Metrics listener,
textfile, or external ping for each check. A successful check pings immediately.
Transient failures produce **no success ping**; at the threshold and each
subsequent failure the agent posts to /fail. The first successful result clears
the consecutive failure count and sends a recovery ping. There is one worker
per check, no overlapping runs for a given check, and no retry loop within a
run; the next scheduled check retries reporting. Configure the external period
and grace to tolerate the interval, timeout, threshold and ordinary restart
delays (e.g. 1m + 3m with defaults). A process stop is detected by missing
pings, not by an artificial failure on shutdown.

| Type | Additional fields | What it verifies |
|---|---|---|
| heartbeat | none | The corresponding worker is running |
| http | url, expected_status (200), json_equals, metric_equals, token_file, ca_file | HTTP(S), optional scalar JSON pointer or unlabelled metric assertions |
| kubernetes-deployment | url, token_file, ca_file | Desired replicas positive, current generation observed, all desired replicas updated, ready and available |
| tcp | address | TCP connection succeeds |
| dns | host, optional dns_server (host:port), expected_ip | Host resolution, optionally checks an exact IP |
| systemd | unit | systemctl is-active (host only) |
| interface | interface | Interface exists and is administratively up (host only) |
| mount | mountpoint, fs_types | findmnt exact mountpoint and filesystem type (host only) |

JSON assertions use RFC 6901-style pointers, including array indexes. For
example `"/database": "ok"` or `"/data/result/0/value/1": "1"`. Numeric
comparisons use the JSON number representation (1 and 1.0 are not identical).
HTTP redirects are not followed. TLS verification is mandatory; ca_file
replaces default trust roots for that check. Authorization tokens require HTTPS.
Proxy environment variables are not inherited. HTTP probe bodies used for
JSON checks are limited to 2 MiB. HTTP checks without assertions verify status
only. metric_equals matches exact numeric values for unlabelled Prometheus
samples (e.g. {"probe_success":1}); missing or duplicate values fail. DNS uses the Go resolver; use a service FQDN not present in /etc/hosts.
An interface check does not verify a WireGuard handshake or peer reachability;
add a TCP check to a known peer endpoint if required. The mount check does not
perform I/O or trigger an idle automount; it checks the actual mounted type.

Secrets must be files, not inline config values. Healthchecks URLs must be
standard https://hc-ping.com/<uuid> (no extra path components or queries).
Do not use the management API key as a ping URL. The agent does not manage
Healthchecks projects/checks. It never logs ping URLs, auth tokens, or remote
HTTP response bodies. Protect config files as well: they control destinations
and file access. Check names are the only user-configured metric labels.

## Kubernetes

Examples under examples/ are **starting templates**, not live infrastructure
changes. Confirm Service names and ports, NetworkPolicies, actual deployment
names and any Healthchecks check list before deploying.

- Use namespace healthchecks.
- Create ConfigMap healthchecks-agent-config from examples/kubernetes.json
  with key config.json (Kustomize configMapGenerator is recommended).
- Create a strict SealedSecret healthchecks-agent-pings with keys matching each
  configured file basename (agent, prometheus, alertmanager, grafana,
  prometheus-operator, kube-state-metrics, coredns, kubernetes-api). Each value
  is the corresponding UUID ping URL. Do not commit the unsealed Secret.
- Example RBAC grants just GET on the named operator deployment and /readyz.
  If not doing Kubernetes API checks, omit example RBAC and set
  automountServiceAccountToken: false on the workload.
- Deploy examples/kubernetes-deployment.yaml after substituting the image digest.
  Do not expose port 8080 publicly. Restrict ingress to Prometheus and egress
  to necessary pod/service endpoints, DNS, Kubernetes API and Healthchecks HTTPS
  according to the cluster CNI. No broad cluster-admin privileges needed.
- Allow rescheduling; no node pin, host mounts or persistent storage.
  One replica with Recreate updates avoids normal concurrent double pings.
  Force-deleting an isolated pod can still cause split-brain; do not rely on
  replicas > 1 using the same check URLs.
- The existing Alertmanager Watchdog remains separate. Grafana API and
  Prometheus query check don't replace functional end-to-end alerts.
- Once Blackbox Exporter exists, add an HTTP check to its /probe endpoint with
  a stable internal target and `"metric_equals":{"probe_success":1}`. This
  avoids incorrectly accepting HTTP 200 when the target probe failed.
- /healthz is process liveness, /metrics reports detailed worker outcomes.
  A downstream failure should not restart this agent.

## Native host mode (Ubuntu/Linux)

Use the verified binary for your architecture. The included systemd service
runs under a dedicated unprivileged user. Configure its metrics output path
to match your actual Node Exporter --collector.textfile.directory; ensure the
agent has write access there and Node Exporter can read the output. Do not
change ownership of unrelated collector data. Prefer a dedicated collector
directory if practical. Alternatively configure metrics_listen on a private
interface and scrape that endpoint directly, removing the systemd
ReadWritePaths requirement and textfile setting.

```sh
# On the host, after verifying the binary/artifact checksum.
useradd --system --no-create-home --shell /usr/sbin/nologin healthchecks-agent
install -m 0755 ./healthchecks-agent-linux-amd64 /usr/local/bin/healthchecks-agent
install -d -o root -g healthchecks-agent -m 0750 /etc/healthchecks-agent
install -d -o root -g healthchecks-agent -m 0750 /etc/healthchecks-agent/secrets
install -o root -g healthchecks-agent -m 0640 examples/host.json /etc/healthchecks-agent/config.json
# Adapt the config, metrics directory permissions and unit to the actual host.
# Write any ping URL file with root:healthchecks-agent, mode 0640.
# Reuse an existing heartbeat only after stopping its old timer, or use a
# separate temporary test check; don't let two agents mask each other's failure.
runuser -u healthchecks-agent -- /usr/local/bin/healthchecks-agent -check-config
install -m 0644 examples/healthchecks-agent.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now healthchecks-agent
journalctl -u healthchecks-agent -n 50 --no-pager
```

Run systemd and mount probes with the actual service user; some host policies
can deny access to systemd DBus or local mounts. Avoid granting root merely
to enable health probes. Keep existing working host heartbeat scripts during
initial tests. Add host-specific checks for local Nginx, Wings, Docker,
WireGuard peers, etc. only where those actually run. Use the existing
Prometheus collection for noncritical local checks.

## Prometheus metrics

The metrics listener serves an unauthenticated /metrics on the configured
address. The optional native textfile is atomically replaced and never includes
credentials or target URLs. Use one collector mechanism per instance to avoid
duplicate series. Metrics are gauges:

- healthchecks_agent_start_timestamp_seconds
- healthchecks_agent_check_last_run_timestamp_seconds
- healthchecks_agent_check_last_success_timestamp_seconds
- healthchecks_agent_check_success (raw probe outcome)
- healthchecks_agent_check_consecutive_failures
- healthchecks_agent_check_duration_seconds
- healthchecks_agent_check_last_report_success_timestamp_seconds
- healthchecks_agent_check_report_success

Zero last-run/success/report timestamps indicate no such event since the
current process started. Report metrics are only meaningful for checks
configured with ping_url_file. They measure successful HTTP delivery, not
whether an integration sent an email. Alert on consecutive failures and
on stale last_run timestamps; combine with expected-check absence and scrape
target down alerts. A stale textfile can remain after host process death.
Historical backup success metrics need a separate persistent backup reporter;
this agent is not a backup scheduler and does not restore those metrics
after restarting. The existing backup jobs can publish their own textfiles.

## Testing

Unit tests use local test servers and a simulated Healthchecks transport, no
real Healthchecks credentials. Before replacing existing checks, manually
verify initial ping, induced failure, recovery, pod replacement and host
service restart against dedicated test checks. Keep the existing watchdog
and per-host external heartbeats until end-to-end validation succeeds.
