package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Digger-GmbH/govel-syncio/src/syncio"
)

type HTTPServer struct {
	Store   *syncio.Store
	Engine  *syncio.Engine
	Shopify *syncio.ShopifyClient
	Mux     *http.ServeMux
	// StoreMode is postgres, json, or degraded. Empty means the caller did not say.
	StoreMode string
	// inventory keeps the latest inventory job off the browser request.
	// The click returns JSON immediately; the page polls for the result.
	inventory inventoryJobs
}

func (h *HTTPServer) syncDisabled() string {
	if h == nil || h.Engine == nil {
		return ""
	}
	return strings.TrimSpace(h.Engine.SyncDisabled)
}

func NewHTTPServer(store *syncio.Store, engine *syncio.Engine, shopify *syncio.ShopifyClient, staticDir string) *HTTPServer {
	h := &HTTPServer{Store: store, Engine: engine, Shopify: shopify, Mux: http.NewServeMux()}
	h.Mux.HandleFunc("/api/health", h.handleHealth)
	h.Mux.HandleFunc("/api/dashboard", h.handleDashboard)
	h.Mux.HandleFunc("/api/attributes", h.handleAttributes)
	h.Mux.HandleFunc("/api/shops", h.handleShops)
	h.Mux.HandleFunc("/api/locations", h.handleLocations)
	h.Mux.HandleFunc("/api/vendors", h.handleVendors)
	h.Mux.HandleFunc("/api/connections", h.handleConnections)
	h.Mux.HandleFunc("/api/connections/", h.handleConnectionByID)
	h.Mux.HandleFunc("/api/mappings", h.handleMappings)
	h.Mux.HandleFunc("/api/cursors", h.handleCursors)
	h.Mux.HandleFunc("/api/jobs/map-products", h.handleMapProducts)
	h.Mux.HandleFunc("/api/jobs/scheduled", h.handleScheduled)
	h.Mux.HandleFunc("/api/webhooks/shopify", h.handleWebhook)
	h.Mux.HandleFunc("/api/jobs/sync-inventory", h.handleSyncInventory)
	h.Mux.HandleFunc("/api/jobs/sync-products", h.handleSyncProducts)
	h.Mux.HandleFunc("/api/jobs/forward-orders", h.handleForwardOrders)
	h.Mux.HandleFunc("/api/jobs/sync-fulfillments", h.handleSyncFulfillments)
	h.Mux.HandleFunc("/api/order-mappings", h.handleOrderMappings)
	h.Mux.HandleFunc("/api/products", h.handleProductList)
	h.Mux.HandleFunc("/api/products/map", h.handleMapOneProduct)
	h.Mux.HandleFunc("/api/products/sync", h.handleSyncOneProduct)
	h.Mux.HandleFunc("/api/products/vendor-check", h.handleVendorMappingCheck)
	h.Mux.HandleFunc("/api/products/vendor-map", h.handleMapVendor)
	h.Mux.HandleFunc("/api/products/vendor-sync", h.handleSyncVendor)
	if staticDir != "" {
		fs := http.FileServer(http.Dir(staticDir))
		h.Mux.Handle("/assets/", http.StripPrefix("/assets/", fs))
		h.Mux.HandleFunc("/", h.handleIndex)
	}
	return h
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// bothMatchFlagsOff is true only when the JSON sets both flags to false.
// Omitted flags are not a rejection; a new connection defaults to both on.
func bothMatchFlagsOff(raw []byte) bool {
	var probe struct {
		MatchBySKU     *bool `json:"match_by_sku"`
		MatchByBarcode *bool `json:"match_by_barcode"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	return probe.MatchBySKU != nil && probe.MatchByBarcode != nil && !*probe.MatchBySKU && !*probe.MatchByBarcode
}

func vendorShopsJSON(rows []syncio.VendorShop) []syncio.VendorShop {
	if rows == nil {
		return []syncio.VendorShop{}
	}
	return rows
}

func connJSON(c syncio.Connection) map[string]any {
	toggles := c.AttributeToggles
	if toggles == nil {
		toggles = syncio.DefaultAttributeToggles()
	}
	return map[string]any{
		"id":                       c.ID,
		"name":                     c.Name,
		"source_shop_id":           c.SourceShopID,
		"destination_shop_ids":     c.DestinationShopIDs,
		"destinations":             c.Destinations,
		"enabled":                  c.Enabled,
		"inventory_sync_enabled":   c.InventorySyncEnabled,
		"product_sync_enabled":     c.ProductSyncEnabled,
		"order_forwarding_enabled": c.OrderForwardingEnabled,
		"inventory_direction":      c.InventoryDirection,
		"conflict_policy":          c.ConflictPolicy,
		"location_links":           c.LocationLinks,
		"warehouse_shop_id":        c.WarehouseShopID,
		"warehouse_location_id":    c.WarehouseLocationID,
		"match_by_sku":             c.MatchBySKU,
		"match_by_barcode":         c.MatchByBarcode,
		"create_missing_products":  c.CreateMissingProducts,
		"vendor_shops":             vendorShopsJSON(c.VendorShops),
		"attribute_toggles":        toggles,
	}
}

func (h *HTTPServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// 200 without a database so the host proxy can reach the process while degraded.
	body := map[string]string{"status": "ok", "sync": "enabled"}
	if mode := strings.TrimSpace(h.StoreMode); mode != "" {
		body["store"] = mode
	}
	if detail := h.syncDisabled(); detail != "" {
		body["status"] = "degraded"
		body["sync"] = "disabled"
		body["store"] = syncio.StoreModeDegraded
		body["detail"] = detail
	}
	writeJSON(w, http.StatusOK, body)
}

// handleDashboard returns a Space-facing overview: connections, mapping counts, last sync hints.
func (h *HTTPServer) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	conns := h.Store.List()
	rows := make([]map[string]any, 0, len(conns))
	enabled := 0
	totalMappings := 0
	totalOrders := 0

	for _, c := range conns {
		if c.Enabled {
			enabled++
		}
		maps := h.Store.ListMappings(c.ID, "")
		omaps := h.Store.ListOrderMappings(c.ID, "")
		totalMappings += len(maps)
		totalOrders += len(omaps)

		var lastProductSync *string
		for _, m := range maps {
			if m.LastSyncedAt == nil {
				continue
			}
			ts := m.LastSyncedAt.UTC().Format(time.RFC3339)
			if lastProductSync == nil || ts > *lastProductSync {
				lastProductSync = &ts
			}
		}
		var lastFulfillmentSync *string
		for _, m := range omaps {
			if m.LastFulfillmentSync == nil {
				continue
			}
			ts := m.LastFulfillmentSync.UTC().Format(time.RFC3339)
			if lastFulfillmentSync == nil || ts > *lastFulfillmentSync {
				lastFulfillmentSync = &ts
			}
		}

		row := connJSON(c)
		row["product_mapping_count"] = len(maps)
		row["order_mapping_count"] = len(omaps)
		row["last_product_sync_at"] = lastProductSync
		row["last_fulfillment_sync_at"] = lastFulfillmentSync
		row["cursors"] = h.Store.ListCursors(c.ID)
		rows = append(rows, row)
	}

	payload := map[string]any{
		"summary": map[string]any{
			"connection_count":      len(conns),
			"enabled_count":         enabled,
			"product_mapping_count": totalMappings,
			"order_mapping_count":   totalOrders,
		},
		"connections": rows,
	}
	if detail := h.syncDisabled(); detail != "" {
		payload["degraded"] = true
		payload["detail"] = detail
	}
	writeJSON(w, http.StatusOK, payload)
}

func (h *HTTPServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	// Served via Govel plugin proxy at /plugins/govelSyncio/ (prefix stripped).
	// Browser must call APIs under /plugins/govelSyncio/api/… — empty apiBase
	// would hit host /api/… and fail. Prefer public AdminUI assets when present
	// (same files AdminUIAction copies); fall back to plugin-served /assets/.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(connectionsPage(h.syncDisabled())))
}

func connectionsPage(degradedDetail string) string {
	banner := ""
	if degradedDetail != "" {
		banner = `<div id="syncio-degraded" role="status" style="margin:16px;padding:14px 16px;background:#fff4d6;border:1px solid #e0b000;border-radius:8px;color:#3d3200;font:15px/1.45 sans-serif">
<strong>Database is not configured.</strong> This page is up, but connections are not saved and sync jobs will not run.
Set <code>DATABASE_URL</code> or <code>PG_DATABASE_URL</code> on the govelSyncio plugin environment (Admin → Plugins → govelSyncio → env).
<code>SYNCIO_ALLOW_JSON_STORE=1</code> is local-only and is not used here.
<div style="margin-top:8px">` + templateEscape(degradedDetail) + `</div>
</div>`
	}
	return `<!doctype html>
<html><head><meta charset="utf-8"/><title>Syncio Connections</title>
<link rel="stylesheet" href="/public/plugins/govelSyncio/assets/admin/govel-syncio-admin.css"/>
<link rel="stylesheet" href="/assets/admin/govel-syncio-admin.css"/>
</head><body>
` + banner + `<div id="app"></div>
<script type="module">
const PUBLIC = "/public/plugins/govelSyncio/assets/admin/connections.js?v=0.3.19";
const LOCAL = "/assets/admin/connections.js?v=0.3.19";
const opts = { apiBase: "/plugins/govelSyncio" };
async function boot() {
  try {
    const mod = await import(PUBLIC);
    mod.mount(document.getElementById("app"), opts);
  } catch (e) {
    const mod = await import(LOCAL);
    mod.mount(document.getElementById("app"), opts);
  }
}
boot();
</script>
</body></html>`
}

func templateEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func (h *HTTPServer) handleAttributes(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attributes": syncio.DefaultProductAttributes})
}

func (h *HTTPServer) handleShops(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	shops, err := h.Shopify.ListShops(r.Context())
	if err != nil {
		// 502 is reserved for the host proxy: it replaces that status with the
		// Govel 503 HTML page. An upstream shopify failure must stay JSON.
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"shops": shops})
}

// handleLocations proxies govel-shopify GET /api/locations for one connected shop.
// The shop id is required so a missing selection cannot fall through to another shop.
func (h *HTTPServer) handleLocations(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	shopID := strings.TrimSpace(r.URL.Query().Get("govel_shop_id"))
	if shopID == "" {
		writeErr(w, http.StatusBadRequest, "govel_shop_id required")
		return
	}
	if h.Shopify == nil {
		writeErr(w, http.StatusServiceUnavailable, "govel-shopify client is not configured")
		return
	}
	locs, err := h.Shopify.ListLocations(r.Context(), shopID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if locs == nil {
		locs = []syncio.ShopifyLocation{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"locations": locs})
}

// handleVendors lists the product vendors that already exist on the source shop.
func (h *HTTPServer) handleVendors(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	shopID := strings.TrimSpace(r.URL.Query().Get("govel_shop_id"))
	if shopID == "" {
		writeErr(w, http.StatusBadRequest, "govel_shop_id required")
		return
	}
	if h.Shopify == nil {
		writeErr(w, http.StatusServiceUnavailable, "govel-shopify client is not configured")
		return
	}
	vendors, err := h.Shopify.ListVendors(r.Context(), shopID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if vendors == nil {
		vendors = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"vendors": vendors})
}

func (h *HTTPServer) handleConnections(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		list := h.Store.List()
		out := make([]map[string]any, 0, len(list))
		for _, c := range list {
			out = append(out, connJSON(c))
		}
		writeJSON(w, http.StatusOK, map[string]any{"connections": out})
	case http.MethodPost:
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if bothMatchFlagsOff(raw) {
			writeErr(w, http.StatusBadRequest, "match_by_sku or match_by_barcode must be on")
			return
		}
		var body syncio.Connection
		if err := json.Unmarshal(raw, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		saved, err := h.Store.Upsert(body)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, connJSON(saved))
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPServer) handleConnectionByID(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/connections/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusBadRequest, "missing id")
		return
	}
	id := parts[0]
	if len(parts) == 2 && parts[1] == "attributes" {
		h.handleConnectionAttributes(w, r, id)
		return
	}
	switch r.Method {
	case http.MethodGet:
		c, ok := h.Store.Get(id)
		if !ok {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		writeJSON(w, http.StatusOK, connJSON(c))
	case http.MethodDelete:
		if !h.Store.Delete(id) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPServer) handleConnectionAttributes(w http.ResponseWriter, r *http.Request, id string) {
	c, ok := h.Store.Get(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"connection_id": id, "toggles": c.AttributeToggles})
	case http.MethodPut, http.MethodPost:
		var body struct {
			Toggles map[string]bool `json:"toggles"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if body.Toggles == nil {
			writeErr(w, http.StatusBadRequest, "toggles required")
			return
		}
		c.AttributeToggles = body.Toggles
		saved, err := h.Store.Upsert(c)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"connection_id": id, "toggles": saved.AttributeToggles})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPServer) handleMappings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method == http.MethodPost {
		var body syncio.ProductMapping
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if body.MatchKind == "" {
			body.MatchKind = "manual"
		}
		saved, err := h.Store.UpsertMapping(body)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, saved)
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	list := h.Store.ListMappings(q.Get("connection_id"), q.Get("destination_shop_id"))
	writeJSON(w, http.StatusOK, map[string]any{"mappings": list})
}

