import { createApi, el, formatTs } from "./api.js?v=0.3.21";

const STATUS_LABEL = {
  synced: "Synced",
  mapped: "Mapped",
  unmapped: "Not mapped",
  excluded: "Excluded",
};

function statusLabel(status) {
  return STATUS_LABEL[status] || status || "Not mapped";
}

export function mount(root, { apiBase, connection, shops, onBack } = {}) {
  const api = createApi(String(apiBase || "/plugins/govelSyncio"));
  const conn = connection || {};
  const destinations = conn.destination_shop_ids || [];
  const state = {
    destId: destinations[0] || "",
    products: [],
    vendor: "",
    check: null,
    error: "",
    notice: "",
    busy: "",
  };

  function shopLabel(id) {
    const shop = (shops || []).find((row) => row.id === id);
    return shop ? `${shop.name} (${shop.shop_domain})` : id || "—";
  }

  function bulkReady() {
    const check = state.check;
    return !!(
      check &&
      check.ok &&
      check.vendor === state.vendor.trim() &&
      check.destination_shop_id === state.destId
    );
  }

  function clearCheck() {
    state.check = null;
  }

  async function load() {
    state.error = "";
    if (!conn.id || !state.destId) {
      state.products = [];
      state.error = conn.id ? "Choose a destination." : "Open a connection first.";
      render();
      return;
    }
    try {
      const data = await api.listProducts(conn.id, state.destId);
      state.products = data.products || [];
    } catch (err) {
      state.error = err.message || String(err);
      state.products = [];
    }
    render();
  }

  async function run(busyKey, work, done) {
    state.error = "";
    state.notice = "";
    state.busy = busyKey;
    render();
    try {
      const result = await work();
      const outcome = done(result) || {};
      state.notice = outcome.notice || "";
      state.error = outcome.error || "";
      state.busy = "";
      if (outcome.reload === false) render();
      else await load();
    } catch (err) {
      state.error = err.message || String(err);
      state.busy = "";
      render();
    }
  }

  function summarize(result) {
    if (!result || typeof result !== "object") return "Done";
    const parts = [];
    if (result.applied) parts.push(`${result.applied} applied`);
    if (result.skipped) parts.push(`${result.skipped} skipped`);
    if (result.blocked) parts.push(`${result.blocked} blocked`);
    if (result.notes) parts.push(result.notes);
    return parts.join(" · ") || "Done";
  }

  function render() {
    const ready = bulkReady();
    root.replaceChildren(
      el("div", { className: "sx-dashboard sx-products" }, [
        el("header", { className: "sx-dash-header" }, [
          el("div", {}, [
            el("h1", { text: "Products" }),
            el("p", {
              text: `${conn.name || "Connection"} · source ${shopLabel(conn.source_shop_id)}. Map and sync one product at a time.`,
            }),
          ]),
          el("div", { className: "sx-dash-actions" }, [
            el("button", { type: "button", className: "sx-btn", text: "Back", onClick: () => onBack && onBack() }),
            el("button", { type: "button", className: "sx-btn", text: "Refresh", onClick: () => load() }),
          ]),
        ]),
        el("p", {
          className: "sx-muted",
          text: "A vendor bulk maps or syncs only that vendor, and only after its mapping check succeeds. Opening this list does not sync the catalog.",
        }),
        state.error ? el("p", { className: "sx-error", text: state.error }) : null,
        state.notice ? el("p", { className: "sx-notice", text: state.notice }) : null,
        destinationField(),
        vendorBulk(ready),
        productTable(),
      ])
    );
  }

  function destinationField() {
    return el("label", { className: "sx-product-dest" }, [
      el("span", { text: "Destination" }),
      el(
        "select",
        {
          value: state.destId,
          onChange: (event) => {
            state.destId = event.target.value;
            clearCheck();
            load();
          },
        },
        destinations.map((id) =>
          el("option", { value: id, text: shopLabel(id), selected: id === state.destId ? "selected" : undefined })
        )
      ),
    ]);
  }

  function vendorBulk(ready) {
    const assigned = (conn.vendor_shops || []).filter((row) => row && row.shop_id === state.destId && row.vendor);
    return el("section", { className: "sx-vendor-bulk" }, [
      el("h2", { text: "Vendor bulk" }),
      el("p", {
        className: "sx-muted",
        text: "Check the vendor mapping first. Map vendor and Sync vendor stay off until that check passes.",
      }),
      assigned.length
        ? el(
            "div",
            { className: "sx-vendor-chips" },
            assigned.map((row) =>
              el("button", {
                type: "button",
                className: "sx-btn",
                text: row.vendor,
                onClick: () => {
                  state.vendor = row.vendor;
                  clearCheck();
                  render();
                },
              })
            )
          )
        : null,
      el("div", { className: "sx-vendor-bulk-row" }, [
        el("input", {
          type: "text",
          value: state.vendor,
          placeholder: "Vendor",
          "aria-label": "Vendor for bulk map and sync",
          onInput: (event) => {
            state.vendor = event.target.value;
            if (!state.check) return;
            clearCheck();
            render();
          },
        }),
        el("button", {
          type: "button",
          className: "sx-btn sx-btn-primary",
          text: state.busy === "check" ? "…" : "Check mapping",
          disabled: state.busy ? "disabled" : undefined,
          onClick: () =>
            run(
              "check",
              () =>
                api.checkVendorMapping({
                  connection_id: conn.id,
                  destination_shop_id: state.destId,
                  vendor: state.vendor.trim(),
                }),
              (check) => {
                state.check = check;
                if (!check.ok) {
                  return { error: check.reason || "Vendor mapping check failed", reload: false };
                }
                return {
                  notice: `${check.reason} (${check.product_count} products)`,
                  reload: false,
                };
              }
            ),
        }),
        el("button", {
          type: "button",
          className: "sx-btn",
          text: state.busy === "vendor-map" ? "…" : "Map vendor",
          disabled: !ready || state.busy ? "disabled" : undefined,
          onClick: ready
            ? () =>
                run(
                  "vendor-map",
                  () =>
                    api.mapVendor({
                      connection_id: conn.id,
                      destination_shop_id: state.destId,
                      vendor: state.vendor.trim(),
                    }),
                  (result) => ({ notice: summarize(result) })
                )
            : undefined,
        }),
        el("button", {
          type: "button",
          className: "sx-btn",
          text: state.busy === "vendor-sync" ? "…" : "Sync vendor",
          disabled: !ready || state.busy ? "disabled" : undefined,
          onClick: ready
            ? () =>
                run(
                  "vendor-sync",
                  () =>
                    api.syncVendor({
                      connection_id: conn.id,
                      destination_shop_id: state.destId,
                      vendor: state.vendor.trim(),
                    }),
                    (result) => ({ notice: summarize(result) })
                )
            : undefined,
        }),
      ]),
    ]);
  }

  function productTable() {
    if (!state.products.length) {
      return el("p", { className: "sx-empty", text: "No products on the source shop." });
    }
    return el("div", { className: "sx-table-wrap" }, [
      el("table", { className: "sx-table" }, [
        el("thead", {}, [
          el("tr", {}, [
            el("th", { text: "Product" }),
            el("th", { text: "SKU" }),
            el("th", { text: "Vendor" }),
            el("th", { text: "Status" }),
            el("th", { text: "Mapping" }),
            el("th", { text: "" }),
          ]),
        ]),
        el(
          "tbody",
          {},
          state.products.map((product) => productRow(product))
        ),
      ]),
    ]);
  }

  function productRow(product) {
    const id = product.source_product_id;
    const excluded = product.sync_status === "excluded";
    const busy = state.busy === `map:${id}` || state.busy === `sync:${id}`;
    return el("tr", {}, [
      el("td", {}, [
        el("strong", { text: product.title || id }),
        product.last_synced_at
          ? el("div", { className: "sx-muted", text: `Synced ${formatTs(product.last_synced_at)}` })
          : null,
      ]),
      el("td", { text: product.sku || "—" }),
      el("td", { text: product.vendor || "—" }),
      el("td", {}, [
        el("span", {
          className: `sx-pill sx-pill-${product.sync_status || "unmapped"}`,
          text: statusLabel(product.sync_status),
        }),
      ]),
      el("td", { text: product.mapping || "Not mapped" }),
      el("td", { className: "sx-row-actions" }, [
        el("button", {
          type: "button",
          className: "sx-btn",
          text: state.busy === `map:${id}` ? "…" : "Map",
          disabled: excluded || busy || state.busy ? "disabled" : undefined,
          onClick:
            excluded || busy
              ? undefined
              : () =>
                  run(
                    `map:${id}`,
                    () =>
                      api.mapOneProduct({
                        connection_id: conn.id,
                        destination_shop_id: state.destId,
                        source_product_id: id,
                      }),
                    (result) => ({ notice: summarize(result) })
                  ),
        }),
        el("button", {
          type: "button",
          className: "sx-btn",
          text: state.busy === `sync:${id}` ? "…" : "Sync",
          disabled: excluded || busy || state.busy ? "disabled" : undefined,
          onClick:
            excluded || busy
              ? undefined
              : () =>
                  run(
                    `sync:${id}`,
                    () =>
                      api.syncOneProduct({
                        connection_id: conn.id,
                        destination_shop_id: state.destId,
                        source_product_id: id,
                      }),
                    (result) => ({ notice: summarize(result) })
                  ),
        }),
      ]),
    ]);
  }

  load();
}
