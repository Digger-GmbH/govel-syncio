package syncio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSyncInventoryTwoWayWritesBothSides(t *testing.T) {
	var sets []map[string]any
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
						{ID: 11, SKU: "NEWER-SRC", InventoryQuantity: 5, UpdatedAt: "2026-02-02T00:00:00Z"},
						{ID: 12, SKU: "NEWER-DEST", InventoryQuantity: 2, UpdatedAt: "2026-01-01T00:00:00Z"},
					},
				}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 2,
					Variants: []ShopifyVariant{
						{ID: 21, SKU: "NEWER-SRC", InventoryQuantity: 1, UpdatedAt: "2026-01-01T00:00:00Z"},
						{ID: 22, SKU: "NEWER-DEST", InventoryQuantity: 9, UpdatedAt: "2026-03-03T00:00:00Z"},
					},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{
						{"VariantID": 11, "Available": 5, "UpdatedAt": "2026-02-02T00:00:00Z"},
						{"VariantID": 12, "Available": 2, "UpdatedAt": "2026-01-01T00:00:00Z"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{
					{"VariantID": 21, "Available": 1, "UpdatedAt": "2026-01-01T00:00:00Z"},
					{"VariantID": 22, "Available": 9, "UpdatedAt": "2026-03-03T00:00:00Z"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sets = append(sets, body)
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
		Enabled: true, InventorySyncEnabled: true, MatchBySKU: true, MatchByBarcode: false,
		InventoryDirection: "two_way", ConflictPolicy: ConflictNewest,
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
	if res.Applied != 2 || len(sets) != 2 {
		t.Fatalf("res=%+v sets=%v", res, sets)
	}
	var wroteDest, wroteSource bool
	for _, body := range sets {
		shop, _ := body["govel_shop_id"].(string)
		loc := int(body["location_id"].(float64))
		qty := int(body["quantity"].(float64))
		switch shop {
		case "dest":
			wroteDest = loc == 20 && qty == 5
		case "src":
			wroteSource = loc == 10 && qty == 9
		}
	}
	if !wroteDest || !wroteSource {
		t.Fatalf("sets=%v", sets)
	}
}

func TestSyncInventoryDestToSourceWritesSource(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{ID: 1, Variants: []ShopifyVariant{{ID: 11, SKU: "SKU1", InventoryQuantity: 1}}}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{ID: 2, Variants: []ShopifyVariant{{ID: 22, SKU: "SKU1", InventoryQuantity: 4}}}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 11, "Available": 1}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 22, "Available": 4}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/inventory/set":
			_ = json.NewDecoder(r.Body).Decode(&body)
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
		Enabled: true, InventorySyncEnabled: true, InventoryDirection: "dest_to_source",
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
	if res.Applied != 1 || body["govel_shop_id"] != "src" || int(body["location_id"].(float64)) != 10 || int(body["quantity"].(float64)) != 4 {
		t.Fatalf("res=%+v body=%v", res, body)
	}
}

func TestSyncInventoryBlocksWithoutLocation(t *testing.T) {
	var sets int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/inventory/set" {
			sets++
		}
		if r.URL.Path == "/api/products" {
			shop := r.URL.Query().Get("govel_shop_id")
			id := int64(1)
			vid := int64(11)
			if shop == "dest" {
				id, vid = 2, 22
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{ID: id, Variants: []ShopifyVariant{{ID: vid, SKU: "SKU1", InventoryQuantity: 3}}}},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, InventorySyncEnabled: true, InventoryDirection: "source_to_dest",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Blocked != 1 || res.Applied != 0 || sets != 0 {
		t.Fatalf("res=%+v sets=%d", res, sets)
	}
}

func TestManualLinkDrivesInventory(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "src":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{ID: 1, Variants: []ShopifyVariant{{ID: 11, SKU: "AAA", InventoryQuantity: 8}}}},
			})
		case r.URL.Path == "/api/products" && r.URL.Query().Get("govel_shop_id") == "dest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{ID: 2, Variants: []ShopifyVariant{{ID: 22, SKU: "BBB", InventoryQuantity: 1}}}},
			})
		case r.URL.Path == "/api/inventory/levels":
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 11, "Available": 8}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 22, "Available": 1}},
			})
		case r.URL.Path == "/api/inventory/set":
			_ = json.NewDecoder(r.Body).Decode(&body)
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
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "MANUAL-1", MatchKind: "manual",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || body["variant_id"] != "22" || int(body["quantity"].(float64)) != 8 {
		t.Fatalf("res=%+v body=%v", res, body)
	}
}

