# Telemetry Scale Receiver

Telemetry Scale Receiver is a drop-in sizing destination for Grafana Alloy. It accepts Cloud-shaped telemetry write protocols, counts quote inputs, discards payloads, and reports how much telemetry a system generates before sending that telemetry to Grafana Cloud.

It does **not** compute a price or try to match an invoice. It produces the inputs a customer or Grafana team can use for quoting:

- Metrics: active series, samples/s, DPM projection
- Logs: bytes received, projected GB/month
- Traces: bytes received, projected GB/month
- OTLP: same measures by signal
- Source breakdown: node infra, Kubernetes control-plane, integrations, apps, and unclassified telemetry

### OTLP metrics identity

OTLP metrics are counted after a lightweight Prometheus-style mapping:

- Resource attrs promote to `job` / `instance` / `namespace` when those labels are absent
- A `target_info` series is counted per resource with attributes
- Metric names are sanitized; monotonic sums get `_total`; simple units like `ms` / `bytes` may be appended

This approximates what a Prometheus backend would store so active-series estimates are meaningful.

### Histogram counting

Classic, native, and exponential histogram datapoints contribute their **bucket count** toward `samples` (minimum 1). Active series still count as one series per metric name + label set. Prometheus remote_write uses the same rule for native histogram bucket slots; **exemplars are not counted** as samples. This is a sizing approximation, not Grafana Cloud billable-series math.

## Security / threat model

**There is no authentication** on ingest (`/api/prom/push`, Loki, OTLP) or on `/report` and `/metrics`. BasicAuth credentials, if sent, are only used as a tenant *label* — the password is ignored and nothing is authorized.

Treat this receiver as an **SE / customer-lab tool** on a trusted network:

- Prefer binding to localhost or a private sizing VLAN; do not publish `4317`/`4318`/`12355` to the public internet
- `docker compose` publishes those ports on the host by default — that is convenient for demos and dangerous on shared Wi-Fi or customer prod nets
- Authn/authz for ingest and report is intentionally out of scope for now; when you go live, flip Alloy destinations to Grafana Cloud (which does authenticate)

## Run

Local binary:

```sh
make run
# or
go run ./cmd/telemetry-scale -config config.example.yaml
```

Useful Make targets: `make build`, `make test`, `make test-race`, `make run`, `make docker`, `make compose-up`.

Docker Compose (HTTP `:4318`, OTLP gRPC `:4317`, UI `:12355`, mounts `config.example.yaml`):

```sh
docker compose up --build -d
open http://127.0.0.1:12355/
curl -s http://127.0.0.1:4318/report | head
docker compose down
```

If those ports are already in use, override host mappings: `HTTP_PORT=14318 GRPC_PORT=14317 UI_PORT=22355 docker compose up --build -d`.

Multi-arch image build:

```sh
docker buildx build --platform linux/amd64,linux/arm64 -t telemetry-scale .
```

Fetch a report from a running receiver:

```sh
go run ./cmd/telemetry-scale report --url http://127.0.0.1:4318
go run ./cmd/telemetry-scale report --url http://127.0.0.1:4318 --out telemetry-scale-report.json
```

The default HTTP listener is `:4318`. The default OTLP gRPC listener is `:4317`. The live UI listens on `:12355` (set `ui_listen: ""` to disable).

## Live UI

Open `http://127.0.0.1:12355/` while the receiver is running. The page polls the same in-memory snapshot every 2s (totals, by-source, optional facet). It is read-only and has no authentication — same trust model as ingest/report.

## Point Alloy Here

During sizing, set Alloy destinations to this receiver:

```sh
export METRICS_URL=http://telemetry-scale:4318/api/prom/push
export LOKI_URL=http://telemetry-scale:4318/loki/api/v1/push
export OTLP_URL=http://telemetry-scale:4318/otlp
export OTLP_GRPC_ENDPOINT=telemetry-scale:4317
```

When ready to go live, keep the same instrumentation and Alloy pipelines, then change only those destination values to Grafana Cloud URLs and auth.

See:

- `examples/alloy/README.md` — env map, binary vs Helm flip
- `examples/alloy/sizing.alloy`
- `examples/alloy/env.sizing`
- `examples/alloy/env.grafana-cloud`
- `examples/alloy/helm-values-destinations.yaml`
- `examples/alloy/helm-values-grafana-cloud.yaml`
- `docs/runbook.md`

## Endpoints

| Signal | Endpoint |
|---|---|
| Prometheus remote_write | `POST /api/prom/push`, `POST /api/v1/write` |
| Loki push | `POST /loki/api/v1/push` |
| OTLP HTTP metrics | `POST /otlp/v1/metrics`, `POST /v1/metrics` |
| OTLP HTTP logs | `POST /otlp/v1/logs`, `POST /v1/logs` |
| OTLP HTTP traces | `POST /otlp/v1/traces`, `POST /v1/traces` |
| OTLP gRPC | `:4317` standard metrics/logs/traces export services |
| Report | `GET /report` |
| Live metrics | `GET /metrics` |

## Report

```sh
curl http://localhost:4318/report
```

The report includes capture duration, totals split by signal, source buckets, optional top-N facet, and monthly projections.

Example shape:

```json
{
  "totals": {
    "metrics": { "active_series": 125000, "samples": 180000000, "projected_dpm": 124680 },
    "logs": { "lines": 5000000, "bytes": 6000000000, "projected_gb_month": 180.1 },
    "traces": { "spans": 2000000, "bytes": 2500000000, "projected_gb_month": 74.2 }
  },
  "by_source": {
    "apps": { "metrics": { "...": "..." }, "logs": { "...": "..." }, "traces": { "...": "..." } }
  }
}
```

Monthly projections assume the capture window is representative. The report also includes a `confidence` field (`low` | `medium` | `high`) based on capture duration:

- **low**: under 1 hour
- **medium**: under 24 hours
- **high**: 24 hours or longer

## Source Buckets

Source buckets are exclusive and evaluated in order. Defaults are in `config.example.yaml`:

- `node_infra`
- `k8s_control`
- `integrations`
- `apps`
- `unclassified`

Use YAML overrides to tune label matchers for the customer's estate.

## Privacy

Payloads are decoded to count sizes, series, spans, lines, and labels, then discarded. The app is not a telemetry datastore.

