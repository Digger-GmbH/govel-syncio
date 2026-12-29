package syncio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncInventoryAppliesSet(t *testing.T) {
	var setCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops/dest/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{
					"use_case_id": "catalog.inventory_write", "satisfied": true,
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 1, Title: "P",
					Variants: []ShopifyVariant{{ID: 11, SKU: "SKU1", InventoryQuantity: 5}},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2, Title: "P",
					Variants: []ShopifyVariant{{ID: 22, SKU: "SKU1", InventoryQuantity: 1}},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 11, "Available": 5}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 22, "Available": 1}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			setCalls++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, InventorySyncEnabled: true, InventoryDirection: "source_to_dest",
		MatchBySKU: true, MatchByBarcode: false,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || setCalls != 1 {
		t.Fatalf("res=%+v setCalls=%d", res, setCalls)
	}
	saved := store.ListMappings(conn.ID, "dest")
	if len(saved) != 1 || saved[0].LastDestQty == nil || *saved[0].LastDestQty != 5 {
		t.Fatalf("mapping=%+v", saved)
	}
}

func TestSyncInventorySavesSkippedPairsTogether(t *testing.T) {
	var setCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 1,
					Variants: []ShopifyVariant{
						{ID: 11, SKU: "A", InventoryQuantity: 3},
						{ID: 12, SKU: "B", InventoryQuantity: 8},
					},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2,
					Variants: []ShopifyVariant{
						{ID: 21, SKU: "A", InventoryQuantity: 3},
						{ID: 22, SKU: "B", InventoryQuantity: 8},
					},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{
						{"VariantID": 11, "Available": 3},
						{"VariantID": 12, "Available": 8},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{
					{"VariantID": 21, "Available": 3},
					{"VariantID": 22, "Available": 8},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			setCalls++
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, InventorySyncEnabled: true, InventoryDirection: "source_to_dest",
		MatchBySKU: true, MatchByBarcode: false,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 2 || res.Applied != 0 || setCalls != 0 {
		t.Fatalf("res=%+v setCalls=%d", res, setCalls)
	}
	saved := store.ListMappings(conn.ID, "dest")
	if len(saved) != 2 {
		t.Fatalf("mappings=%d", len(saved))
	}
	got := map[string]int32{}
	for _, m := range saved {
		if m.LastSyncedAt == nil || m.LastSourceQty == nil {
			t.Fatalf("missing snapshot: %+v", m)
		}
		got[m.MatchKey] = *m.LastSourceQty
	}
	if got["a"] != 3 || got["b"] != 8 {
		t.Fatalf("qty=%v", got)
	}
}

func TestSyncProductsCreateMissing(t *testing.T) {
	var created bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{
					"use_case_id": "catalog.product_write", "satisfied": true,
				}},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 1, Title: "OnlySrc", Status: "active",
					Variants: []ShopifyVariant{{ID: 11, SKU: "NEW", Price: "9.00"}},
				}},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{"products": []ShopifyProduct{}})
		case r.URL.Path == "/api/products" && r.Method == http.MethodPost:
			created = true
			_ = json.NewEncoder(w).Encode(ShopifyProduct{
				ID: 99, Title: "OnlySrc", Variants: []ShopifyVariant{{ID: 88, SKU: "NEW"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, ProductSyncEnabled: true, CreateMissingProducts: true,
		MatchBySKU: true, MatchByBarcode: false,
		AttributeToggles: map[string]bool{"title": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.SyncProducts(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !created || res.Applied != 1 {
		t.Fatalf("created=%v res=%+v", created, res)
	}
	maps := store.ListMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].DestProductID != "99" {
		t.Fatalf("mappings=%+v", maps)
	}
}