func TestMapProductsPagesPastFirst250(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page_info")
		shop := r.URL.Query().Get("govel_shop_id")
		if page == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"next_page_info": "p2",
				"products": []ShopifyProduct{{
					ID: 1, Variants: []ShopifyVariant{{ID: 1, SKU: "PAGE1-" + shop, InventoryQuantity: 1}},
				}},
			})
			return
		}
		id := int64(9)
		vid := int64(91)
		if shop == "dest" {
			id, vid = 8, 81
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"products": []ShopifyProduct{{
				ID: id, Variants: []ShopifyVariant{{ID: vid, SKU: "ON-PAGE-2", InventoryQuantity: 2}},
			}},
		})
	}))
	defer srv.Close()
	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"}, Enabled: true,
		MatchBySKU: true, MatchByBarcode: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}).MapProductsBySku(context.Background(), conn.ID, "dest", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Linked != 1 {
		t.Fatalf("linked=%d %+v", res.Linked, res.Mappings)
	}
	if res.Mappings[0].MatchKey != "on-page-2" && res.Mappings[0].MatchKey != "ON-PAGE-2" {
		t.Fatalf("key=%s", res.Mappings[0].MatchKey)
	}
}

func TestCursorSurvivesReopen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "c.json")
	store, err := NewStore(path)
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
	client.RetryBackoff = []time.Duration{0, 0}
	_, err = (&Engine{Store: store, Shopify: client}).SyncInventory(context.Background(), conn.ID, false)
	if err == nil {
		t.Fatal("expected list error")
	}
	reopened, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	cur, ok := reopened.GetCursor(conn.ID, "inventory")
	if !ok || cur.Status != "error" || cur.LastError == "" {
		t.Fatalf("cursor=%+v ok=%v", cur, ok)
	}
}

func TestRetryTransientInventorySet(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "catalog.inventory_write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products":
			shop := r.URL.Query().Get("govel_shop_id")
			qty := int32(1)
			id, vid := int64(2), int64(22)
			if shop == "src" {
				qty, id, vid = 5, 1, 11
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{ID: id, Variants: []ShopifyVariant{{ID: vid, SKU: "SKU1", InventoryQuantity: qty}}}},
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
		case r.URL.Path == "/api/inventory/set":
			calls++
			if calls == 1 {
				http.Error(w, "try again", http.StatusServiceUnavailable)
				return
			}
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
	client := NewShopifyClient(srv.URL)
	client.RetryBackoff = []time.Duration{0, 0}
	res, err := (&Engine{Store: store, Shopify: client}).SyncInventory(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || calls != 2 {
		t.Fatalf("res=%+v calls=%d", res, calls)
	}
}

func TestForwardOrdersPagesAndDoesNotDuplicateWhenMappingSaveFails(t *testing.T) {
	var creates int
	var created []ShopifyOrder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": created})
				return
			}
			page := r.URL.Query().Get("page_info")
			fin := r.URL.Query().Get("financial_status")
			if fin == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			if page == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"next_page_info": "p2",
					"orders": []ShopifyOrder{{
						ID: 1001, Name: "#1001", FinancialStatus: "paid",
						LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "A"}},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1002, Name: "#1002", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "A"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			creates++
			var body struct {
				NoteAttributes []NoteAttribute `json:"note_attributes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := int64(5000 + creates)
			order := ShopifyOrder{ID: id, Name: "#" + strconv.FormatInt(id, 10), NoteAttributes: body.NoteAttributes}
			created = append(created, order)
			_ = json.NewEncoder(w).Encode(order)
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
		Enabled: true, OrderForwardingEnabled: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "A", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	store.FailNextOrderSave()
	store.FailNextOrderSave()
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	first, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Blocked != 2 || first.Applied != 0 || creates != 2 {
		t.Fatalf("first=%+v creates=%d", first, creates)
	}
	second, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if creates != 2 {
		t.Fatalf("duplicate create: creates=%d second=%+v", creates, second)
	}
	if second.Skipped != 2 {
		t.Fatalf("second=%+v", second)
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 2 {
		t.Fatalf("mappings=%+v", maps)
	}
}
