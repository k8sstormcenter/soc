# SOC Classical Playwright UI E2E Suite

Browser-level E2E tests for the Pixie Live UI (`work.soc.k8sstormcenter.com`), GraphQL admin controls (`/admin/org`, `/admin/users`), gRPC-Web `ExecuteScript` streams, BCC/eBPF health, and the 4-state P2 Redaction Truth Table.

## Setup

```bash
cd tests/ui-e2e
npm install
npx playwright install --with-deps chromium
```

## Typecheck

```bash
npm run typecheck
```

## Environment Variables

| Variable | Required | Default | Description |
| :--- | :--- | :--- | :--- |
| `PX_UI_BASE_URL` | No | `https://work.soc.k8sstormcenter.com` | Base URL of the Pixie Cloud Live UI. |
| `PX_CLUSTER_NAME` | No | `soc-e2e` | Target cluster name in `/live/clusters/<name>`. |
| `PX_ADMIN_STORAGE_STATE` | Auth (1 of 3) | — | Path to Playwright storage state JSON for `sensitive_data_access` admin user. |
| `PX_ADMIN_EMAIL` / `PX_ADMIN_PASSWORD` | Auth (2 of 3) | — | Ory Kratos credentials for `/auth/password-login`. |
| `PX_ADMIN_API_KEY` | Auth (3 of 3) | — | Pixie API key injected as `pixie-api-key` + `x-csrf` on `/api/**`. |
| `PX_DEBUG_STORAGE_STATE` | Auth (1 of 3) | — | Path to Playwright storage state JSON for `every_day_debug` user. |
| `PX_DEBUG_EMAIL` / `PX_DEBUG_PASSWORD` | Auth (2 of 3) | — | Ory Kratos credentials for `/auth/password-login`. |
| `PX_DEBUG_API_KEY` | Auth (3 of 3) | — | Pixie API key for `every_day_debug` role. |
| `KUBECONFIG` | No | — | Enables `kubectl` PEM log checks, ClickHouse `forensic_db` checks, and ephemeral canary pod injection. |
| `PX_CANARY_TARGET_URL` | No | — | Optional HTTP target URL for canary traffic injection instead of an ephemeral K8s pod. |
| `PX_VIEW_LATENCY_BUDGET_MS` | No | `30000` | Per-view latency ceiling for Spec 02. |

Auth resolution order per role: `STORAGE_STATE` → `EMAIL + PASSWORD` → `API_KEY`.

## Running Against Any Cluster

### `garden` / `shoot` / `k3s-1`

```bash
PX_UI_BASE_URL=https://work.soc.k8sstormcenter.com \
PX_CLUSTER_NAME=k3s-1 \
PX_ADMIN_API_KEY="<admin-key>" \
PX_DEBUG_API_KEY="<debug-key>" \
npm test
```

### `soc-e2e` (CI / Local Kubeconfig)

```bash
KUBECONFIG=/path/to/k3s.yaml \
PX_UI_BASE_URL=https://work.soc.k8sstormcenter.com \
PX_CLUSTER_NAME=soc-e2e \
PX_ADMIN_API_KEY="<admin-key>" \
PX_DEBUG_API_KEY="<debug-key>" \
npm test
```

Run a single spec or headed browser:

```bash
npx playwright test specs/03-redaction-truth-table.spec.ts
npm run test:headed
```

## Specs

1. `specs/01-bcc-and-probes.spec.ts` — PEM Stirling/uprobe health, `px/nodes` + `dx/p2_privacy` agent/tracepoint state, core BCC table liveness.
2. `specs/02-all-views-and-tables.spec.ts` — Full `px/*` & `dx/*` view matrix under both roles, Kelvin `workload_profiles`, ClickHouse `143` objects (`72` tables + `71` views).
3. `specs/03-redaction-truth-table.spec.ts` — 4-row `(role × p2ScrubbingEnabled)` Truth Table, ClickHouse "No Secrets in DB" invariant, binary `PUT` payload removal, unmasked IPv4, non-admin disabled controls. Always restores `p2ScrubbingEnabled = true` in `afterAll`.

## GitHub Actions Secrets

Configure in repository settings to enable the live Playwright step in `.github/workflows/lts-k3s-e2e.yaml`:
- `PIXIE_API_KEY` (already used for `PX_ADMIN_API_KEY`)
- `PX_DEBUG_API_KEY` (secondary `every_day_debug` role key)
- `PX_UI_BASE_URL` (optional; defaults to `https://work.soc.k8sstormcenter.com`)
