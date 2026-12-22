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

func TestForwardOrdersCreatesSourceOrder(t *testing.T) {
	var createdBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{
					"use_case_id": "orders.write", "satisfied": true,
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1001, Name: "#1001", Email: "a@b.c", FinancialStatus: "paid",
					LineItems:       []ShopifyLineItem{{VariantID: 22, Quantity: 2, SKU: "SKU1", Title: "Tee"}},
					ShippingAddress: &ShopifyAddress{Name: "Ada", City: "Berlin", Country: "DE"},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&createdBody)
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001", Email: "a@b.c"})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 5}},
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
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "SKU1", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || createdBody["govel_shop_id"] != "src" {
		t.Fatalf("res=%+v body=%#v", res, createdBody)
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].SourceOrderID != "5001" || maps[0].DestOrderID != "1001" {
		t.Fatalf("mappings=%+v", maps)
	}
}

func TestForwardOrdersIgnoresVendorListAndReadsLive(t *testing.T) {
	var createdSKU string
	var destQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{
					"use_case_id": "orders.write", "satisfied": true,
				}},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					ID: 3, Vendor: "Frei.Wild",
					Variants: []ShopifyVariant{{ID: 22, SKU: "SKU1"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("financial_status") == "partially_paid" {
				t.Errorf("forward listed partially_paid orders")
			}
			if r.URL.Query().Get("govel_shop_id") == "dest" && r.URL.Query().Get("status") == "open" {
				destQuery = r.URL.RawQuery
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 72878, Name: "#FW72878", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "SKU1", Title: "Album"}},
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
				createdSKU = body.LineItems[0].SKU
			}
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#10670"})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 3}},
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
		Name: "frei", SourceShopID: "src", DestinationShopIDs: []string{"dest"},
		Enabled: true, OrderForwardingEnabled: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
		VendorShops: []VendorShop{
			{Vendor: "Frei.Wild Schallplatten GmbH", ShopID: "dest"},
			{Vendor: "Frei.Wild Supporters Club e.V.", ShopID: "dest"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "SKU1", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(destQuery, "live=1") || !strings.Contains(destQuery, "financial_status=paid") {
		t.Fatalf("dest list %q", destQuery)
	}
	if res.Applied != 1 || createdSKU != "SKU1" {
		t.Fatalf("res=%+v sku=%q", res, createdSKU)
	}
	for _, act := range res.Actions {
		if strings.Contains(act.Reason, "vendor not assigned") {
			t.Fatalf("vendor gate dropped the order: %+v", act)
		}
	}
}

func TestForwardSkipsPartiallyPaid(t *testing.T) {
	if !isPaidFinancial("paid") || !isPaidFinancial(" PAID ") {
		t.Fatal("paid")
	}
	if isPaidFinancial("partially_paid") || isPaidFinancial("pending") || isPaidFinancial("voided") {
		t.Fatal("only financial status paid is forwarded")
	}
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("financial_status") == "partially_paid" {
				t.Errorf("forward listed partially_paid orders")
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			if r.URL.Query().Get("govel_shop_id") == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{
					{ID: 1001, Name: "#1001", FinancialStatus: "paid", LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1}}},
					{ID: 1002, Name: "#1002", FinancialStatus: "partially_paid", LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1}}},
				},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 5}},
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
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "SKU1", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || res.Skipped != 1 || posts != 1 {
		t.Fatalf("res=%+v posts=%d", res, posts)
	}
	if len(res.Actions) != 2 || res.Actions[1].Reason != "financial_status not paid" || res.Actions[1].DestOrderID != "1002" {
		t.Fatalf("actions=%+v", res.Actions)
	}
}

func TestSyncFulfillmentsCreatesDestFulfillment(t *testing.T) {
	var fulfillCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{
					"use_case_id": "orders.fulfillment_write", "satisfied": true,
				}},
			})
		case r.URL.Path == "/api/orders/5001/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 9, OrderID: 5001, TrackingNumber: "TRACK1", TrackingCompany: "DHL",
				}},
			})
		case r.URL.Path == "/api/orders/1001/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillments": []ShopifyFulfillment{}})
		case r.URL.Path == "/api/orders/1001/fulfillments" && r.Method == http.MethodPost:
			fulfillCalls++
			_ = json.NewEncoder(w).Encode(ShopifyFulfillment{ID: 42, OrderID: 1001, TrackingNumber: "TRACK1"})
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
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "1001", SourceOrderID: "5001",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.SyncFulfillments(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || fulfillCalls != 1 {
		t.Fatalf("res=%+v fulfillCalls=%d", res, fulfillCalls)
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].LastTrackingNumber != "TRACK1" {
		t.Fatalf("mappings=%+v", maps)
	}
}

