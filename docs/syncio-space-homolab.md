# Syncio Space dashboard from govel-syncio (Homolab)

**Rule:** Syncio Space / Syncio dashboard UI lives in this plugin — not in `govel_plugin_system` core.

## What the plugin registers

On **install/activate** of plugin id `govelSyncio`, Govel:

1. Copies Admin UI assets → `/public/plugins/govelSyncio/…` (`AdminUIAction`)
2. Upserts `component` row `component_name = SyncioDashboard` with:
   - `entry_function = mountSyncioDashboard`
   - `bundle_type = iife`
   - `dist_path = /public/plugins/govelSyncio/assets/admin`
   - `dist_js_filename = syncio-dashboard-entry.js`
3. Does **not** auto-create Space/Dashboard (manifest has no Space seed; plugin SQL cannot write core tables)

Manifest keys: `adminUi.components[].syncioDashboardComponent`, widget `syncioDashboard`.

## Connections CRUD (where Max actually edits them)

**Admin → Plugins → govelSyncio does not host connection CRUD.** That page is install / env / activate / health only (host `admin_plugin_*`). Plugins cannot embed custom settings forms into the core plugin-settings page today.

| Path | What |
|------|------|
| Space → **Syncio** → **Open Connections** | Mounts widget `Connections` (`window.mountSyncioConnections`) in the current space. Host navigation stays. |
| Dashboard widget **Syncio Connections** | Same IIFE. Attach on any IntraSPA dashboard. |
| Jet `/connections` | Alternate IntraSPA view (assets under `/public/plugins/govelSyncio/…`). |
| `SYNCIO_CONNECTIONS_JSON` | Optional bootstrap only — not required for day-to-day CRUD. |

Space dashboard (`SyncioDashboard`) is overview + run-sync; Connections is CRUD.

## Homolab / govel.dev install path

### 1. Install or upgrade the plugin

1. Build/push image (Kaniko → in-cluster registry) or re-zip sources including `assets/admin/syncio-dashboard-entry.js`.
2. Admin → Plugins: install/upgrade **`govelSyncio`** (registration/auth only via plugin system).
3. Ensure Admin UI step ran (assets present):

```bash
curl -sI https://govel.dev/public/plugins/govelSyncio/assets/admin/syncio-dashboard-entry.js
# expect 200
curl -sI https://govel.dev/public/plugins/govelSyncio/assets/admin/syncio-dashboard.js
curl -sI https://govel.dev/public/plugins/govelSyncio/assets/admin/api.js
```

4. Confirm component row (Postgres):

```sql
SELECT component_name, entry_function, dist_path, dist_js_filename, bundle_type
FROM core.component
WHERE component_name = 'SyncioDashboard';
```

If missing: re-run plugin finalize / reinstall zip so `AdminUIRegister` runs. Do **not** add a core stub.

### 2. Wire Syncio Space + dashboard

Apply the operator fixture (idempotent) after the component exists — **this is the only supported Space/Dashboard seed**:

```bash
psql "$DATABASE_URL" -f docs/fixtures/syncio-space-dashboard.sql
```

Or equivalent: GraphQL `space_create` (slug `syncio`) → `dashboard_create` → attach component `SyncioDashboard` on the dashboard (same shape as the SQL).

### 3. API base for live data

The IIFE defaults `apiBase` to `/plugins/govelSyncio` (plugin proxy prefix). Override if needed:

```html
<script>window.__GOVEL_SYNCIO_API__ = '/plugins/govelSyncio';</script>
```

Plugin must be **healthy** / reachable via Govel’s plugin proxy. Until then the widget still **loads**; API errors show inside the dashboard.

Required env (Homolab):

