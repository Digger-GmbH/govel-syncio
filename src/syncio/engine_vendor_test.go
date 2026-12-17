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

func TestVendorMapFiltersProductInventoryAndOrders(t *testing.T) {
	var createdSKU string
	var createdVendor string
	var createdTags string
	var setVariant string
	var forwardedSKU string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops/dest/capabilities" || r.URL.Path == "/api/shops/src/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{
					{"use_case_id": "catalog.product_write", "satisfied": true},
					{"use_case_id": "catalog.inventory_write", "satisfied": true},
					{"use_case_id": "orders.write", "satisfied": true},
				},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{
					{ID: 1, Title: "Owned", Vendor: "Frei Wild", Variants: []ShopifyVariant{{ID: 11, SKU: "OWN", Price: "5", InventoryQuantity: 4}}},
					{ID: 2, Title: "Kept", Vendor: "FFHead", Variants: []ShopifyVariant{{ID: 12, SKU: "KEEP", Price: "5", InventoryQuantity: 9}}},
					{ID: 5, Title: "Members", Vendor: "Club", Tags: "fwsc, members", Variants: []ShopifyVariant{{ID: 13, SKU: "MEM", Price: "5", InventoryQuantity: 2}}},
					{ID: 6, Title: "Club", Vendor: "fwsc", Tags: "members", Variants: []ShopifyVariant{{ID: 14, SKU: "FWSC", Price: "5", InventoryQuantity: 3}}},
				},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{
					{ID: 3, Title: "Owned", Vendor: "Frei Wild", Variants: []ShopifyVariant{{ID: 22, SKU: "OWN", InventoryQuantity: 1}}},
					{ID: 4, Title: "Kept", Vendor: "FFHead", Variants: []ShopifyVariant{{ID: 23, SKU: "KEEP", InventoryQuantity: 1}}},
				},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodPost:
			var body struct {
				Vendor   string `json:"vendor"`
				Tags     string `json:"tags"`
				Variants []struct {
					SKU string `json:"sku"`
				} `json:"variants"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdVendor = body.Vendor
			createdTags = body.Tags
			if len(body.Variants) > 0 {
				createdSKU = body.Variants[0].SKU
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ID":99,"Variants":[{"ID":88}]}`))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/products/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			setVariant, _ = body["variant_id"].(string)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1001, Name: "#1001", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{
						{VariantID: 22, Quantity: 1, SKU: "OWN", Title: "Owned"},
						{VariantID: 23, Quantity: 1, SKU: "KEEP", Title: "Kept"},
					},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			var body struct {
				LineItems []struct {
					SKU string `json:"sku"`
				} `json:"line_items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.LineItems) == 1 {
				forwardedSKU = body.LineItems[0].SKU
			} else {
				forwardedSKU = "many"
			}
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 4}},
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
		Enabled: true, ProductSyncEnabled: true, InventorySyncEnabled: true,
		OrderForwardingEnabled: true, InventoryDirection: "source_to_dest",
		MatchBySKU: true, MatchByBarcode: false, CreateMissingProducts: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
		VendorShops: []VendorShop{
			{Vendor: "Frei Wild", ShopID: "dest"},
			{Vendor: "fwsc", ShopID: "dest", Conditions: []TagCondition{{
				Match: "vendor", Equals: "fwsc", ExtraTags: []string{"fwsc"},
			}}},
			{Vendor: "FFHead", ShopID: "src"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}

	products, err := engine.SyncProducts(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(createdSKU, "FWSC") || !strings.EqualFold(createdVendor, "fwsc") || !strings.Contains(strings.ToLower(createdTags), "fwsc") {
		t.Fatalf("fwsc import sku=%q vendor=%q tags=%q", createdSKU, createdVendor, createdTags)
	}
	owned := false
	for _, act := range products.Actions {
		if strings.EqualFold(act.MatchKey, "KEEP") && act.Action != "skip" {
			t.Fatalf("source vendor was synced: %+v", act)
		}
		if strings.EqualFold(act.MatchKey, "MEM") && act.Action != "skip" {
			t.Fatalf("a product tag assigned the shop: %+v", act)
		}
		if strings.EqualFold(act.MatchKey, "OWN") && act.Action == "update" {
			owned = true
		}
	}
	if !owned {
		t.Fatalf("owned vendor was not updated: %+v", products.Actions)
	}

	inv, err := engine.SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if setVariant != "22" || inv.Applied != 1 {
		t.Fatalf("inventory variant=%s applied=%d deltas=%+v", setVariant, inv.Applied, inv.Deltas)
	}

	orders, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if forwardedSKU != "OWN" || orders.Applied != 1 {
		t.Fatalf("forwarded=%q applied=%d actions=%+v", forwardedSKU, orders.Applied, orders.Actions)
	}
}