func TestForwardOrdersDryRunSkipsWrite(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
		}
		if r.URL.Path == "/api/inventory/levels" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 3}},
			})
			return
		}
		if r.URL.Path == "/api/orders" && r.Method == http.MethodGet {
			if r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 7, Name: "#7", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1}},
				}},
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
		Enabled: true, OrderForwardingEnabled: true,
		LocationLinks: []LocationLink{{
			DestinationShopID: "dest", SourceLocationID: "10", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "x", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	})
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Planned != 1 || res.Applied != 0 || posts != 0 {
		t.Fatalf("res=%+v posts=%d", res, posts)
	}
}

func TestOrderNumberTagMatchAndForwardTags(t *testing.T) {
	if orderNumberKey(" #FW72421 ") != "FW72421" || orderNumberKey("#16334") != "16334" {
		t.Fatalf("keys %q %q", orderNumberKey(" #FW72421 "), orderNumberKey("#16334"))
	}
	idx := indexOrdersByNumberTag([]ShopifyOrder{{
		ID: 900, Name: "#S900", Tags: "#FW72421, frei-wild-shop-c1u3nst0.myshopify.com, Express",
	}})
	found, ok := idx["FW72421"]
	if !ok || found.ID != 900 {
		t.Fatalf("indexed %#v %v", found, ok)
	}
	if _, ok := idx["Express"]; !ok {
		t.Fatal("expected other tags to stay searchable")
	}
	tags := forwardSourceTags("Express", "#FW72421", "frei-wild-shop-c1u3nst0.myshopify.com")
	if tags != "Express,#FW72421,frei-wild-shop-c1u3nst0.myshopify.com,syncio,forwarded" {
		t.Fatalf("tags %q", tags)
	}
	again := forwardSourceTags("#FW72421,syncio,forwarded", "#FW72421", "frei-wild-shop-c1u3nst0.myshopify.com")
	if strings.Count(again, "syncio") != 1 || strings.Count(again, "#FW72421") != 1 {
		t.Fatalf("duplicate tags %q", again)
	}
	if myshopifyHost("https://FFHead.myshopify.com/") != "ffhead.myshopify.com" {
		t.Fatalf("host %q", myshopifyHost("https://FFHead.myshopify.com/"))
	}
	if myshopifyHost("frei-wild-shop-c1u3nst0") != "frei-wild-shop-c1u3nst0.myshopify.com" {
		t.Fatalf("handle %q", myshopifyHost("frei-wild-shop-c1u3nst0"))
	}
	short := ShopifyOrder{Tags: "#FW71579, frei-wild-shop-c1u3nst0, Standard"}
	if !orderHasShopTag(short, "frei-wild-shop-c1u3nst0.myshopify.com") || !orderHasNumberTag(short, "FW71579") {
		t.Fatal("historical ffhead tags should match the myshopify host")
	}
	if orderHasShopTag(ShopifyOrder{Tags: "Standard, shop_freiwild"}, "frei-wild-shop-c1u3nst0.myshopify.com") {
		t.Fatal("unrelated tags matched the shop")
	}
}

func TestForwardSkipsSourceOrderTaggedWithDestNumber(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": []ShopifyOrder{{
						ID: 900, Name: "#S900",
						Tags: "#FW72421, frei-wild-shop-c1u3nst0.myshopify.com",
					}},
				})
				return
			}
			if r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 72421, Name: "#FW72421", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			w.WriteHeader(http.StatusCreated)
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
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Applied != 0 || res.Skipped != 1 {
		t.Fatalf("res=%+v posts=%d", res, posts)
	}
	if res.Actions[0].Reason == "" || res.Actions[0].SourceOrderID != "900" {
		t.Fatalf("action %+v", res.Actions[0])
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].SourceOrderID != "900" || maps[0].DestOrderName != "#FW72421" {
		t.Fatalf("mappings=%+v", maps)
	}
}

