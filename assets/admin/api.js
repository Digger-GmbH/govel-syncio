let csrfTokenPromise = null;

function readCsrfToken(doc) {
  const meta = doc.querySelector('meta[name="csrf-token"]');
  if (meta && meta.content) return meta.content.trim();
  const el = doc.querySelector("[data-csrf-token]");
  if (el && el.dataset && el.dataset.csrfToken) return el.dataset.csrfToken.trim();
  if (el && el.getAttribute) {
    const attr = el.getAttribute("data-csrf-token");
    if (attr) return attr.trim();
  }
  return "";
}

// The host CSRF cookie is HttpOnly. The masked token is on the intra shell
// (and on this document when the widget is embedded in that shell).
function loadCsrfToken() {
  const local = typeof document !== "undefined" ? readCsrfToken(document) : "";
  if (local) return Promise.resolve(local);
  if (typeof window !== "undefined" && window.__GOVEL_CSRF_TOKEN__) {
    return Promise.resolve(String(window.__GOVEL_CSRF_TOKEN__).trim());
  }
  if (!csrfTokenPromise) {
    csrfTokenPromise = fetch("/intra/", { credentials: "same-origin" })
      .then((res) => (res.ok ? res.text() : ""))
      .then((html) => {
        if (!html || typeof DOMParser === "undefined") return "";
        return readCsrfToken(new DOMParser().parseFromString(html, "text/html"));
      })
      .then((token) => {
        if (!token) csrfTokenPromise = null;
        return token || "";
      })
      .catch(() => {
        csrfTokenPromise = null;
        return "";
      });
  }
  return csrfTokenPromise;
}

export function createApi(apiBase = "") {
  const base = apiBase.replace(/\/$/, "");

  async function request(path, options = {}) {
    const { headers: optionHeaders, ...rest } = options;
    const headers = {
      "Content-Type": "application/json",
      ...(optionHeaders || {}),
    };
    const csrf = await loadCsrfToken();
    if (csrf) headers["X-CSRF-Token"] = csrf;
    const res = await fetch(`${base}${path}`, {
      credentials: "same-origin",
      ...rest,
      headers,
    });
    const raw = await res.text();
    let data = {};
    if (raw) {
      try {
        data = JSON.parse(raw);
      } catch {
        data = {};
      }
    }
    if (!res.ok) {
      const message =
        (typeof data.error === "string" && data.error) ||
        (raw && raw.trim().slice(0, 240)) ||
        res.statusText ||
        "request failed";
      throw new Error(message);
    }
    return data;
  }

  return {
    listShops: () => request("/api/shops"),
    listLocations: (govelShopId) =>
      request(`/api/locations?govel_shop_id=${encodeURIComponent(govelShopId || "")}`),
    listVendors: (govelShopId) =>
      request(`/api/vendors?govel_shop_id=${encodeURIComponent(govelShopId || "")}`),
    listAttributes: () => request("/api/attributes"),
    listConnections: () => request("/api/connections"),
    getDashboard: () => request("/api/dashboard"),
    upsertConnection: (body) =>
      request("/api/connections", { method: "POST", body: JSON.stringify(body) }),
    deleteConnection: (id) => request(`/api/connections/${id}`, { method: "DELETE" }),
    getAttributes: (id) => request(`/api/connections/${id}/attributes`),
    setAttributes: (id, toggles) =>
      request(`/api/connections/${id}/attributes`, {
        method: "PUT",
        body: JSON.stringify({ toggles }),
      }),
    listMappings: (connectionId) =>
      request(`/api/mappings?connection_id=${encodeURIComponent(connectionId || "")}`),
    mapProducts: (body) =>
      request("/api/jobs/map-products", { method: "POST", body: JSON.stringify(body) }),
    syncInventory: (body) =>
      request("/api/jobs/sync-inventory", { method: "POST", body: JSON.stringify(body) }),
    syncProducts: (body) =>
      request("/api/jobs/sync-products", { method: "POST", body: JSON.stringify(body) }),
    forwardOrders: (body) =>
      request("/api/jobs/forward-orders", { method: "POST", body: JSON.stringify(body) }),
    syncFulfillments: (body) =>
      request("/api/jobs/sync-fulfillments", { method: "POST", body: JSON.stringify(body) }),
    listOrderMappings: (connectionId) =>
      request(`/api/order-mappings?connection_id=${encodeURIComponent(connectionId || "")}`),
    listProducts: (connectionId, destinationShopId) =>
      request(
        `/api/products?connection_id=${encodeURIComponent(connectionId || "")}&destination_shop_id=${encodeURIComponent(destinationShopId || "")}`
      ),
    mapOneProduct: (body) =>
      request("/api/products/map", { method: "POST", body: JSON.stringify(body) }),
    syncOneProduct: (body) =>
      request("/api/products/sync", { method: "POST", body: JSON.stringify(body) }),
    checkVendorMapping: (body) =>
      request("/api/products/vendor-check", { method: "POST", body: JSON.stringify(body) }),
    mapVendor: (body) =>
      request("/api/products/vendor-map", { method: "POST", body: JSON.stringify(body) }),
    syncVendor: (body) =>
      request("/api/products/vendor-sync", { method: "POST", body: JSON.stringify(body) }),
  };
}

export function el(tag, attrs = {}, children = []) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "className") node.className = v;
    else if (k === "text") node.textContent = v;
    else if (k === "checked") node.checked = !!v;
    else if (k === "value") node.value = v;
    else if (k === "html") node.innerHTML = v;
    else if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2).toLowerCase(), v);
    else if (v !== undefined && v !== null) node.setAttribute(k, v);
  }
  for (const child of [].concat(children)) {
    if (child == null || child === false) continue;
    node.append(child.nodeType ? child : document.createTextNode(String(child)));
  }
  return node;
}

export function formatTs(value) {
  if (!value) return "—";
  try {
    return new Date(value).toLocaleString();
  } catch {
    return String(value);
  }
}