- `SHOPIFY_HTTP_BASE=http://govel-govelshopify:8080` (live Service DNS; **not** `govel-shopify`)
- `HTTP_ADDR=:8080`, `GRPC_ADDR=:50051`
- `DATABASE_URL` (or `PLUGIN_DATABASE_URL`, `GOVEL_DATABASE_URL`, `PG_DATABASE_URL`, `POSTGRES_URL`, or `DB_HOST`+`DB_USER`+`DB_NAME`) pointing at the plugin Postgres schema. The host does **not** inject a DSN. Without one, **0.3.6 stays up** (health, dashboard, `/` with a degraded banner) and refuses sync and writes. `SYNCIO_ALLOW_JSON_STORE=1` is local-only.

**Activate pitfall (known):** `admin_plugin_start` / `ensureDeployment` can wipe Deployment extras (`secretRef`, dual ports 8080+50051, amd64 `nodeSelector`). After Activate, re-attach env/ports/secretRef if Homolab still needs them — do **not** wipe those on purpose when activating.

### 4. Verify

1. Open **Syncio** Space → **Syncio** dashboard (slugs `syncio` / `syncio`).
2. No yellow “Komponente … konnte nicht geladen werden”.
3. Network: `syncio-dashboard-entry.js` 200; then ESM `syncio-dashboard.js` / `api.js`.
4. With healthy plugin + connections: summary cards + connection rows + run-sync buttons.
5. Health: `/plugins/govelSyncio/api/health` → `{"status":"ok"}`.

### Cache-bust after activate

`*-entry.js` loads ESM/CSS with `?v=` (`ASSET_VERSION`, currently `0.3.6`). The space script URL itself is `syncio-dashboard-entry.js?v=0.3.6`, so a cached copy of the unversioned entry cannot keep calling `location.assign`. After plugin **upgrade/activate**, reload the Syncio Space tab.

## Max: how to open it on govel.dev

| Step | Where |
|------|--------|
| Widget + assets | **govel-syncio** (`SyncioDashboard` / `Connections`) |
| Install / auth | **govel_plugin_system** Plugin Admin (generic; **no** custom CRUD there) |
| Space + dashboard rows | **This fixture** or GraphQL (not core seed) |
| Connection CRUD | **Open Connections** on the Syncio space (widget `mountSyncioConnections`) |
| Live sync | Plugin healthy + `SHOPIFY_HTTP_BASE` + connections |

1. Log in: [https://govel.dev](https://govel.dev) → Authentik.
2. Space list → **Syncio** (slug `syncio`).
3. Default dashboard: **Syncio** (slug `syncio`) — overview widget.
4. Click **Open Connections** (header, green CTA bar, or the Connections summary card). The connections widget mounts in the current space. The host navigation stays. The click does not open `/plugins/govelSyncio/`.
5. Create source ↔ destination; no `SYNCIO_CONNECTIONS_JSON` needed.

## Homolab deploy steps still needed after merge

1. Build/push `govel-syncio` image with **0.3.6** (or re-zip inbox including new assets). Dockerfile `EXPOSE 8080` is first so a **newly created** Service publishes HTTP. The host only maps the first `EXPOSE` line and does not patch an existing Deployment when replicas are already > 0.
2. Admin → Plugins → upgrade/activate **`govelSyncio`**. Then set env on the plugin (Admin → Plugins → govelSyncio → env), not only on the host pod: `DATABASE_URL` or `PG_DATABASE_URL` (the host Hasura name). Also restore `SHOPIFY_HTTP_BASE=http://govel-govelshopify:8080`, and Service ports **8080 and 50051**, if Activate replaced the Deployment. `GET /plugins/govelSyncio/api/health` is 200 with `"status":"degraded"` until the DSN is set; sync stays off until then.
3. If the Service `govel-govelsyncio` still has only port 50051, add 8080 (containerPort 8080) or delete the Deployment and Service and Activate again so they are recreated from the image. Recreate does not add 50051; add that Service port back for gRPC jobs.
4. Apply `docs/fixtures/syncio-space-dashboard.sql` against Homolab Postgres if the Space rows are missing.
5. Confirm assets 200 + open Syncio Space on govel.dev. The dashboard script URL is `syncio-dashboard-entry.js?v=0.3.6`.
6. Optional: create Jobs from `docs/fixtures/syncio-jobs.json` if not already present.