func TestForwardTagsCreatedOrderWithDestNumberAndShop(t *testing.T) {
	var createdBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"shops": []ShopifyShop{{ID: "dest", ShopDomain: "https://frei-wild-shop-c1u3nst0.myshopify.com/"}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" || r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1001, Name: "#1001", Email: "a@b.c", FinancialStatus: "paid", Tags: "Express",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "SKU1", Title: "Tee"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&createdBody)
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 5}},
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
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "SKU1", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 {
		t.Fatalf("res=%+v", res)
	}
	tags, _ := createdBody["tags"].(string)
	for _, want := range []string{"#1001", "frei-wild-shop-c1u3nst0.myshopify.com", "syncio", "forwarded", "Express"} {
		if !strings.Contains(tags, want) {
			t.Fatalf("tags %q missing %q", tags, want)
		}
	}
}

func TestForwardSkipsTaggedOrderMissingFromCache(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"shops": []ShopifyShop{{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" && r.URL.Query().Get("tag") == "#FW71579" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"orders": []ShopifyOrder{
						{ID: 10719, Name: "#10719", Tags: "#FW71579, frei-wild-shop-c1u3nst0.myshopify.com, syncio"},
						{ID: 8918, Name: "#8918", Tags: "#FW71579, frei-wild-shop-c1u3nst0, Standard"},
					},
				})
				return
			}
			if r.URL.Query().Get("govel_shop_id") == "src" || r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 71579, Name: "#FW71579", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "31176-9999-4900-XL"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
		case strings.HasSuffix(r.URL.Path, "/in-progress"):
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
		Enabled: true, OrderForwardingEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Applied != 0 || res.Skipped != 1 {
		t.Fatalf("res=%+v posts=%d", res, posts)
	}
	if res.Actions[0].SourceOrderID != "8918" {
		t.Fatalf("action %+v", res.Actions[0])
	}
}

func TestForwardLoadsVariantStockPastLocationPage(t *testing.T) {
	var variantQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"shops": []ShopifyShop{{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" || r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 72876, Name: "#FW72876", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "31217-9999-9000-M"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 10750, Name: "#10750"})
		case r.URL.Path == "/api/inventory/levels":
			if r.URL.Query().Get("variant_id") != "" {
				variantQuery = r.URL.RawQuery
				_ = json.NewEncoder(w).Encode(map[string]any{
					"levels": []map[string]any{{"VariantID": 11, "Available": 33}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{}})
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
			DestinationShopID: "dest", SourceLocationID: "118400287061", DestLocationID: "20",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "31217-9999-9000-M", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || res.Blocked != 0 {
		t.Fatalf("res=%+v query %s", res, variantQuery)
	}
	if !strings.Contains(variantQuery, "variant_id=11") {
		t.Fatalf("variant lookup %s", variantQuery)
	}
}

func TestForwardTagsDestinationOrderWithFfheadNumber(t *testing.T) {
	var tagBody map[string]any
	var tagPath string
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
					ID: 73092, Name: "#FW73092", Email: "a@b.c", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "SKU1", Title: "Tee", Price: "10.00"}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#11444"})
		case strings.HasSuffix(r.URL.Path, "/in-progress"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/tags") && r.Method == http.MethodPost:
			tagPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&tagBody)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 11, "Available": 5}},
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
		ConnectionID: conn.ID, DestinationShopID: "dest", MatchKey: "SKU1", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 {
		t.Fatalf("res=%+v", res)
	}
	if tagPath != "/api/orders/73092/tags" {
		t.Fatalf("tag path %q", tagPath)
	}
	if tagBody["govel_shop_id"] != "dest" {
		t.Fatalf("tag shop %#v", tagBody)
	}
	tags, _ := tagBody["tags"].([]any)
	if len(tags) != 1 || tags[0] != "#11444" {
		t.Fatalf("dest tags %#v", tagBody["tags"])
	}
}

func TestSkipAlreadyForwardedDoesNotRetagDestination(t *testing.T) {
	var tagPosts int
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
					ID: 73092, Name: "#FW73092", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "SKU1", Price: "10.00"}},
				}},
			})
		case strings.HasSuffix(r.URL.Path, "/in-progress"):
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/tags"):
			tagPosts++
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
		Enabled: true, OrderForwardingEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "73092", DestOrderName: "#FW73092",
		SourceOrderID: "5001", SourceOrderName: "#11444",
		DestInProgress: true,
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 1 || tagPosts != 0 {
		t.Fatalf("res=%+v tagPosts=%d", res, tagPosts)
	}
}
