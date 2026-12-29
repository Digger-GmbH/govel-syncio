package syncio

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSyncInventoryFillsMappedVariantsMissingFromLocationPage(t *testing.T) {
	var setQty int
	var variantReads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 1, Variants: []ShopifyVariant{{ID: 11, SKU: "SKU1", InventoryQuantity: 99}},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2, Variants: []ShopifyVariant{{ID: 22, SKU: "SKU1", InventoryQuantity: 88}},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			if r.URL.Query().Get("variant_id") != "" {
				variantReads++
				shop := r.URL.Query().Get("govel_shop_id")
				if shop == "src" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"levels": []map[string]any{{"VariantID": 11, "Available": 3}},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 22, "Available": 0}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 99, "Available": 7}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			setQty = int(body["quantity"].(float64))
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
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if variantReads == 0 {
		t.Fatal("mapped variants missing from the location page were not read")
	}
	if res.Applied != 1 || setQty != 3 {
		t.Fatalf("res=%+v setQty=%d; catalog InventoryQuantity must not drive the write", res, setQty)
	}
	if len(res.Deltas) != 1 || res.Deltas[0].SourceQty != 3 || res.Deltas[0].DestQty != 0 {
		t.Fatalf("deltas=%+v", res.Deltas)
	}
	if res.LevelsSource != "location+variant" {
		t.Fatalf("levels_source=%q", res.LevelsSource)
	}
}

func TestSyncInventoryRereadsCachedQtyAtOrBelowZero(t *testing.T) {
	var setQty int
	var srcVariantReads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 1, Variants: []ShopifyVariant{{ID: 11, SKU: "31135-9999-9000-S", InventoryQuantity: 0}},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2, Variants: []ShopifyVariant{{ID: 22, SKU: "31135-9999-9000-S", InventoryQuantity: 0}},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if r.URL.Query().Get("variant_id") != "" {
				if shop == "src" {
					srcVariantReads++
					_ = json.NewEncoder(w).Encode(map[string]any{
						"levels": []map[string]any{{"VariantID": 11, "Available": 3}},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 22, "Available": 0}},
				})
				return
			}
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 11, "Available": 0}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 22, "Available": 0}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			setQty = int(body["quantity"].(float64))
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
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if srcVariantReads == 0 {
		t.Fatal("cached available 0 was not re-read")
	}
	if res.Applied != 1 || setQty != 3 {
		t.Fatalf("res=%+v setQty=%d", res, setQty)
	}
	if len(res.Deltas) != 1 || res.Deltas[0].SourceQty != 3 {
		t.Fatalf("deltas=%+v", res.Deltas)
	}
}

func TestSyncInventoryDoesNotFallBackToProductQuantity(t *testing.T) {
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
					ID: 1, Variants: []ShopifyVariant{{ID: 11, SKU: "SKU1", InventoryQuantity: 5}},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2, Variants: []ShopifyVariant{{ID: 22, SKU: "SKU1", InventoryQuantity: 1}},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{}})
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
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if setCalls != 0 || res.Applied != 0 || res.Blocked != 1 {
		t.Fatalf("res=%+v setCalls=%d", res, setCalls)
	}
}

func TestSyncInventoryJobLogIncludesAppliedSkippedAndMismatch(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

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
						{ID: 11, SKU: "SAME", InventoryQuantity: 4, UpdatedAt: "2026-01-01T00:00:00Z"},
						{ID: 12, SKU: "DIFF", InventoryQuantity: 5, UpdatedAt: "2026-01-01T00:00:00Z"},
					},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2,
					Variants: []ShopifyVariant{
						{ID: 21, SKU: "SAME", InventoryQuantity: 4, UpdatedAt: "2026-01-01T00:00:00Z"},
						{ID: 22, SKU: "DIFF", InventoryQuantity: 1, UpdatedAt: "2026-01-01T00:00:00Z"},
					},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{
						{"VariantID": 11, "Available": 4, "UpdatedAt": "2026-01-01T00:00:00Z"},
						{"VariantID": 12, "Available": 5, "UpdatedAt": "2026-01-01T00:00:00Z"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{
					{"VariantID": 21, "Available": 4, "UpdatedAt": "2026-01-01T00:00:00Z"},
					{"VariantID": 22, "Available": 1, "UpdatedAt": "2026-01-01T00:00:00Z"},
				},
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
		Enabled: true, InventorySyncEnabled: true, InventoryDirection: "two_way",
		ConflictPolicy: ConflictNewest, MatchBySKU: true, MatchByBarcode: false,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 0 || res.Skipped != 2 || res.UnappliedMismatch != 1 {
		t.Fatalf("res=%+v", res)
	}
	cur, ok := store.GetCursor(conn.ID, "inventory")
	if !ok || cur.Status != "ok" {
		t.Fatalf("cursor=%+v ok=%v", cur, ok)
	}
	got := buf.String()
	for _, want := range []string{"kind=inventory", "applied=0", "skipped=2", "levels_source=location", "unapplied_mismatch=1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("log %q missing %q", got, want)
		}
	}
}

