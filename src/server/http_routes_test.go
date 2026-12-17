package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Digger-GmbH/govel-syncio/src/syncio"
)

func degradedServer(t *testing.T) *HTTPServer {
	t.Helper()
	store := syncio.NewDegradedStore()
	engine := &syncio.Engine{Store: store, SyncDisabled: syncio.ErrDatabaseNotConfigured.Error()}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "admin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admin", "ping.js"), []byte("/*ping*/"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := NewHTTPServer(store, engine, nil, dir)
	h.StoreMode = syncio.StoreModeDegraded
	return h
}

func TestRootAndPrefixedHTMLWhenDegraded(t *testing.T) {
	h := degradedServer(t)
	for _, path := range []string{"/", "/plugins/govelSyncio", "/plugins/govelSyncio/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d body %s", path, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("%s content-type %q", path, ct)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `id="syncio-degraded"`) || !strings.Contains(body, "Database is not configured") {
			t.Fatalf("%s missing banner: %s", path, body)
		}
		if !strings.Contains(body, `id="app"`) {
			t.Fatalf("%s missing app mount", path)
		}
	}
}

func TestStaticAssetsBothPrefixes(t *testing.T) {
	h := degradedServer(t)
	for _, path := range []string{"/assets/admin/ping.js", "/plugins/govelSyncio/assets/admin/ping.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d", path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "ping") {
			t.Fatalf("%s body %q", path, rec.Body.String())
		}
	}
}

func TestLocationsRequireShopAndProxyConnector(t *testing.T) {
	var calls int
	var gotShop string
	shopifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/locations" {
			http.NotFound(w, r)
			return
		}
		gotShop = r.URL.Query().Get("govel_shop_id")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"locations":[{"ID":15,"Name":"Lager","Active":true,"Primary":true}]}`))
	}))
	defer shopifySrv.Close()

	store := syncio.NewDegradedStore()
	engine := &syncio.Engine{Store: store, SyncDisabled: syncio.ErrDatabaseNotConfigured.Error()}
	h := NewHTTPServer(store, engine, syncio.NewShopifyClient(shopifySrv.URL), "")

	missing := httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	missingRec := httptest.NewRecorder()
	h.ServeHTTP(missingRec, missing)
	if missingRec.Code != http.StatusBadRequest {
		t.Fatalf("missing shop status %d %s", missingRec.Code, missingRec.Body.String())
	}
	if calls != 0 {
		t.Fatal("missing shop id called the connector")
	}

	req := httptest.NewRequest(http.MethodGet, "/plugins/govelSyncio/api/locations?govel_shop_id=shop-ffhead", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if gotShop != "shop-ffhead" || calls != 1 {
		t.Fatalf("connector calls=%d shop=%s", calls, gotShop)
	}
	var body struct {
		Locations []syncio.ShopifyLocation `json:"locations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Locations) != 1 || body.Locations[0].ID != "15" || body.Locations[0].Name != "Lager" {
		t.Fatalf("body=%s", rec.Body.String())
	}
}

func TestVendorsRequireShopAndListSourceProducts(t *testing.T) {
	var calls int
	var gotShop string
	shopifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/products" {
			http.NotFound(w, r)
			return
		}
		gotShop = r.URL.Query().Get("govel_shop_id")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"products":[{"Vendor":"Alpha"},{"Vendor":"Beta"}]}`))
	}))
	defer shopifySrv.Close()

	store := syncio.NewDegradedStore()
	engine := &syncio.Engine{Store: store}
	h := NewHTTPServer(store, engine, syncio.NewShopifyClient(shopifySrv.URL), "")

	missing := httptest.NewRequest(http.MethodGet, "/api/vendors", nil)
	missingRec := httptest.NewRecorder()
	h.ServeHTTP(missingRec, missing)
	if missingRec.Code != http.StatusBadRequest {
		t.Fatalf("missing shop status %d %s", missingRec.Code, missingRec.Body.String())
	}
	if calls != 0 {
		t.Fatal("missing shop id called the connector")
	}

	req := httptest.NewRequest(http.MethodGet, "/plugins/govelSyncio/api/vendors?govel_shop_id=shop-src", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if gotShop != "shop-src" || calls != 1 {
		t.Fatalf("connector calls=%d shop=%s", calls, gotShop)
	}
	if !strings.Contains(rec.Body.String(), `"Alpha"`) || !strings.Contains(rec.Body.String(), `"Beta"`) {
		t.Fatalf("body %s", rec.Body.String())
	}
}

func TestShopsListUsesConnectorJSON(t *testing.T) {
	shopifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/shops" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"shops":[{"id":"shop-1","name":"FF Head","shop_domain":"ffhead.myshopify.com","enabled":true}]}`))
	}))
	defer shopifySrv.Close()

	store := syncio.NewDegradedStore()
	engine := &syncio.Engine{Store: store}
	h := NewHTTPServer(store, engine, syncio.NewShopifyClient(shopifySrv.URL), "")
	req := httptest.NewRequest(http.MethodGet, "/plugins/govelSyncio/api/shops", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"id":"shop-1"`) {
		t.Fatalf("body %s", rec.Body.String())
	}

	down := NewHTTPServer(store, engine, syncio.NewShopifyClient("http://127.0.0.1:1"), "")
	downReq := httptest.NewRequest(http.MethodGet, "/api/shops", nil)
	downRec := httptest.NewRecorder()
	down.ServeHTTP(downRec, downReq)
	if downRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("down status %d %s", downRec.Code, downRec.Body.String())
	}
	if ct := downRec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("down content-type %q", ct)
	}
	if !strings.Contains(downRec.Body.String(), `"error"`) {
		t.Fatalf("down body %s", downRec.Body.String())
	}
}

func TestHealth200WithoutDatabase(t *testing.T) {
	h := degradedServer(t)
	for _, path := range []string{"/api/health", "/plugins/govelSyncio/api/health"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d %s", path, rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["status"] != "degraded" || body["sync"] != "disabled" || body["store"] != syncio.StoreModeDegraded {
			t.Fatalf("%s %+v", path, body)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"degraded":true`) {
		t.Fatalf("dashboard body %s", rec.Body.String())
	}
}

func TestSyncJobsRefusedWhenDegraded(t *testing.T) {
	h := degradedServer(t)
	req := httptest.NewRequest(http.MethodPost, "/plugins/govelSyncio/api/jobs/scheduled", bytes.NewBufferString(`{}`))
	req.Header.Set("X-Govel-Groups", "admin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "no Postgres DSN") {
		t.Fatalf("body %s", rec.Body.String())
	}

	create := httptest.NewRequest(http.MethodPost, "/api/connections", bytes.NewBufferString(`{"name":"x","source_shop_id":"s"}`))
	create.Header.Set("X-Govel-Groups", "admin")
	crec := httptest.NewRecorder()
	h.ServeHTTP(crec, create)
	if crec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create %d %s", crec.Code, crec.Body.String())
	}
	if len(h.Store.List()) != 0 {
		t.Fatal("degraded store persisted a connection")
	}
}
