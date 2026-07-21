# Sizing Runbook

Use this when a customer wants quote inputs for a new instrumented system without sending the trial telemetry to Grafana Cloud.

## Checklist

1. [ ] Start telemetry-scale (compose or binary)
2. [ ] Point Alloy destinations at the receiver (`env.sizing` / Helm sizing values)
3. [ ] Confirm traffic: `GET /report` shows rising counters
4. [ ] Capture long enough for the workload shape (hours → 24–48h preferred)
5. [ ] Export report (`report` CLI or `curl /report`)
6. [ ] Flip Alloy destinations to Grafana Cloud (`env.grafana-cloud` / Helm Cloud values)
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

Keep the customer's Alloy pipelines and instrumentation unchanged. Only swap destination values.

**Binary Alloy**

```sh
set -a
. examples/alloy/env.sizing
set +a
alloy run examples/alloy/sizing.alloy
```

**Helm Alloy**

Apply `examples/alloy/helm-values-destinations.yaml` (or merge those `extraEnv` keys into the existing release).

Details and env mapping: `examples/alloy/README.md`.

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

If the customer proceeds, change only Alloy destination values to Grafana Cloud:

**Binary**

```sh
set -a
. examples/alloy/env.grafana-cloud
set +a
# Add Cloud auth in Alloy (basic_auth / headers) using METRICS_* / LOKI_* / OTLP_* tokens.
alloy run examples/alloy/sizing.alloy
```

**Helm**

Swap to `examples/alloy/helm-values-grafana-cloud.yaml` (fill region, IDs, secret refs) and roll the Alloy pods.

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
