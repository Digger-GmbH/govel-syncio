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

func TestOnHoldReleasesOnlyWhenEveryLineHasStock(t *testing.T) {
	type call struct {
		method string
		path   string
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, call{method: r.Method, path: r.URL.Path})
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop != "dest" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
				ID: 1001, Name: "#1001", Email: "a@b.c", FinancialStatus: "paid",
				FulfillmentStatus: "on_hold",
				LineItems: []ShopifyLineItem{
					{VariantID: 22, SKU: "SKU1", Quantity: 2},
					{VariantID: 23, SKU: "SKU2", Quantity: 1},
				},
			}}})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 11, "Available": 2},
				{"VariantID": 12, "Available": 0},
			}})
		case strings.HasSuffix(r.URL.Path, "/holds"):
			_ = json.NewEncoder(w).Encode(map[string]any{"order_id": 1001, "on_hold": true})
		case strings.HasSuffix(r.URL.Path, "/release-hold"):
			t.Errorf("released a hold while a line was short")
			_ = json.NewEncoder(w).Encode(map[string]any{"released": 1})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			t.Errorf("forwarded an order that is still on hold")
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := holdStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), store.List()[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 0 || res.Skipped != 1 {
		t.Fatalf("res=%+v", res)
	}
	if len(res.Actions) != 1 || !strings.Contains(res.Actions[0].Reason, "not every line has stock") {
		t.Fatalf("reason=%q", actionReason(res))
	}
	for _, c := range calls {
		if c.path == "/api/orders" && c.method == http.MethodPost {
			t.Fatal("created a source order")
		}
	}
}

func TestOnHoldForwardsOnlyAfterRelease(t *testing.T) {
	var sequence []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") != "dest" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
				ID: 1001, Name: "#1001", Email: "a@b.c", FinancialStatus: "paid",
				LineItems: []ShopifyLineItem{{VariantID: 22, SKU: "SKU1", Quantity: 2}},
			}}})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 11, "Available": 2},
			}})
		case strings.HasSuffix(r.URL.Path, "/holds"):
			sequence = append(sequence, "holds")
			_ = json.NewEncoder(w).Encode(map[string]any{"order_id": 1001, "on_hold": true})
		case strings.HasSuffix(r.URL.Path, "/release-hold"):
			sequence = append(sequence, "release")
			_ = json.NewEncoder(w).Encode(map[string]any{"released": 1})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			sequence = append(sequence, "create")
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5001, Name: "#S5001"})
		case strings.HasSuffix(r.URL.Path, "/in-progress"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := holdStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), store.List()[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 {
		t.Fatalf("res=%+v", res)
	}
	if strings.Join(sequence, ",") != "holds,release,create" {
		t.Fatalf("sequence=%v", sequence)
	}
	if !strings.Contains(res.Actions[0].Reason, "released 1") {
		t.Fatalf("reason=%q", res.Actions[0].Reason)
	}
}

func TestOnHoldDryRunDoesNotRelease(t *testing.T) {
	released := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") != "dest" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
				ID: 1001, Name: "#1001", FinancialStatus: "paid", FulfillmentStatus: "on_hold",
				LineItems: []ShopifyLineItem{{VariantID: 22, SKU: "SKU1", Quantity: 1}},
			}}})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 11, "Available": 4},
			}})
		case strings.HasSuffix(r.URL.Path, "/holds"):
			_ = json.NewEncoder(w).Encode(map[string]any{"on_hold": true})
		case strings.HasSuffix(r.URL.Path, "/release-hold"):
			released = true
			_ = json.NewEncoder(w).Encode(map[string]any{"released": 1})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			t.Errorf("dry run created an order")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := holdStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), store.List()[0].ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if released || res.Applied != 0 || !strings.Contains(actionReason(res), "would release") {
		t.Fatalf("released=%v res=%+v", released, res)
	}
}

func TestOnHoldOtherShopDoesNotRelease(t *testing.T) {
	released := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "other.myshopify.com"},
				{ID: "dest", ShopDomain: "buyer.myshopify.com"},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") != "dest" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
				ID: 1001, Name: "#1001", FinancialStatus: "paid", FulfillmentStatus: "on_hold",
				LineItems: []ShopifyLineItem{{VariantID: 22, SKU: "SKU1", Quantity: 1}},
			}}})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 11, "Available": 5},
			}})
		case strings.HasSuffix(r.URL.Path, "/holds"):
			_ = json.NewEncoder(w).Encode(map[string]any{"on_hold": true})
		case strings.HasSuffix(r.URL.Path, "/release-hold"):
			released = true
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := holdStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), store.List()[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if released || res.Applied != 0 || actionReason(res) != "on hold" {
		t.Fatalf("released=%v reason=%q res=%+v", released, actionReason(res), res)
	}
}

func holdStore(t *testing.T) *Store {
	t.Helper()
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
	for _, pair := range [][2]string{{"22", "11"}, {"23", "12"}} {
		if _, err := store.UpsertMapping(ProductMapping{
			ConnectionID: conn.ID, DestinationShopID: "dest",
			MatchKey: "SKU" + pair[1], MatchKind: "sku",
			DestVariantID: pair[0], SourceVariantID: pair[1],
		}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}
