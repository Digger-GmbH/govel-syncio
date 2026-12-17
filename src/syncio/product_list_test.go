package syncio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestListProductsShowsStatusAndMapping(t *testing.T) {
	var writes int
	var destReads int
	srv := productListServer(t, &writes, &destReads)
	defer srv.Close()

	store, conn := productListStore(t)
	synced := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		MatchKey: "own", MatchKind: "sku",
		SourceProductID: "1", SourceVariantID: "11",
		DestProductID: "3", DestVariantID: "22",
		LastSyncedAt: &synced,
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	rows, err := engine.ListProducts(context.Background(), conn.ID, "dest")
	if err != nil {
		t.Fatal(err)
	}
	if writes != 0 || destReads != 0 {
		t.Fatalf("list wrote %d and read dest %d times", writes, destReads)
	}
	byTitle := map[string]ProductListRow{}
	for _, row := range rows {
		byTitle[row.Title] = row
	}
	owned := byTitle["Owned"]
	if owned.SyncStatus != productStatusSynced || !strings.Contains(owned.Mapping, "3") || owned.DestProductID != "3" {
		t.Fatalf("owned row %+v", owned)
	}
	fresh := byTitle["Fresh"]
	if fresh.SyncStatus != productStatusUnmapped || fresh.Mapping != "Not mapped" {
		t.Fatalf("fresh row %+v", fresh)
	}
	kept := byTitle["Kept"]
	if kept.SyncStatus != productStatusExcluded || kept.Mapping != "Stays on the source" {
		t.Fatalf("kept row %+v", kept)
	}
}

func TestMapAndSyncOneProductLeavesTheOthers(t *testing.T) {
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.product_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "src":
			writeProductCatalog(w)
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{
					{ID: 3, Title: "Owned", Vendor: "Alpha", Variants: []ShopifyVariant{{ID: 22, SKU: "OWN"}}},
					{ID: 4, Title: "Fresh", Vendor: "Beta", Variants: []ShopifyVariant{{ID: 24, SKU: "NEW"}}},
					{ID: 7, Title: "Kept", Vendor: "Source", Variants: []ShopifyVariant{{ID: 23, SKU: "KEEP"}}},
				},
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/products/"):
			writes = append(writes, r.URL.Path)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, conn := productListStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	mapped, err := engine.MapOneProduct(context.Background(), conn.ID, "dest", "1")
	if err != nil {
		t.Fatal(err)
	}
	if mapped.Applied != 1 {
		t.Fatalf("map %+v", mapped)
	}
	links := store.ListMappings(conn.ID, "dest")
	if len(links) != 1 || links[0].SourceProductID != "1" || links[0].DestProductID != "3" || links[0].MatchKey != "own" {
		t.Fatalf("mappings %+v", links)
	}

	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		MatchKey: "new", MatchKind: "sku",
		SourceProductID: "6", SourceVariantID: "14",
		DestProductID: "4", DestVariantID: "24",
	}); err != nil {
		t.Fatal(err)
	}
	synced, err := engine.SyncOneProduct(context.Background(), conn.ID, "dest", "1")
	if err != nil {
		t.Fatal(err)
	}
	if synced.Applied != 1 || len(writes) != 1 || writes[0] != "/api/products/3" {
		t.Fatalf("sync %+v writes %v", synced, writes)
	}
	for _, link := range store.ListMappings(conn.ID, "dest") {
		if link.SourceProductID == "6" && link.LastSyncedAt != nil {
			t.Fatalf("the other product was synced: %+v", link)
		}
		if link.SourceProductID == "1" && link.LastSyncedAt == nil {
			t.Fatal("the chosen product was not marked synced")
		}
	}
}

