package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Digger-GmbH/govel-syncio/src/syncio"
)

func TestProductListHTTPMapsOneAndRefusesVendorBulk(t *testing.T) {
	var patches []string
	shopifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []syncio.ShopifyProduct{
					{ID: 1, Title: "Owned", Vendor: "Alpha", Variants: []syncio.ShopifyVariant{{ID: 11, SKU: "OWN", Price: "5"}}},
					{ID: 2, Title: "Kept", Vendor: "Source", Variants: []syncio.ShopifyVariant{{ID: 12, SKU: "KEEP", Price: "5"}}},
				},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []syncio.ShopifyProduct{
					{ID: 3, Title: "Owned", Vendor: "Alpha", Variants: []syncio.ShopifyVariant{{ID: 22, SKU: "OWN"}}},
					{ID: 4, Title: "Kept", Vendor: "Source", Variants: []syncio.ShopifyVariant{{ID: 23, SKU: "KEEP"}}},
				},
			})
		case r.Method == http.MethodPatch:
			patches = append(patches, r.URL.Path)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer shopifySrv.Close()

	store, err := syncio.NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(syncio.Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, ProductSyncEnabled: true, MatchBySKU: true,
		AttributeToggles: map[string]bool{"title": true},
		VendorShops: []syncio.VendorShop{
			{Vendor: "Alpha", ShopID: "dest"},
			{Vendor: "Source", ShopID: "src"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &syncio.Engine{Store: store, Shopify: syncio.NewShopifyClient(shopifySrv.URL)}
	h := NewHTTPServer(store, engine, engine.Shopify, "")

	listReq := httptest.NewRequest(http.MethodGet, "/api/products?connection_id="+conn.ID+"&destination_shop_id=dest", nil)
	listRec := httptest.NewRecorder()
	h.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list %d %s", listRec.Code, listRec.Body.String())
	}
	var listed struct {
		Products []syncio.ProductListRow `json:"products"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Products) != 2 {
		t.Fatalf("products %+v", listed.Products)
	}

	bulkBody, _ := json.Marshal(map[string]string{
		"connection_id": conn.ID, "destination_shop_id": "dest", "vendor": "Source",
	})
	bulkReq := httptest.NewRequest(http.MethodPost, "/api/products/vendor-sync", bytes.NewReader(bulkBody))
	bulkReq.Header.Set("X-Govel-Groups", "admin")
	bulkRec := httptest.NewRecorder()
	h.ServeHTTP(bulkRec, bulkReq)
	if bulkRec.Code != http.StatusBadRequest {
		t.Fatalf("vendor sync %d %s", bulkRec.Code, bulkRec.Body.String())
	}
	if len(patches) != 0 || len(store.ListMappings(conn.ID, "dest")) != 0 {
		t.Fatalf("vendor bulk wrote patches=%v mappings=%d", patches, len(store.ListMappings(conn.ID, "dest")))
	}

	mapBody, _ := json.Marshal(map[string]string{
		"connection_id": conn.ID, "destination_shop_id": "dest", "source_product_id": "1",
	})
	mapReq := httptest.NewRequest(http.MethodPost, "/api/products/map", bytes.NewReader(mapBody))
	mapReq.Header.Set("X-Govel-Groups", "admin")
	mapRec := httptest.NewRecorder()
	h.ServeHTTP(mapRec, mapReq)
	if mapRec.Code != http.StatusOK {
		t.Fatalf("map %d %s", mapRec.Code, mapRec.Body.String())
	}
	links := store.ListMappings(conn.ID, "dest")
	if len(links) != 1 || links[0].SourceProductID != "1" {
		t.Fatalf("mappings %+v", links)
	}
}
