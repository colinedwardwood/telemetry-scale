# Alloy destination flip

Keep the customer's Alloy pipelines and instrumentation as they already run them.
For sizing, change **only** write destinations (and auth) to telemetry-scale; for go-live, flip those back to Grafana Cloud.

## Files

| File | Role |
|---|---|
| `helm-values-destinations.yaml` | Example Helm `extraEnv` pointing exporters at the receiver (empty auth) |
| `helm-values-grafana-cloud.yaml` | Same keys filled for Grafana Cloud (tokens via Secret) |

If Alloy is not Helm/`extraEnv`-driven, apply the same idea in whatever place destinations live (Alloy config blocks, Operator CRDs, etc.): remote_write URL, Loki push URL, OTLP endpoint — leave scrapes, processors, and receivers alone.

## Destination map

| Signal | Sizing (telemetry-scale) | Go-live (Grafana Cloud) |
|---|---|---|
| Metrics remote_write | `http://<host>:4318/api/prom/push` | `https://prometheus-<region>.grafana.net/api/prom/push` + basic auth |
| Loki push | `http://<host>:4318/loki/api/v1/push` | `https://logs-prod-<region>.grafana.net/loki/api/v1/push` + basic auth |
| OTLP HTTP | `http://<host>:4318/otlp` | `https://otlp-gateway-<region>.grafana.net/otlp` + auth |
| OTLP gRPC | `<host>:4317` | `otlp-gateway-<region>.grafana.net:443` + TLS/auth |

telemetry-scale has **no auth**. Clear or omit credentials while pointing at it; restore Cloud credentials on go-live.

## Helm

Merge `helm-values-destinations.yaml` into the existing Alloy release for capture, then swap to `helm-values-grafana-cloud.yaml` (fill region, IDs, secret refs) and roll pods.

Env var names in those files (`METRICS_URL`, …) are examples — rename to match whatever the customer's Alloy chart already uses.

See `docs/runbook.md` for the full engagement checklist.
