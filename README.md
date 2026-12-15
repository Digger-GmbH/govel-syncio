# govel-syncio

Govel plugin for **multi-shop Shopify inventory and product sync** (Syncio rebuild).

Shops, OAuth/tokens, and Admin API access live in [`govel-shopify`](https://github.com/Digger-GmbH/govel-shopify). This plugin is a **consumer**: it stores connections (`source_shop_id` ↔ destination shop ids), product mappings, attribute toggles, and Jobs.

**Ownership:** Syncio-specific routes, jobs, UI, and DB stay here — never in `govel_plugin_system`.

Design: Project store `docs/govel-syncio.md` (GV-75).

## Features (v1)

- Multi-store connections (one source → N destinations)
- Attribute toggles for product sync (title, description, images, price, tags, variants, status, metafields, …)
- Product mapping: Match SKU only, Match barcode only, or both (SKU and barcode must match). At least one flag stays on. A new connection starts with both on.
- Inventory sync via govel-shopify `POST /api/inventory/set` (`catalog.inventory_write`), including mapped `location_id`
- Connection form location dropdowns read govel-shopify `GET /api/locations?govel_shop_id=` for the selected shop. Destination locations are stored per destination shop.
- Directions: `source_to_dest`, `dest_to_source`, and `two_way` (conflict policy `newest` by default, or `source_wins` / `dest_wins`)
- Product update via `PATCH /api/products/{id}`; create-missing via `POST /api/products` (`catalog.product_write`)
- Order forwarding: paid dest orders → source `CreateOrder` (`orders.write`) only for lines with warehouse (ffhead / Lager) available qty > 0; other lines are omitted (skip-line). Unknown or zero stock is not forwarded. Each destination can wait N minutes after paid (0 keeps the next pass) and can limit forwards to a transfer window. A cancel during that wait is not forwarded. When a forward is created, the destination order is marked in progress and the source order stays unfulfilled. Tracking comes back via dest fulfillments (`orders.fulfillment_write`)
- Preflight: shops must satisfy write use-cases when `granted_scopes` is set
- Admin SPA for connections + toggles + dry-run/run jobs
- **Syncio Space dashboard** (`SyncioDashboard` / `mountSyncioDashboard`) — connections overview, mapping counts, run-sync (operator fixture wires Space)
- Manifest DB schema + `graphql.enabled: true` for host GraphQL / IntraSPA

Deferred: payouts, WooCommerce.

## Requirements

- Go ≥ 1.22
- Running `govel-shopify` reachable at `SHOPIFY_HTTP_BASE`
- Connected shops with scopes for the use-cases you enable

## Configuration

| Variable | Description |
|----------|-------------|
| `GRPC_ADDR` | Default `:50051` |
| `HTTP_ADDR` | Default `:8080` |
| `CONNECTIONS_STORE_PATH` | Default `data/connections.json` |
| `SYNCIO_CONNECTIONS_JSON` | Optional bootstrap JSON |
| `SHOPIFY_HTTP_BASE` | govel-shopify HTTP base (default `http://127.0.0.1:8081`) |
| `DATABASE_URL` | Postgres DSN for manifest tables. Also `PLUGIN_DATABASE_URL`, `GOVEL_DATABASE_URL`, `PG_DATABASE_URL`, `POSTGRES_URL`, or `DB_HOST`+`DB_USER`+`DB_NAME`. The host does not inject this. If unset, the process stays up and refuses sync and writes |
| `SYNCIO_ALLOW_JSON_STORE` | `1` only for local dev without Postgres. Not a production fallback |
| `SYNCIO_SCHEDULE_INTERVAL` | In-process sync interval (default `15m`, `0` disables the ticker) |
| `SYNCIO_WEBHOOK_SECRET` | Secret for `POST /api/webhooks/shopify` (`X-Syncio-Webhook-Secret`) |

## Run locally

```bash
make proto-all
make tidy
make test
make run
```

Open http://localhost:8080 — create a connection using shop ids from govel-shopify.

## Jobs

Plugin-owned recipes: `docs/fixtures/syncio-jobs.json`. Create via Govel Admin → Jobs after activating this plugin. Core does not seed Syncio jobs.

| RPC | Purpose |
|-----|---------|
| `MapProductsBySku` | Link variants by SKU, by barcode, or by both when both flags are on |
| `SyncInventory` | Apply stock at the mapped location. `two_way` uses `conflict_policy` (default `newest`) |
| `SyncProducts` | Push toggled attributes source → destinations |
| `ForwardOrders` | Dest paid/open orders → create an unfulfilled order on the source, after the per-destination wait, transfer window, and warehouse stock gate. The destination order is then marked in progress |
| `SyncFulfillments` | Source tracking → dest fulfillment / tracking update |

## Manifest / install

- Plugin id: `govelSyncio` (version **0.3.7**)
- Tables: `govel_syncio_connection` (`conflict_policy` default `newest`), `_destination`, `_attribute_toggle`, `_product_mapping`, `_order_mapping`, `_sync_cursor` (`last_error`, `status`), `_location_map`
- gRPC: `plugins.govel_syncio.v1.SyncioService` / descriptor `proto/syncio.desc`
- Admin widgets: Syncio Connections + Syncio Dashboard (Space)
- Frontend: `/plugins/govelSyncio` proxy catch-all; `/connections` (auto-prefixed)

### Syncio Space (govel.dev / Homolab)

Plugin install does **not** create Space/Dashboard rows. After activate:

1. Confirm assets: `/public/plugins/govelSyncio/assets/admin/syncio-dashboard-entry.js`
2. Apply `docs/fixtures/syncio-space-dashboard.sql`
3. Open Space **Syncio** (slug `syncio`) → dashboard **Syncio** (slug `syncio`)

Details: [`docs/syncio-space-homolab.md`](docs/syncio-space-homolab.md).

## Destination shop scopes (required)

Declare `granted_scopes` on each govel-shopify shop used as a Syncio destination. Empty granted scopes = legacy allow (shopify-side); once set, missing scopes block writes.

| Syncio feature | govel-shopify use-case | Shopify scopes | Shop |
|----------------|------------------------|----------------|------|
| Inventory apply | `catalog.inventory_write` | `write_inventory`, `read_inventory` | destination |
| Product update / create-missing | `catalog.product_write` | `write_products`, `read_products` | destination |
| Order forward (create) | `orders.write` | `write_orders`, `read_orders` | source |
| Tracking sync back | `orders.fulfillment_write` | merchant-managed FO write/read + `read_orders` | destination |

Also keep `read_products` / `read_orders` on source + destinations for List* / mapping.

Depends on govel-shopify catalog write APIs ([PR #6](https://github.com/Digger-GmbH/govel-shopify/pull/6), `docs/catalog-write.md`) and order write APIs (`docs/order-write.md`).

## Docker

```bash
docker build -t govel-syncio .
docker run --rm -p 50051:50051 -p 8080:8080 \
  -e SHOPIFY_HTTP_BASE=http://govel-shopify:8080 \
  -e DATABASE_URL=postgres://govel:govel@postgres:5432/govel?sslmode=disable \
  govel-syncio
```
