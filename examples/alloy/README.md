# Alloy destination flip

Point Alloy at telemetry-scale for sizing, then flip **only** destination env vars (or Helm `extraEnv`) to Grafana Cloud. Do not change scrape, receive, or instrumentation.

## Files

| File | Role |
|---|---|
| `sizing.alloy` | Scrape + file logs + OTLP receive → write exporters |
| `env.sizing` | Destination env for the receiver |
| `env.grafana-cloud` | Destination env for Cloud (fill placeholders + auth) |
| `helm-values-destinations.yaml` | Helm `extraEnv` for sizing |
| `helm-values-grafana-cloud.yaml` | Helm `extraEnv` for Cloud |

## Env var map

| Variable | Sizing | Go-live |
|---|---|---|
| `METRICS_URL` | `http://…:4318/api/prom/push` | `https://prometheus-<region>.grafana.net/api/prom/push` |
| `LOKI_URL` | `http://…:4318/loki/api/v1/push` | `https://logs-prod-<region>.grafana.net/loki/api/v1/push` |
| `OTLP_URL` | `http://…:4318/otlp` | `https://otlp-gateway-<region>.grafana.net/otlp` |
| `OTLP_GRPC_ENDPOINT` | `host:4317` | `otlp-gateway-<region>.grafana.net:443` |
| `METRICS_USER` / `METRICS_TOKEN` | unset | Cloud Prometheus credentials |
| `LOKI_USER` / `LOKI_TOKEN` | unset | Cloud Loki credentials |
| `INSTANCE_LABEL` / `LOG_PATH` | demo values | production values (optional) |

## Binary Alloy

```sh
set -a && . examples/alloy/env.sizing && set +a
alloy run examples/alloy/sizing.alloy
```

Local Alloy talking to compose on the host:

```sh
export METRICS_URL=http://127.0.0.1:4318/api/prom/push
export LOKI_URL=http://127.0.0.1:4318/loki/api/v1/push
export OTLP_URL=http://127.0.0.1:4318/otlp
```

## Helm Alloy

Apply `helm-values-destinations.yaml` during capture. For go-live, replace with `helm-values-grafana-cloud.yaml` (or the same keys pointing at Cloud). Restart/roll Alloy so new env is picked up.

See `docs/runbook.md` for the full engagement checklist.
