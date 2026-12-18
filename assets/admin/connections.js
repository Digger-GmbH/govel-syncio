import { createApi, el } from "./api.js?v=0.3.22";

const emptyForm = () => ({
  name: "",
  source_shop_id: "",
  destination_shop_ids: [],
  enabled: true,
  inventory_sync_enabled: true,
  product_sync_enabled: false,
  order_forwarding_enabled: false,
  inventory_direction: "two_way",
  conflict_policy: "newest",
  source_location_id: "",
  dest_locations: {},
  dest_forward: {},
  warehouse_shop_id: "",
  warehouse_location_id: "",
  match_by_sku: true,
  match_by_barcode: true,
  create_missing_products: false,
  vendor_shops: [],
  attribute_toggles: {},
});

// locationLinksForSave keeps each destination's own Shopify location.
// A destination with no selected location is left out. It does not receive another shop's id.
export function locationLinksForSave(destinationShopIds, sourceLocationId, destLocations) {
  const links = [];
  const shared = String(sourceLocationId || "").trim();
  for (const id of destinationShopIds || []) {
    if (!id) continue;
    const row = (destLocations && destLocations[id]) || {};
    const src = String(row.source || "").trim() || shared;
    const dst = String(row.dest || "").trim();
    if (!src || !dst) continue;
    links.push({
      destination_shop_id: id,
      source_location_id: src,
      dest_location_id: dst,
    });
  }
  return links;
}

// vendorOptionValues is the source-shop vendor dropdown.
// Names come from that shop's products. A saved name that is no longer on the
// shop stays visible so the row can still be edited. No vendor is invented here.
// locationOptionLabel is the text in the source and destination location dropdowns.
// The saved value stays the numeric Shopify location id. The name is shown beside it.
export function locationOptionLabel(loc) {
  const id = String((loc && loc.id) || "").trim();
  const name = String((loc && (loc.name || loc.Name)) || "").trim();
  const bits = [];
  if (name && id && name !== id) bits.push(`${name} · ${id}`);
  else if (id) bits.push(id);
  else if (name) bits.push(name);
  if (loc && (loc.primary || loc.Primary)) bits.push("primary");
  if (loc && (loc.active === false || loc.Active === false)) bits.push("inactive");
  return bits.join(" · ");
}

export function vendorOptionValues(vendors, selected) {
  const values = [];
  const seen = new Set();
  for (const raw of vendors || []) {
    const name = String(raw || "").trim();
    if (!name) continue;
    const key = name.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    values.push(name);
  }
  values.sort((a, b) => a.localeCompare(b, undefined, { sensitivity: "base" }));
  const current = String(selected || "").trim();
  if (current && !seen.has(current.toLowerCase())) values.push(current);
  return values;
}

const DEFAULT_API_BASE = "/plugins/govelSyncio";

