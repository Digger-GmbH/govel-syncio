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
)

func TestGateLinesByWarehouseStock(t *testing.T) {
	levels := map[int64]inventoryLevel{
		1: {VariantID: 1, Available: 2},
		2: {VariantID: 2, Available: 0},
		3: {VariantID: 3, Available: -1},
	}
	kept, omitted := gateLinesByWarehouseStock(levels, []CreateOrderLineItem{
		{VariantID: 1, Quantity: 5, SKU: "A"},
		{VariantID: 2, SKU: "B"},
		{VariantID: 3, SKU: "C"},
		{VariantID: 4, SKU: "D"},
	})
	if len(kept) != 1 || kept[0].VariantID != 1 || kept[0].Quantity != 5 {
		t.Fatalf("kept=%+v", kept)
	}
	if len(omitted) != 3 {
		t.Fatalf("omitted=%v", omitted)
	}
	joined := strings.Join(omitted, ",")
	for _, want := range []string{"B/2 (qty 0)", "C/3 (qty -1)", "D/4 (unknown)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("omitted %q missing %q", joined, want)
		}
	}
}

func TestOrderStockGate(t *testing.T) {
	type level struct {
		id  int64
		qty int32
	}
	type line struct {
		dest int64
		src  int64
		sku  string
		qty  int32
	}
	tests := []struct {
		name           string
		levelsStatus   int
		levels         []level
		lines          []line
		warehouseShop  string
		warehouseLoc   string
		mapSourceLoc   string
		wantApplied    int32
		wantBlocked    int32
		wantPostedVars []int64
		wantLevelShop  string
		wantLevelLoc   string
		wantReason     string
		wantLastError  bool
	}{
		{
			name:           "forwards when warehouse qty is positive",
			levels:         []level{{id: 11, qty: 4}},
			lines:          []line{{dest: 22, src: 11, sku: "SKU1", qty: 2}},
			mapSourceLoc:   "10",
			wantApplied:    1,
			wantPostedVars: []int64{11},
			wantLevelShop:  "src",
			wantLevelLoc:   "10",
		},
		{
			name:          "blocks when warehouse qty is zero",
			levels:        []level{{id: 11, qty: 0}},
			lines:         []line{{dest: 22, src: 11, sku: "SKU1", qty: 2}},
			mapSourceLoc:  "10",
			wantBlocked:   1,
			wantLevelShop: "src",
			wantLevelLoc:  "10",
			wantReason:    "qty 0",
			wantLastError: true,
		},
		{
			name:          "blocks when warehouse qty is missing",
			levels:        []level{{id: 99, qty: 8}},
			lines:         []line{{dest: 22, src: 11, sku: "SKU1", qty: 1}},
			mapSourceLoc:  "10",
			wantBlocked:   1,
			wantLevelShop: "src",
			wantLevelLoc:  "10",
			wantReason:    "(unknown)",
			wantLastError: true,
		},
		{
			name:          "blocks when levels endpoint fails",
			levelsStatus:  http.StatusNotFound,
			lines:         []line{{dest: 22, src: 11, sku: "SKU1", qty: 1}},
			mapSourceLoc:  "10",
			wantBlocked:   1,
			wantLevelShop: "src",
			wantLevelLoc:  "10",
			wantReason:    "inventory unknown",
			wantLastError: true,
		},
		{
			name:           "forwards only in-stock lines",
			levels:         []level{{id: 11, qty: 3}, {id: 12, qty: 0}},
			lines:          []line{{dest: 22, src: 11, sku: "SKU1", qty: 2}, {dest: 23, src: 12, sku: "SKU2", qty: 1}},
			mapSourceLoc:   "10",
			wantApplied:    1,
			wantPostedVars: []int64{11},
			wantLevelShop:  "src",
			wantLevelLoc:   "10",
			wantReason:     "SKU2/12",
		},
		{
			name:           "warehouse location overrides the location map",
			levels:         []level{{id: 11, qty: 2}},
			lines:          []line{{dest: 22, src: 11, sku: "SKU1", qty: 1}},
			mapSourceLoc:   "10",
			warehouseLoc:   "99",
			wantApplied:    1,
			wantPostedVars: []int64{11},
			wantLevelShop:  "src",
			wantLevelLoc:   "99",
		},
		{
			name:           "warehouse shop overrides the source shop for the stock read",
			levels:         []level{{id: 11, qty: 2}},
			lines:          []line{{dest: 22, src: 11, sku: "SKU1", qty: 1}},
			mapSourceLoc:   "10",
			warehouseShop:  "wh",
			wantApplied:    1,
			wantPostedVars: []int64{11},
			wantLevelShop:  "wh",
			wantLevelLoc:   "10",
		},
		{
			name:          "blocks when warehouse location is not configured",
			levels:        []level{{id: 11, qty: 5}},
			lines:         []line{{dest: 22, src: 11, sku: "SKU1", qty: 1}},
			wantBlocked:   1,
			wantReason:    "warehouse location unknown",
			wantLastError: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var posts []struct {
				shop string
				vars []int64
				note string
			}
			var levelShop, levelLoc string
			var levelCalls int
			items := make([]ShopifyLineItem, 0, len(tc.lines))
			for _, ln := range tc.lines {
				items = append(items, ShopifyLineItem{
					VariantID: ln.dest, Quantity: ln.qty, SKU: ln.sku, Title: ln.sku, Price: "10.00",
				})
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/capabilities"):
					_ = json.NewEncoder(w).Encode(map[string]any{
						"capabilities": []map[string]any{{
							"use_case_id": "orders.write", "satisfied": true,
						}},
					})
				case r.URL.Path == "/api/inventory/levels":
					levelCalls++
					levelShop = r.URL.Query().Get("govel_shop_id")
					levelLoc = r.URL.Query().Get("location_id")
					if r.URL.Query().Get("variant_id") == "" {
						t.Errorf("stock gate listed the whole location")
					}
					if tc.levelsStatus != 0 && tc.levelsStatus != http.StatusOK {
						http.Error(w, "no levels", tc.levelsStatus)
						return
					}
					rows := make([]map[string]any, 0, len(tc.levels))
					for _, lv := range tc.levels {
						rows = append(rows, map[string]any{"VariantID": lv.id, "Available": lv.qty})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"levels": rows})
				case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
					shop := r.URL.Query().Get("govel_shop_id")
					fin := r.URL.Query().Get("financial_status")
					if shop != "dest" || fin != "paid" {
						_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"orders": []ShopifyOrder{{
							ID: 1001, Name: "#1001", Email: "a@b.c", FinancialStatus: "paid",
							LineItems: items,
						}},
					})
				case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
					var body struct {
						GovelShopID string `json:"govel_shop_id"`
						Note        string `json:"note"`
						LineItems   []struct {
							VariantID int64 `json:"variant_id"`
						} `json:"line_items"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					vars := make([]int64, 0, len(body.LineItems))
					for _, li := range body.LineItems {
						vars = append(vars, li.VariantID)
					}
					posts = append(posts, struct {
						shop string
						vars []int64
						note string
					}{shop: body.GovelShopID, vars: vars, note: body.Note})
					_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
			if err != nil {
				t.Fatal(err)
			}
			connIn := Connection{
				Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
				Enabled: true, OrderForwardingEnabled: true,
				WarehouseShopID: tc.warehouseShop, WarehouseLocationID: tc.warehouseLoc,
			}
			if tc.mapSourceLoc != "" {
				connIn.LocationLinks = []LocationLink{{
					DestinationShopID: "dest", SourceLocationID: tc.mapSourceLoc, DestLocationID: "20",
				}}
			}
			conn, err := store.Upsert(connIn)
			if err != nil {
				t.Fatal(err)
			}
			for _, ln := range tc.lines {
				if _, err := store.UpsertMapping(ProductMapping{
					ConnectionID: conn.ID, DestinationShopID: "dest",
					MatchKey: ln.sku, MatchKind: "sku",
					SourceVariantID: strconv.FormatInt(ln.src, 10), DestVariantID: strconv.FormatInt(ln.dest, 10),
				}); err != nil {
					t.Fatal(err)
				}
			}
			engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
			res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			if res.Applied != tc.wantApplied || res.Blocked != tc.wantBlocked {
				t.Fatalf("res=%+v", res)
			}
			if tc.wantReason != "" {
				if len(res.Actions) != 1 || !strings.Contains(res.Actions[0].Reason, tc.wantReason) {
					t.Fatalf("reason=%q want substring %q", actionReason(res), tc.wantReason)
				}
			}
			if int(tc.wantApplied) != len(posts) {
				t.Fatalf("posts=%d res=%+v", len(posts), res)
			}
			if tc.wantApplied > 0 {
				if posts[0].shop != "src" {
					t.Fatalf("create shop=%s", posts[0].shop)
				}
				if !sameIDs(posts[0].vars, tc.wantPostedVars) {
					t.Fatalf("posted variants=%v want %v", posts[0].vars, tc.wantPostedVars)
				}
				if tc.wantReason != "" && !strings.Contains(posts[0].note, tc.wantReason) {
					t.Fatalf("note=%q", posts[0].note)
				}
			}
			if tc.wantLevelShop != "" || tc.wantLevelLoc != "" {
				if levelCalls == 0 || levelShop != tc.wantLevelShop || levelLoc != tc.wantLevelLoc {
					t.Fatalf("levels shop=%s loc=%s calls=%d", levelShop, levelLoc, levelCalls)
				}
			}
			if tc.mapSourceLoc == "" && tc.warehouseLoc == "" && levelCalls != 0 {
				t.Fatalf("levels were read without a warehouse location: shop=%s loc=%s", levelShop, levelLoc)
			}
			maps := store.ListOrderMappings(conn.ID, "dest")
			if tc.wantApplied == 0 && len(maps) != 0 {
				t.Fatalf("blocked order was mapped: %+v", maps)
			}
			cur, ok := store.GetCursor(conn.ID, "forward_orders")
			if !ok {
				t.Fatal("missing forward_orders cursor")
			}
			if tc.wantLastError {
				if cur.Status != "error" || !strings.Contains(cur.LastError, "stock gate") || !strings.Contains(cur.LastError, tc.wantReason) {
					t.Fatalf("cursor=%+v", cur)
				}
			} else if cur.Status != "ok" || cur.LastError != "" {
				t.Fatalf("cursor=%+v", cur)
			}
		})
	}
}

func actionReason(res *OrderForwardResult) string {
	if res == nil || len(res.Actions) == 0 {
		return ""
	}
	return res.Actions[0].Reason
}

func sameIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
