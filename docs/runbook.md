# Sizing Runbook

Use this when a customer wants quote inputs for a new instrumented system without sending the trial telemetry to Grafana Cloud.

## 1. Deploy the Receiver

Run locally:

```sh
go run ./cmd/telemetry-scale -config config.example.yaml
```

Or run with Docker Compose:

```sh
docker compose up --build -d
```

Or run the container directly:

```sh
docker build -t telemetry-scale .
docker run --rm -p 4318:4318 -p 4317:4317 -v "$(pwd)/config.example.yaml:/config.yaml:ro" telemetry-scale -config /config.yaml
```

## 2. Point Alloy at the Receiver

Keep the customer's Alloy pipelines and instrumentation unchanged. Only swap destination values.

```sh
set -a
. examples/alloy/env.sizing
set +a
```

Use `examples/alloy/sizing.alloy` as the destination pattern.

## 3. Capture

Run long enough to represent the workload. A few hours is useful for smoke sizing; 24-48 hours is better when the workload has daily shape.

## 4. Export Quote Inputs

```sh
curl http://telemetry-scale:4318/report > telemetry-scale-report.json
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

```sh
set -a
. examples/alloy/env.grafana-cloud
set +a
```

Instrumentation and Alloy pipelines should remain unchanged.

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