func TestForwardRereadsCachedWarehouseQtyAtOrBelowZero(t *testing.T) {
	var variantReads int
	var posted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" || r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1001, Name: "#1001", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "31135-9999-9000-S", Price: "10.00"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posted = true
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		case r.URL.Path == "/api/inventory/levels":
			if r.URL.Query().Get("variant_id") == "" {
				t.Errorf("stock gate listed the whole location")
			}
			variantReads++
			qty := 0
			if variantReads > 1 {
				qty = 3
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": qty}},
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
		Enabled: true, OrderForwardingEnabled: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "31135-9999-9000-S", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if variantReads == 0 {
		t.Fatal("stock gate did not re-read cached qty 0")
	}
	if res.Applied != 1 || res.Blocked != 0 || !posted {
		t.Fatalf("res=%+v posted=%v", res, posted)
	}
}

func TestForwardStockGateReadsOnlyOrderLineVariants(t *testing.T) {
	var locationLists int
	var requested []string
	var posted bool
	var markedInProgress bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" || r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1001, Name: "#FW73244", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "31215-9999-9000-M", Price: "10.00"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posted = true
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		case strings.HasSuffix(r.URL.Path, "/in-progress") && r.Method == http.MethodPost:
			markedInProgress = true
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillment_status": "in_progress"})
		case r.URL.Path == "/api/inventory/levels":
			ids := r.URL.Query()["variant_id"]
			if len(ids) == 0 {
				locationLists++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{
						{"VariantID": 11, "Available": 106},
						{"VariantID": 99, "Available": 8},
					},
				})
				return
			}
			requested = append(requested, ids...)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 106}},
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
		Enabled: true, OrderForwardingEnabled: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "31215-9999-9000-M", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if locationLists != 0 {
		t.Fatalf("stock gate listed the whole location %d time(s)", locationLists)
	}
	if len(requested) == 0 {
		t.Fatal("stock gate did not read the order line variant")
	}
	for _, id := range requested {
		if id != "11" {
			t.Fatalf("stock gate read variant %s, want only the order line source variant 11", id)
		}
	}
	if res.Applied != 1 || res.Blocked != 0 || !posted {
		t.Fatalf("res=%+v posted=%v", res, posted)
	}
	if !markedInProgress {
		t.Fatal("destination order was not marked in progress")
	}
}

func TestSyncInventoryLocationTimeoutDoesNotFillMappedVariants(t *testing.T) {
	var locationLists int
	var variantReads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 1, Variants: []ShopifyVariant{{ID: 11, SKU: "SKU1", InventoryQuantity: 4}},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2, Variants: []ShopifyVariant{{ID: 22, SKU: "SKU1", InventoryQuantity: 1}},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			if r.URL.Query().Get("variant_id") != "" {
				variantReads++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 11, "Available": 4}},
				})
				return
			}
			locationLists++
			time.Sleep(80 * time.Millisecond)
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
		Enabled: true, InventorySyncEnabled: true, InventoryDirection: "source_to_dest",
		MatchBySKU: true, MatchByBarcode: false,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := NewShopifyClient(srv.URL)
	client.HTTPClient.Timeout = 20 * time.Millisecond
	_, err = (&Engine{Store: store, Shopify: client}).SyncInventory(context.Background(), conn.ID, true)
	if err == nil {
		t.Fatal("location-list timeout was swallowed")
	}
	if !strings.Contains(err.Error(), "location inventory") {
		t.Fatalf("err=%v", err)
	}
	if locationLists == 0 {
		t.Fatal("location list was not attempted")
	}
	if variantReads != 0 {
		t.Fatalf("mapped variants were refilled after the location timeout: variantReads=%d", variantReads)
	}
}

func TestShopifyClientTimeoutStays180Seconds(t *testing.T) {
	client := NewShopifyClient("http://127.0.0.1:8081")
	if client.HTTPClient == nil || client.HTTPClient.Timeout != 180*time.Second {
		t.Fatalf("timeout=%v", client.HTTPClient.Timeout)
	}
}
