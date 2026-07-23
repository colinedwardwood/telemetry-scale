# Sizing Runbook

Use this when a customer wants quote inputs for a new instrumented system without sending the trial telemetry to Grafana Cloud.

## Checklist

1. [ ] Start telemetry-scale (compose or binary)
2. [ ] Point existing Alloy write destinations at the receiver (URLs; clear auth)
3. [ ] Confirm traffic: `GET /report` shows rising counters
4. [ ] Capture long enough for the workload shape (hours → 24–48h preferred)
5. [ ] Export report (`report` CLI or `curl /report`)
6. [ ] Flip Alloy destinations back to Grafana Cloud (URLs + auth)
7. [ ] Confirm Cloud ingest; leave instrumentation and Alloy pipelines unchanged

## 1. Deploy the Receiver

Run locally:

```sh
go run ./cmd/telemetry-scale -config config.example.yaml
```

Or run with Docker Compose:

```sh
docker compose up --build -d
open http://127.0.0.1:12355/
```

Or run the container directly:

```sh
docker build -t telemetry-scale .
docker run --rm -p 4318:4318 -p 4317:4317 -v "$(pwd)/config.example.yaml:/config.yaml:ro" telemetry-scale -config /config.yaml
```

## 2. Point Alloy at the Receiver

Keep the customer's Alloy pipelines and instrumentation unchanged. Only swap destination URLs (and auth).

Typical endpoints on the receiver:

| Signal | URL |
|---|---|
| Metrics | `http://<host>:4318/api/prom/push` |
| Loki | `http://<host>:4318/loki/api/v1/push` |
| OTLP HTTP | `http://<host>:4318/otlp` |
| OTLP gRPC | `<host>:4317` |

telemetry-scale has no auth — clear credentials while pointing here.

**Helm Alloy:** merge `examples/alloy/helm-values-destinations.yaml` (or equivalent keys) into the existing release. See `examples/alloy/README.md`.

**Other installs:** edit whatever already holds remote_write / Loki / OTLP exporter settings; do not replace the customer's Alloy config with a demo pipeline.

## 3. Capture

Run long enough to represent the workload. A few hours is useful for smoke sizing; 24-48 hours is better when the workload has daily shape.

Smoke-check during capture:

```sh
curl -s http://127.0.0.1:4318/report | head
# or
go run ./cmd/telemetry-scale report --url http://127.0.0.1:4318
```

## 4. Export Quote Inputs

```sh
go run ./cmd/telemetry-scale report --url http://127.0.0.1:4318 --out telemetry-scale-report.json
# or
curl http://127.0.0.1:4318/report > telemetry-scale-report.json
```

The report includes:

- active series and DPM projection
- logs GB/month projection
- traces GB/month projection
- source buckets: node infra, Kubernetes control-plane, integrations, apps, unclassified
- optional facet values such as namespace or service name

## 5. Quote or Go Live

Use the report for a rough estimate or pass it to Grafana staff for quoting.

If the customer proceeds, change only Alloy destination values to Grafana Cloud (restore URLs and auth). Example Helm fragment: `examples/alloy/helm-values-grafana-cloud.yaml`.

Instrumentation and Alloy scrape/receive pipelines should remain unchanged.

## Matcher cookbook

Buckets are exclusive and evaluated in order. Defaults cover common Alloy/Kubernetes estates:

| Bucket | Typical jobs / signals |
|---|---|
| `node_infra` | `node-exporter`, `cadvisor`, `node_*` / container resource metrics |
| `k8s_control` | `kube-state-metrics`, `kubelet`, `coredns`, `kube-system` / `monitoring` namespaces |
| `integrations` | `integrations/*`, `alloy`, `grafana-agent` |
| `apps` | presence of `service` / `service.name` / `app` / `app.kubernetes.io/name` |
| `unclassified` | everything else |

Override matchers in YAML when a customer's label conventions differ. Prefer low-cardinality labels; never facet on `pod` / `instance`.