export function mount(root, { apiBase, onBack } = {}) {
  const resolvedBase =
    (apiBase && String(apiBase)) ||
    (typeof window !== "undefined" && window.__GOVEL_SYNCIO_API__) ||
    DEFAULT_API_BASE;
  const api = createApi(String(resolvedBase));
  const state = {
    shops: [],
    connections: [],
    attributes: [],
    locationsByShop: {},
    vendorsByShop: {},
    error: "",
    notice: "",
    form: emptyForm(),
    selectedId: "",
    destDraft: "",
  };

  async function refresh() {
    state.error = "";
    try {
      const [shops, conns, attrs] = await Promise.all([
        api.listShops().catch((e) => ({ shops: [], _err: e.message })),
        api.listConnections(),
        api.listAttributes(),
      ]);
      state.shops = shops.shops || [];
      if (shops._err) state.notice = `Shop list unavailable (${shops._err}). Enter govel_shop_id UUIDs manually.`;
      state.connections = conns.connections || [];
      state.attributes = attrs.attributes || [];
      if (!Object.keys(state.form.attribute_toggles || {}).length) {
        const toggles = {};
        for (const a of state.attributes) {
          toggles[a] = a === "title" || a === "price" || a === "status";
        }
        state.form.attribute_toggles = toggles;
      }
    } catch (e) {
      state.error = e.message;
    }
    render();
  }

  function shopLabel(id) {
    const s = state.shops.find((x) => x.id === id);
    return s ? `${s.name} (${s.shop_domain})` : id;
  }

  async function save() {
    state.error = "";
    state.notice = "";
    try {
      const {
        source_location_id: sourceLocationId,
        dest_locations: destLocations,
        dest_forward: destForwardMap,
        ...rest
      } = state.form;
      if (!rest.match_by_sku && !rest.match_by_barcode) {
        state.error = "Turn on Match SKU or Match barcode";
        render();
        return;
      }
      const destinationShopIds = (rest.destination_shop_ids || []).filter(Boolean);
      const destinations = [];
      for (const id of destinationShopIds) {
        const row = (destForwardMap && destForwardMap[id]) || {};
        const delay = row.delay === "" || row.delay == null ? 0 : Number(row.delay);
        if (!Number.isInteger(delay) || delay < 0) {
          state.error = "Minutes after paid must be a whole number, 0 or more";
          render();
          return;
        }
        const start = String(row.start || "").trim();
        const end = String(row.end || "").trim();
        if ((start === "") !== (end === "")) {
          state.error = "Set both transfer window times, or leave both empty";
          render();
          return;
        }
        destinations.push({
          shop_id: id,
          forward_delay_minutes: delay,
          transfer_window_start: start,
          transfer_window_end: end,
          transfer_window_tz: start ? String(row.tz || "Europe/Berlin").trim() : "",
        });
      }
      const vendorShops = [];
      for (const row of state.form.vendor_shops || []) {
        const vendor = String((row && row.vendor) || "").trim();
        const shopId = String((row && row.shop_id) || "").trim();
        const conditions = [];
        for (const cond of (row && row.conditions) || []) {
          const match = String((cond && cond.match) || "").trim();
          const equals = String((cond && cond.equals) || "").trim();
          const extraTags = String((cond && cond.extra_tags_text) || "")
            .split(",")
            .map((part) => part.trim())
            .filter(Boolean);
          if (!match && !equals && extraTags.length === 0) continue;
          conditions.push({ match: match || "vendor", equals, extra_tags: extraTags });
        }
        if (!vendor && !shopId && conditions.length === 0) continue;
        vendorShops.push({ vendor, shop_id: shopId, conditions });
      }
      const body = {
        ...rest,
        destination_shop_ids: destinationShopIds,
        destinations,
        vendor_shops: vendorShops,
        location_links: locationLinksForSave(destinationShopIds, sourceLocationId, destLocations),
      };
      if (state.selectedId) body.id = state.selectedId;
      await api.upsertConnection(body);
      state.form = emptyForm();
      state.selectedId = "";
      await refresh();
      state.notice = "Connection saved";
      render();
    } catch (e) {
      state.error = e.message;
      render();
    }
  }

  function edit(c) {
    state.selectedId = c.id;
    const destLocations = {};
    const sources = [];
    for (const link of c.location_links || []) {
      if (!link || !link.destination_shop_id) continue;
      destLocations[link.destination_shop_id] = {
        source: link.source_location_id || "",
        dest: link.dest_location_id || "",
      };
      if (link.source_location_id) sources.push(link.source_location_id);
    }
    const uniqueSources = [...new Set(sources)];
    const destForward = {};
    for (const d of c.destinations || []) {
      if (!d || !d.shop_id) continue;
      destForward[d.shop_id] = {
        delay: d.forward_delay_minutes || 0,
        start: d.transfer_window_start || "",
        end: d.transfer_window_end || "",
        tz: d.transfer_window_tz || "Europe/Berlin",
      };
    }
    state.form = {
      name: c.name,
      source_shop_id: c.source_shop_id,
      destination_shop_ids: [...(c.destination_shop_ids || [])],
      enabled: !!c.enabled,
      inventory_sync_enabled: !!c.inventory_sync_enabled,
      product_sync_enabled: !!c.product_sync_enabled,
      order_forwarding_enabled: !!c.order_forwarding_enabled,
      inventory_direction: c.inventory_direction || "two_way",
      conflict_policy: c.conflict_policy || "newest",
      source_location_id: uniqueSources.length === 1 ? uniqueSources[0] : "",
      dest_locations: destLocations,
      dest_forward: destForward,
      warehouse_shop_id: c.warehouse_shop_id || "",
      warehouse_location_id: c.warehouse_location_id || "",
      match_by_sku: !!c.match_by_sku,
      match_by_barcode: !!c.match_by_barcode,
      create_missing_products: !!c.create_missing_products,
      vendor_shops: (c.vendor_shops || []).map((row) => ({
        vendor: (row && row.vendor) || "",
        shop_id: (row && row.shop_id) || "",
        conditions: (Array.isArray(row && row.conditions) ? row.conditions : []).map((cond) => ({
          match: (cond && cond.match) || "vendor",
          equals: (cond && cond.equals) || "",
          extra_tags_text: Array.isArray(cond && cond.extra_tags) ? cond.extra_tags.join(", ") : "",
        })),
      })),
      attribute_toggles: { ...(c.attribute_toggles || {}) },
    };
    state.notice = "";
    render();
  }

  async function remove(id) {
    if (!confirm("Delete this connection?")) return;
    try {
      await api.deleteConnection(id);
      if (state.selectedId === id) {
        state.selectedId = "";
        state.form = emptyForm();
      }
      await refresh();
    } catch (e) {
      state.error = e.message;
      render();
    }
  }

  function jobNotice(kind, res) {
    const text = `${kind} → ${JSON.stringify(res)}`;
    if (/<!doctype|<!--\[if lt ie 7\]>/i.test(text)) {
      return `${kind} → the response contained an HTML page instead of a result`;
    }
    return text.length > 280 ? `${text.slice(0, 280)}…` : text;
  }

  async function runJob(kind, dryRun) {
    if (!state.selectedId) {
      state.error = "Select or save a connection first";
      render();
      return;
    }
    state.error = "";
    state.notice = "";
    try {
      let res;
      if (kind === "map") res = await api.mapProducts({ connection_id: state.selectedId, dry_run: dryRun });
      else if (kind === "inventory") res = await api.syncInventory({ connection_id: state.selectedId, dry_run: dryRun });
      else if (kind === "products") res = await api.syncProducts({ connection_id: state.selectedId, dry_run: dryRun });
      else if (kind === "forward") res = await api.forwardOrders({ connection_id: state.selectedId, dry_run: dryRun });
      else res = await api.syncFulfillments({ connection_id: state.selectedId, dry_run: dryRun });
      state.notice = jobNotice(kind, res);
    } catch (e) {
      state.error = e.message;
    }
    render();
  }

  function shopSelect(value, onChange, placeholder) {
    if (state.shops.length) {
      return el("select", {
        value,
        onChange: (e) => onChange(e.target.value),
      }, [
        el("option", { value: "", text: placeholder || "Select shop…" }),
        ...state.shops.map((s) =>
          el("option", { value: s.id, text: `${s.name} — ${s.shop_domain}`, selected: s.id === value ? "selected" : undefined })
        ),
      ]);
    }
    return el("input", {
      placeholder: placeholder || "govel_shop_id",
      value,
      onInput: (e) => onChange(e.target.value),
    });
  }

  function setSourceLocation(value) {
    state.form.source_location_id = value;
    const next = { ...(state.form.dest_locations || {}) };
    for (const id of state.form.destination_shop_ids || []) {
      const row = next[id] || { source: "", dest: "" };
      next[id] = { ...row, source: value };
    }
    state.form.dest_locations = next;
  }

  function displayedSourceLocation() {
    const ids = state.form.destination_shop_ids || [];
    if (!ids.length) return state.form.source_location_id || "";
    const vals = ids.map((id) => ((state.form.dest_locations || {})[id] || {}).source || "");
    const uniq = [...new Set(vals)];
    return uniq.length === 1 ? uniq[0] : "";
  }

  function sourceChoicesDiffer() {
    const ids = state.form.destination_shop_ids || [];
    if (ids.length < 2) return false;
    const vals = ids.map((id) => ((state.form.dest_locations || {})[id] || {}).source || "");
    return new Set(vals).size > 1;
  }

  function ensureLocationLists() {
    const ids = [state.form.source_shop_id, ...(state.form.destination_shop_ids || [])].filter(Boolean);
    for (const id of ids) {
      if (state.locationsByShop[id]) continue;
      state.locationsByShop[id] = { status: "loading", locations: [] };
      fetchLocations(id);
    }
  }

  async function fetchLocations(shopId) {
    try {
      const res = await api.listLocations(shopId);
      const locations = Array.isArray(res.locations) ? res.locations : [];
      state.locationsByShop[shopId] = {
        status: "ready",
        locations: locations.filter((loc) => loc && String(loc.id || "").trim()),
      };
    } catch (e) {
      state.locationsByShop[shopId] = {
        status: "error",
        locations: [],
        error: (e && e.message) || "locations unavailable",
      };
    }
    render();
  }

  function locationLabel(loc) {
    return locationOptionLabel(loc);
  }

  function locationOptions(shopId, value, emptyText) {
    const entry = state.locationsByShop[shopId];
    const locs = (entry && entry.locations) || [];
    const selected = String(value || "");
    const options = [el("option", { value: "", text: emptyText })];
    const known = new Set();
    for (const loc of locs) {
      const id = String(loc.id);
      known.add(id);
      options.push(el("option", {
        value: id,
        text: locationLabel(loc),
        selected: id === selected ? "selected" : undefined,
      }));
    }
    if (selected && !known.has(selected)) {
      options.push(el("option", {
        value: selected,
        text: `Saved location ${selected}`,
        selected: "selected",
      }));
    }
    return options;
  }

  function locationSelect(shopId, value, onChange, labels = {}) {
    if (!shopId) {
      return el("select", { disabled: "disabled" }, [
        el("option", { value: "", text: labels.idleText || "Select a shop first" }),
      ]);
    }
    const entry = state.locationsByShop[shopId];
    if (!entry || entry.status === "loading") {
      return el("select", { disabled: "disabled" }, [
        el("option", { value: "", text: "Loading locations…" }),
      ]);
    }
    if (entry.status === "error") {
      return el("div", { className: "loc-error" }, [
        el("select", { disabled: "disabled" }, [
          el("option", { value: "", text: "Locations unavailable" }),
        ]),
        el("p", { className: "error", text: entry.error || "locations unavailable" }),
        el("button", {
          type: "button",
          text: "Retry",
          onClick: () => {
            delete state.locationsByShop[shopId];
            render();
          },
        }),
      ]);
    }
    const locs = entry.locations || [];
    const emptyText = labels.emptyText && locs.length
      ? labels.emptyText
      : (locs.length ? "Select location…" : "No locations on this shop");
    return el("select", {
      value: value || "",
      onChange: (e) => onChange(e.target.value),
    }, locationOptions(shopId, value, emptyText));
  }

  function ensureSourceVendors() {
    const id = String(state.form.source_shop_id || "").trim();
    if (!id || state.vendorsByShop[id]) return;
    state.vendorsByShop[id] = { status: "loading", vendors: [] };
    fetchVendors(id);
  }

  async function fetchVendors(shopId) {
    try {
      const res = await api.listVendors(shopId);
      const vendors = Array.isArray(res.vendors) ? res.vendors : [];
      state.vendorsByShop[shopId] = { status: "ready", vendors };
    } catch (e) {
      state.vendorsByShop[shopId] = {
        status: "error",
        vendors: [],
        error: (e && e.message) || "vendors unavailable",
      };
    }
    render();
  }

  function vendorSelect(value, onChange) {
    const shopId = String(state.form.source_shop_id || "").trim();
    if (!shopId) {
      return el("select", { disabled: "disabled" }, [
        el("option", { value: "", text: "Select a source shop first" }),
      ]);
    }
    const entry = state.vendorsByShop[shopId];
    if (!entry || entry.status === "loading") {
      return el("select", { disabled: "disabled" }, [
        el("option", { value: "", text: "Loading vendors…" }),
      ]);
    }
    if (entry.status === "error") {
      return el("div", { className: "loc-error" }, [
        el("select", { disabled: "disabled" }, [
          el("option", { value: "", text: "Vendors unavailable" }),
        ]),
        el("p", { className: "error", text: entry.error || "vendors unavailable" }),
        el("button", {
          type: "button",
          text: "Retry",
          onClick: () => {
            delete state.vendorsByShop[shopId];
            render();
          },
        }),
      ]);
    }
    const names = vendorOptionValues(entry.vendors, value);
    const selected = String(value || "");
    const options = [el("option", { value: "", text: names.length ? "Select vendor…" : "No vendors on this shop" })];
    for (const name of names) {
      options.push(el("option", {
        value: name,
        text: name,
        selected: name === selected ? "selected" : undefined,
      }));
    }
    return el("select", {
      value: selected,
      onChange: (e) => onChange(e.target.value),
    }, options);
  }

  function render() {
    ensureLocationLists();
    ensureSourceVendors();
    const destList = state.form.destination_shop_ids || [];
    root.replaceChildren(
      el("div", { className: "shell" }, [
        el("div", { className: "header" }, [
          el("div", {}, [
            el("h1", { text: "Syncio Connections" }),
            el("p", { text: "Source ↔ destinations via govel-shopify shop IDs · inventory/product · order forwarding" }),
          ]),
          typeof onBack === "function"
            ? el("button", {
                type: "button",
                text: "Back to Syncio",
                onClick: (ev) => {
                  if (ev && typeof ev.preventDefault === "function") ev.preventDefault();
                  onBack();
                },
              })
            : null,
        ]),
        state.error ? el("p", { className: "error", text: state.error }) : null,
        state.notice ? el("p", { className: "notice", text: state.notice }) : null,
        el("div", { className: "panel" }, [
          el("h2", { text: state.selectedId ? "Edit connection" : "New connection" }),
          el("div", { className: "form-row" }, [
            el("label", { text: "Name" }),
            el("input", {
              value: state.form.name,
              onInput: (e) => { state.form.name = e.target.value; },
            }),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Source shop" }),
            shopSelect(state.form.source_shop_id, (v) => {
              state.form.source_shop_id = v;
              state.form.source_location_id = "";
              const next = { ...(state.form.dest_locations || {}) };
              for (const id of state.form.destination_shop_ids || []) {
                const row = next[id] || { source: "", dest: "" };
                next[id] = { ...row, source: "" };
              }
              state.form.dest_locations = next;
              render();
            }, "Source govel_shop_id"),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Source location" }),
            locationSelect(
              state.form.source_shop_id,
              displayedSourceLocation(),
              setSourceLocation,
              {
                idleText: "Select a source shop first",
                emptyText: sourceChoicesDiffer() ? "Multiple source locations saved" : "",
              },
            ),
            sourceChoicesDiffer()
              ? el("p", {
                  className: "hint",
                  text: "Saved links use different source locations. Choosing one applies it to every destination.",
                })
              : null,
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Destinations" }),
            el("div", { className: "dest-row" }, [
              shopSelect(state.destDraft, (v) => { state.destDraft = v; }, "Add destination"),
              el("button", {
                type: "button",
                text: "Add",
                onClick: () => {
                  if (state.destDraft && !destList.includes(state.destDraft)) {
                    const id = state.destDraft;
                    state.form.destination_shop_ids = [...destList, id];
                    state.form.dest_locations = {
                      ...(state.form.dest_locations || {}),
                      [id]: { source: state.form.source_location_id || "", dest: "" },
                    };
                    state.form.dest_forward = {
                      ...(state.form.dest_forward || {}),
                      [id]: { delay: 0, start: "", end: "", tz: "Europe/Berlin" },
                    };
                    state.destDraft = "";
                    render();
                  }
                },
              }),
            ]),
            el("ul", { className: "dest-list" }, destList.map((id) =>
              el("li", {}, [
                el("div", { className: "dest-loc-head" }, [
                  el("span", { text: shopLabel(id) }),
                  el("button", {
                    type: "button",
                    text: "Remove",
                    onClick: () => {
                      state.form.destination_shop_ids = destList.filter((x) => x !== id);
                      const next = { ...(state.form.dest_locations || {}) };
                      delete next[id];
                      state.form.dest_locations = next;
                      const forward = { ...(state.form.dest_forward || {}) };
                      delete forward[id];
                      state.form.dest_forward = forward;
                      render();
                    },
                  }),
                ]),
                locationSelect(
                  id,
                  ((state.form.dest_locations || {})[id] || {}).dest || "",
                  (v) => {
                    const row = (state.form.dest_locations || {})[id] || {
                      source: state.form.source_location_id || "",
                      dest: "",
                    };
                    state.form.dest_locations = {
                      ...(state.form.dest_locations || {}),
                      [id]: { ...row, dest: v },
                    };
                  },
                ),
                el("label", { text: "Minutes after paid" }),
                el("input", {
                  type: "number",
                  min: "0",
                  step: "1",
                  value: String(((state.form.dest_forward || {})[id] || {}).delay || 0),
                  onInput: (e) => {
                    const row = (state.form.dest_forward || {})[id] || { delay: 0, start: "", end: "", tz: "Europe/Berlin" };
                    state.form.dest_forward = { ...(state.form.dest_forward || {}), [id]: { ...row, delay: e.target.value } };
                  },
                }),
                el("label", { text: "Transfer window start" }),
                el("input", {
                  type: "time",
                  value: ((state.form.dest_forward || {})[id] || {}).start || "",
                  onInput: (e) => {
                    const row = (state.form.dest_forward || {})[id] || { delay: 0, start: "", end: "", tz: "Europe/Berlin" };
                    state.form.dest_forward = { ...(state.form.dest_forward || {}), [id]: { ...row, start: e.target.value } };
                  },
                }),
                el("label", { text: "Transfer window end" }),
                el("input", {
                  type: "time",
                  value: ((state.form.dest_forward || {})[id] || {}).end || "",
                  onInput: (e) => {
                    const row = (state.form.dest_forward || {})[id] || { delay: 0, start: "", end: "", tz: "Europe/Berlin" };
                    state.form.dest_forward = { ...(state.form.dest_forward || {}), [id]: { ...row, end: e.target.value } };
                  },
                }),
                el("label", { text: "Transfer window timezone" }),
                el("input", {
                  value: ((state.form.dest_forward || {})[id] || {}).tz || "Europe/Berlin",
                  onInput: (e) => {
                    const row = (state.form.dest_forward || {})[id] || { delay: 0, start: "", end: "", tz: "Europe/Berlin" };
                    state.form.dest_forward = { ...(state.form.dest_forward || {}), [id]: { ...row, tz: e.target.value } };
                  },
                }),
              ])
            )),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Vendor ownership" }),
            el("p", {
              className: "hint",
              text: "The source shop keeps every product whose vendor is not assigned. Pick a vendor that already exists on the source shop. A shop can own several vendors. A condition does not choose the shop. On import it adds the extra tags configured for that condition.",
            }),
            ...(state.form.vendor_shops || []).map((row, index) =>
              el("div", { className: "vendor-row" }, [
                el("div", { className: "dest-row" }, [
                  vendorSelect(row.vendor || "", (v) => {
                    const next = [...(state.form.vendor_shops || [])];
                    next[index] = { ...next[index], vendor: v };
                    state.form.vendor_shops = next;
                  }),
                  shopSelect(row.shop_id || "", (v) => {
                    const next = [...(state.form.vendor_shops || [])];
                    next[index] = { ...next[index], shop_id: v };
                    state.form.vendor_shops = next;
                  }, "Shop"),
                  el("button", {
                    type: "button",
                    text: "Remove",
                    onClick: () => {
                      state.form.vendor_shops = (state.form.vendor_shops || []).filter((_, i) => i !== index);
                      render();
                    },
                  }),
                ]),
                ...((row.conditions || []).map((cond, condIndex) =>
                  el("div", { className: "dest-row" }, [
                    el("span", { text: "When" }),
                    el("select", {
                      value: cond.match || "vendor",
                      onChange: (e) => {
                        const next = [...(state.form.vendor_shops || [])];
                        const conditions = [...(next[index].conditions || [])];
                        conditions[condIndex] = { ...conditions[condIndex], match: e.target.value };
                        next[index] = { ...next[index], conditions };
                        state.form.vendor_shops = next;
                      },
                    }, [
                      el("option", { value: "vendor", text: "vendor", selected: (cond.match || "vendor") === "vendor" ? "selected" : undefined }),
                    ]),
                    el("span", { text: "equals" }),
                    el("input", {
                      value: cond.equals || "",
                      placeholder: "Value",
                      onInput: (e) => {
                        const next = [...(state.form.vendor_shops || [])];
                        const conditions = [...(next[index].conditions || [])];
                        conditions[condIndex] = { ...conditions[condIndex], equals: e.target.value };
                        next[index] = { ...next[index], conditions };
                        state.form.vendor_shops = next;
                      },
                    }),
                    el("input", {
                      value: cond.extra_tags_text || "",
                      placeholder: "Extra tags",
                      onInput: (e) => {
                        const next = [...(state.form.vendor_shops || [])];
                        const conditions = [...(next[index].conditions || [])];
                        conditions[condIndex] = { ...conditions[condIndex], extra_tags_text: e.target.value };
                        next[index] = { ...next[index], conditions };
                        state.form.vendor_shops = next;
                      },
                    }),
                    el("button", {
                      type: "button",
                      text: "Remove condition",
                      onClick: () => {
                        const next = [...(state.form.vendor_shops || [])];
                        next[index] = {
                          ...next[index],
                          conditions: (next[index].conditions || []).filter((_, i) => i !== condIndex),
                        };
                        state.form.vendor_shops = next;
                        render();
                      },
                    }),
                  ])
                )),
                el("button", {
                  type: "button",
                  text: "Add condition",
                  onClick: () => {
                    const next = [...(state.form.vendor_shops || [])];
                    next[index] = {
                      ...next[index],
                      conditions: [...(next[index].conditions || []), { match: "vendor", equals: next[index].vendor || "", extra_tags_text: "" }],
                    };
                    state.form.vendor_shops = next;
                    render();
                  },
                }),
              ])
            ),
            el("button", {
              type: "button",
              text: "Add vendor",
              onClick: () => {
                state.form.vendor_shops = [...(state.form.vendor_shops || []), { vendor: "", shop_id: state.form.source_shop_id || "", conditions: [] }];
                render();
              },
            }),
          ]),
          el("div", { className: "form-row checks" }, [
            check("Enabled", state.form.enabled, (v) => { state.form.enabled = v; }),
            check("Inventory sync", state.form.inventory_sync_enabled, (v) => { state.form.inventory_sync_enabled = v; }),
            check("Product sync", state.form.product_sync_enabled, (v) => { state.form.product_sync_enabled = v; }),
            check("Order forwarding", state.form.order_forwarding_enabled, (v) => { state.form.order_forwarding_enabled = v; }),
            check("Match SKU", state.form.match_by_sku, (v) => { state.form.match_by_sku = v; }),
            check("Match barcode", state.form.match_by_barcode, (v) => { state.form.match_by_barcode = v; }),
            check("Create missing", state.form.create_missing_products, (v) => { state.form.create_missing_products = v; }),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Inventory direction" }),
            el("select", {
              value: state.form.inventory_direction,
              onChange: (e) => { state.form.inventory_direction = e.target.value; },
            }, ["two_way", "source_to_dest", "dest_to_source"].map((d) =>
              el("option", { value: d, text: d, selected: d === state.form.inventory_direction ? "selected" : undefined })
            )),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Conflict policy (two_way). Default newest." }),
            el("select", {
              value: state.form.conflict_policy || "newest",
              onChange: (e) => { state.form.conflict_policy = e.target.value; },
            }, ["newest", "source_wins", "dest_wins"].map((d) =>
              el("option", { value: d, text: d, selected: d === (state.form.conflict_policy || "newest") ? "selected" : undefined })
            )),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Warehouse shop (ffhead)" }),
            shopSelect(state.form.warehouse_shop_id || "", (v) => { state.form.warehouse_shop_id = v; }, "Empty uses the source shop"),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Warehouse location id (ffhead / Lager)" }),
            el("input", {
              value: state.form.warehouse_location_id || "",
              placeholder: "Empty uses the source location on the location map",
              onInput: (e) => { state.form.warehouse_location_id = e.target.value; },
            }),
          ]),
          el("div", { className: "form-row" }, [
            el("label", { text: "Product attribute toggles" }),
            el("div", { className: "toggles" }, (state.attributes.length ? state.attributes : Object.keys(state.form.attribute_toggles || {})).map((a) =>
              check(a, !!state.form.attribute_toggles[a], (v) => {
                state.form.attribute_toggles = { ...state.form.attribute_toggles, [a]: v };
              })
            )),
          ]),
          el("div", { className: "actions" }, [
            el("button", { className: "primary", text: "Save connection", onClick: save }),
            state.selectedId
              ? el("button", {
                  text: "Clear",
                  onClick: () => {
                    state.selectedId = "";
                    state.form = emptyForm();
                    render();
                  },
                })
              : null,
          ]),
          state.selectedId
            ? el("div", { className: "actions" }, [
                el("button", { text: "Map SKUs (dry)", onClick: () => runJob("map", true) }),
                el("button", { text: "Map SKU", onClick: () => runJob("map", false) }),
                el("button", { text: "Inventory dry-run", onClick: () => runJob("inventory", true) }),
                el("button", { text: "Sync inventory", onClick: () => runJob("inventory", false) }),
                el("button", { text: "Products dry-run", onClick: () => runJob("products", true) }),
                el("button", { text: "Sync products", onClick: () => runJob("products", false) }),
                el("button", { text: "Forward orders dry", onClick: () => runJob("forward", true) }),
                el("button", { text: "Forward orders", onClick: () => runJob("forward", false) }),
                el("button", { text: "Tracking sync dry", onClick: () => runJob("fulfill", true) }),
                el("button", { text: "Sync tracking", onClick: () => runJob("fulfill", false) }),
              ])
            : null,
        ]),
        el("table", { className: "table" }, [
          el("thead", {}, [
            el("tr", {}, ["Name", "Source", "Destinations", "Inv", "Prod", "Orders", ""].map((t) => el("th", { text: t }))),
          ]),
          el("tbody", {}, state.connections.map((c) =>
            el("tr", {}, [
              el("td", { text: c.name }),
              el("td", { text: shopLabel(c.source_shop_id) }),
              el("td", { text: (c.destination_shop_ids || []).map(shopLabel).join(", ") || "—" }),
              el("td", { text: c.inventory_sync_enabled ? c.inventory_direction : "off" }),
              el("td", { text: c.product_sync_enabled ? "on" : "off" }),
              el("td", { text: c.order_forwarding_enabled ? "on" : "off" }),
              el("td", {}, [
                el("button", { text: "Edit", onClick: () => edit(c) }),
                el("button", { text: "Delete", onClick: () => remove(c.id) }),
              ]),
            ])
          )),
        ]),
      ])
    );
  }

  function check(label, checked, onChange) {
    return el("label", { className: "check" }, [
      el("input", {
        type: "checkbox",
        checked,
        onChange: (e) => {
          onChange(e.target.checked);
          render();
        },
      }),
      el("span", { text: label }),
    ]);
  }

  refresh();
}