func TestVendorBulkWaitsForMappingCheck(t *testing.T) {
	var destReads int
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.product_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "src":
			writeProductCatalog(w)
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "dest":
			destReads++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{
					{ID: 3, Title: "Owned", Vendor: "Alpha", Variants: []ShopifyVariant{{ID: 22, SKU: "OWN"}}},
					{ID: 4, Title: "Fresh", Vendor: "Beta", Variants: []ShopifyVariant{{ID: 24, SKU: "NEW"}}},
				},
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/products/"):
			writes = append(writes, r.URL.Path)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, conn := productListStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}

	failed, err := engine.CheckVendorMapping(context.Background(), conn.ID, "dest", "Source")
	if err != nil {
		t.Fatal(err)
	}
	if failed.OK || failed.Reason != "vendor is assigned to the source shop" {
		t.Fatalf("check %+v", failed)
	}
	if _, err := engine.MapVendor(context.Background(), conn.ID, "dest", "Source"); err == nil {
		t.Fatal("vendor map ran without a passed check")
	}
	if _, err := engine.SyncVendor(context.Background(), conn.ID, "dest", "Source"); err == nil {
		t.Fatal("vendor sync ran without a passed check")
	}
	if destReads != 0 || len(store.ListMappings(conn.ID, "dest")) != 0 || len(writes) != 0 {
		t.Fatalf("failed check wrote destReads=%d mappings=%d writes=%v", destReads, len(store.ListMappings(conn.ID, "dest")), writes)
	}

	passed, err := engine.CheckVendorMapping(context.Background(), conn.ID, "dest", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	if !passed.OK || passed.ProductCount != 1 {
		t.Fatalf("beta check %+v", passed)
	}
	mapped, err := engine.MapVendor(context.Background(), conn.ID, "dest", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	if mapped.Applied != 1 {
		t.Fatalf("vendor map %+v", mapped)
	}
	links := store.ListMappings(conn.ID, "dest")
	if len(links) != 1 || links[0].MatchKey != "new" || links[0].SourceProductID != "6" {
		t.Fatalf("vendor mappings %+v", links)
	}

	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		MatchKey: "own", MatchKind: "sku",
		SourceProductID: "1", SourceVariantID: "11",
		DestProductID: "3", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	synced, err := engine.SyncVendor(context.Background(), conn.ID, "dest", "Beta")
	if err != nil {
		t.Fatal(err)
	}
	if synced.Applied != 1 || len(writes) != 1 || writes[0] != "/api/products/4" {
		t.Fatalf("vendor sync %+v writes %v", synced, writes)
	}
	for _, link := range store.ListMappings(conn.ID, "dest") {
		if link.SourceProductID == "1" && link.LastSyncedAt != nil {
			t.Fatal("vendor sync updated a different vendor")
		}
	}
}

func productListServer(t *testing.T, writes, destReads *int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "src":
			writeProductCatalog(w)
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "dest":
			*destReads++
			_ = json.NewEncoder(w).Encode(map[string]any{"products": []ShopifyProduct{}})
		case r.Method == http.MethodPost || r.Method == http.MethodPatch:
			*writes++
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
}

func writeProductCatalog(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"products": []ShopifyProduct{
			{ID: 1, Title: "Owned", Vendor: "Alpha", Variants: []ShopifyVariant{{ID: 11, SKU: "OWN", Price: "5"}}},
			{ID: 2, Title: "Kept", Vendor: "Source", Variants: []ShopifyVariant{{ID: 12, SKU: "KEEP", Price: "5"}}},
			{ID: 6, Title: "Fresh", Vendor: "Beta", Variants: []ShopifyVariant{{ID: 14, SKU: "NEW", Price: "5"}}},
		},
	})
}

func productListStore(t *testing.T) (*Store, Connection) {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, ProductSyncEnabled: true,
		MatchBySKU: true, MatchByBarcode: false,
		AttributeToggles: map[string]bool{"title": true},
		VendorShops: []VendorShop{
			{Vendor: "Alpha", ShopID: "dest"},
			{Vendor: "Beta", ShopID: "dest"},
			{Vendor: "Source", ShopID: "src"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, conn
}
