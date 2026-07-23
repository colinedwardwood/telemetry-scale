# Dual-ship k3s Alloy → Grafana Cloud + telemetry-scale

Temporary sizing capture against the homelab k3s cluster.

## Topology

| Path | Destination |
|------|-------------|
| Cluster Alloy (unchanged instrumentation) | Grafana Cloud (existing) |
| Same Alloy (extra destinations) | Mac `10.9.9.7:14318` telemetry-scale |
| Live UI | `http://10.9.9.7:12355/` |

`:4317`/`:4318` on the Mac are already used by another OrbStack Alloy demo, so sizing uses **14317/14318**.

## Start the receiver (Mac)

telemetry-scale has **no auth**. Publish only on the sizing VLAN (or localhost for local Alloy).

```bash
cd ~/Code/work/telemetry-scale
# LAN dual-ship: bind the VLAN IP (not 0.0.0.0 on shared Wi-Fi).
BIND_HOST=10.9.9.7 HTTP_PORT=14318 GRPC_PORT=14317 UI_PORT=12355 docker compose up --build -d
open http://127.0.0.1:12355/
```

For laptop-only smoke tests, omit `BIND_HOST` (compose defaults to `127.0.0.1`).

## Alloy changes

`homelab/k3s/alloy/install.helm` adds three destinations:

- `telemetry-scale-metrics`
- `telemetry-scale-logs`
- `telemetry-scale-otlp`

Chart-managed pipelines fan out to all matching destination types. `extraConfig` scrapes also `forward_to` both Cloud and telemetry-scale.

## Apply

From a machine that can helm against the cluster (usually `k3s-control-01`):

```bash
# Copy updated install.helm to the control node if editing on Mac, then:
sudo KUBECONFIG=/etc/rancher/k3s/k3s.yaml bash ~/Code/homelab/k3s/alloy/install.helm
```

If the Mac repo is mounted/synced to the control node path, adjust the path accordingly.

## Verify

```bash
# From Mac
curl -s http://127.0.0.1:14318/report | head
open http://127.0.0.1:12355/

# From cluster — ready probe
kubectl run ts-check --rm -i --restart=Never --image=busybox:1.36 -- \
  wget -qO- --timeout=3 http://10.9.9.7:14318/ready
```

Expect rising active series / log bytes / (if apps emit OTLP) traces in the UI within a minute.

## Compare to Cloud

- Cloud: existing Grafana Cloud Explore / K8s Monitoring views
- Scale: UI projections + `telemetry-scale report --url http://127.0.0.1:14318`
- Expect directional agreement, not invoice parity (histogram / HA / mapping approximations)

## Tear down sizing

1. Remove the three `telemetry-scale-*` destinations (and restore single `forward_to` lists if desired) from `install.helm`, re-run the helm script.
2. `cd ~/Code/work/telemetry-scale && BIND_HOST=10.9.9.7 HTTP_PORT=14318 GRPC_PORT=14317 UI_PORT=12355 docker compose down`

## Security notes

- telemetry-scale has **no auth** — bind to a private sizing VLAN IP (`BIND_HOST=10.9.9.7`), never publish `0.0.0.0` on untrusted networks.
- Do not leave dual-ship destinations enabled after the capture window.
- `install.helm` must not commit Grafana Cloud write credentials in plaintext; use Secrets/Infisical and rotate any token that was ever pasted into a tracked file.
