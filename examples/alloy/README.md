# Alloy destination flip

Point Alloy at telemetry-scale for sizing, then flip **only** destination env vars (or Helm `extraEnv`) to Grafana Cloud. Do not change scrape, receive, or instrumentation.

`sizing.alloy` always wires `basic_auth` / OTLP basic auth from env. For sizing, leave user/token empty; for Cloud, fill them (see `env.grafana-cloud`).

## Files

| File | Role |
|---|---|
| `sizing.alloy` | Scrape + file logs + OTLP receive → write exporters (auth wired) |
| `env.sizing` | Destination env for the receiver (empty auth) |
| `env.grafana-cloud` | Destination env for Cloud (fill placeholders + tokens) |
| `helm-values-destinations.yaml` | Helm `extraEnv` for sizing |
| `helm-values-grafana-cloud.yaml` | Helm `extraEnv` for Cloud |

## Env var map

| Variable | Sizing | Go-live |
|---|---|---|
| `METRICS_URL` | `http://…:4318/api/prom/push` | `https://prometheus-<region>.grafana.net/api/prom/push` |
| `METRICS_USER` / `METRICS_TOKEN` | empty | Prometheus instance ID + access policy token |
| `LOKI_URL` | `http://…:4318/loki/api/v1/push` | `https://logs-prod-<region>.grafana.net/loki/api/v1/push` |
| `LOKI_USER` / `LOKI_TOKEN` | empty | Loki instance ID + access policy token |
| `OTLP_URL` | `http://…:4318/otlp` | `https://otlp-gateway-<region>.grafana.net/otlp` |
| `OTLP_INSTANCE_ID` / `OTLP_TOKEN` | empty | Cloud instance ID + access policy token |
| `OTLP_GRPC_ENDPOINT` | `host:4317` | `otlp-gateway-<region>.grafana.net:443` (docs only; example uses OTLP HTTP) |
| `INSTANCE_LABEL` / `LOG_PATH` | demo values | production values (optional) |

## Binary Alloy

```sh
set -a && . examples/alloy/env.sizing && set +a
alloy run examples/alloy/sizing.alloy
```

Go-live (same Alloy file):

```sh
set -a && . examples/alloy/env.grafana-cloud && set +a
alloy run examples/alloy/sizing.alloy
```

Local Alloy talking to compose on the host:

```sh
export METRICS_URL=http://127.0.0.1:4318/api/prom/push
export LOKI_URL=http://127.0.0.1:4318/loki/api/v1/push
export OTLP_URL=http://127.0.0.1:4318/otlp
export METRICS_USER= METRICS_TOKEN= LOKI_USER= LOKI_TOKEN= OTLP_INSTANCE_ID= OTLP_TOKEN=
```

## Helm Alloy

Apply `helm-values-destinations.yaml` during capture (include empty auth env keys). For go-live, replace with `helm-values-grafana-cloud.yaml` and roll Alloy pods.

See `docs/runbook.md` for the full engagement checklist.