func (h *HTTPServer) handleCursors(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	list := h.Store.ListCursors(r.URL.Query().Get("connection_id"))
	writeJSON(w, http.StatusOK, map[string]any{"cursors": list})
}

func (h *HTTPServer) handleScheduled(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	report := h.Engine.RunScheduled(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ran": len(report), "connections": report})
}

func (h *HTTPServer) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Topic       string `json:"topic"`
		GovelShopID string `json:"govel_shop_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	n, err := h.Engine.HandleShopifyWebhook(r.Context(), body.Topic, body.GovelShopID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ran": n})
}

func (h *HTTPServer) handleMapProducts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ConnectionID      string `json:"connection_id"`
		DestinationShopID string `json:"destination_shop_id"`
		DryRun            bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.MapProductsBySku(r.Context(), body.ConnectionID, body.DestinationShopID, body.DryRun)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPServer) handleSyncInventory(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method == http.MethodGet {
		h.writeInventoryStatus(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ConnectionID string `json:"connection_id"`
		DryRun       bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.TrimSpace(body.ConnectionID) == "" {
		writeErr(w, http.StatusBadRequest, "connection_id is required")
		return
	}
	if h.Engine == nil {
		writeErr(w, http.StatusServiceUnavailable, "sync engine is not configured")
		return
	}
	// Answer before the sync finishes. A full inventory pass over hundreds of
	// mappings outlives the edge proxy, which then replaces this response with
	// its HTML error page (<!DOCTYPE html> <!--[if lt IE 7]>).
	h.startInventory(body.ConnectionID, body.DryRun)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":        "running",
		"connection_id": body.ConnectionID,
		"dry_run":       body.DryRun,
	})
}

func (h *HTTPServer) handleSyncProducts(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ConnectionID string `json:"connection_id"`
		DryRun       bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.SyncProducts(r.Context(), body.ConnectionID, body.DryRun)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPServer) handleOrderMappings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	list := h.Store.ListOrderMappings(q.Get("connection_id"), q.Get("destination_shop_id"))
	writeJSON(w, http.StatusOK, map[string]any{"mappings": list})
}

func (h *HTTPServer) handleForwardOrders(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ConnectionID string `json:"connection_id"`
		DryRun       bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.ForwardOrders(r.Context(), body.ConnectionID, body.DryRun)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type productActionBody struct {
	ConnectionID      string `json:"connection_id"`
	DestinationShopID string `json:"destination_shop_id"`
	SourceProductID   string `json:"source_product_id"`
	Vendor            string `json:"vendor"`
}

func readProductAction(r *http.Request) (productActionBody, error) {
	var body productActionBody
	err := json.NewDecoder(r.Body).Decode(&body)
	return body, err
}

func (h *HTTPServer) handleProductList(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	rows, err := h.Engine.ListProducts(r.Context(), q.Get("connection_id"), q.Get("destination_shop_id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if rows == nil {
		rows = []syncio.ProductListRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"products": rows})
}

func (h *HTTPServer) handleMapOneProduct(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	body, err := readProductAction(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.MapOneProduct(r.Context(), body.ConnectionID, body.DestinationShopID, body.SourceProductID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPServer) handleSyncOneProduct(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	body, err := readProductAction(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.SyncOneProduct(r.Context(), body.ConnectionID, body.DestinationShopID, body.SourceProductID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPServer) handleVendorMappingCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	body, err := readProductAction(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	check, err := h.Engine.CheckVendorMapping(r.Context(), body.ConnectionID, body.DestinationShopID, body.Vendor)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, check)
}

func (h *HTTPServer) handleMapVendor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	body, err := readProductAction(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.MapVendor(r.Context(), body.ConnectionID, body.DestinationShopID, body.Vendor)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPServer) handleSyncVendor(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	body, err := readProductAction(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.SyncVendor(r.Context(), body.ConnectionID, body.DestinationShopID, body.Vendor)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *HTTPServer) handleSyncFulfillments(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
		return
	}
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ConnectionID string `json:"connection_id"`
		DryRun       bool   `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := h.Engine.SyncFulfillments(r.Context(), body.ConnectionID, body.DryRun)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
