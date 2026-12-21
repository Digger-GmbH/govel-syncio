package syncio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListVendorsFromSourceProducts(t *testing.T) {
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/products" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("govel_shop_id") != "shop-src" {
			t.Errorf("shop %s", r.URL.Query().Get("govel_shop_id"))
		}
		pages++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page_info") == "" {
			_, _ = w.Write([]byte(`{"products":[` +
				`{"Vendor":" Beta "},{"Vendor":""},{"Vendor":"Alpha"},{"Vendor":"beta"}` +
				`],"next_page_info":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"products":[{"Vendor":"Gamma"},{"Vendor":"alpha"}],"next_page_info":""}`))
	}))
	defer srv.Close()

	c := NewShopifyClient(srv.URL)
	if _, err := c.ListVendors(context.Background(), " "); err == nil {
		t.Fatal("expected govel_shop_id to be required")
	}
	got, err := c.ListVendors(context.Background(), "shop-src")
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 {
		t.Fatalf("pages %d", pages)
	}
	want := []string{"Alpha", "Beta", "Gamma"}
	if len(got) != len(want) {
		t.Fatalf("vendors %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("vendors %v", got)
		}
	}
}

func TestListLocationsReadsConnector(t *testing.T) {
	var gotMethod, gotPath, gotShop string
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotMethod, gotPath = r.Method, r.URL.Path
		gotShop = r.URL.Query().Get("govel_shop_id")
		w.Header().Set("Content-Type", "application/json")
		// 2^53+1 must survive as digits. LocationView encodes PascalCase.
		_, _ = w.Write([]byte(`{"locations":[` +
			`{"GovelShopID":"shop-1","ShopDomain":"ffhead.myshopify.com","ID":9007199254740993,"Name":"Lager","Active":true,"Primary":true},` +
			`{"id":42,"name":"Studio","active":false,"primary":false},` +
			`{"ID":0,"Name":"skip"},` +
			`{"Name":"no-id"}` +
			`]}`))
	}))
	defer srv.Close()

	c := NewShopifyClient(srv.URL)
	if _, err := c.ListLocations(context.Background(), "  "); err == nil {
		t.Fatal("expected govel_shop_id to be required")
	}
	if calls != 0 {
		t.Fatalf("empty shop id called the connector %d times", calls)
	}
	locs, err := c.ListLocations(context.Background(), "shop-1")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/locations" || gotShop != "shop-1" {
		t.Fatalf("got %s %s shop=%s", gotMethod, gotPath, gotShop)
	}
	if len(locs) != 2 {
		t.Fatalf("locs=%+v", locs)
	}
	if locs[0].ID != "9007199254740993" || locs[0].Name != "Lager" || !locs[0].Active || !locs[0].Primary {
		t.Fatalf("first=%+v", locs[0])
	}
	if locs[1].ID != "42" || locs[1].Name != "Studio" || locs[1].Active || locs[1].Primary {
		t.Fatalf("second=%+v", locs[1])
	}
}

func TestSetInventoryQuantityPostsBody(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"Available":3}`))
	}))
	defer srv.Close()

	c := NewShopifyClient(srv.URL)
	if err := c.SetInventoryQuantity(context.Background(), "shop-1", "99", 7, 0); err == nil {
		t.Fatal("expected location_id to be required")
	}
	if err := c.SetInventoryQuantity(context.Background(), "shop-1", "99", 7, 15); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/inventory/set" {
		t.Fatalf("got %s %s", gotMethod, gotPath)
	}
	if gotBody["govel_shop_id"] != "shop-1" || gotBody["variant_id"] != "99" {
		t.Fatalf("body=%v", gotBody)
	}
	if int(gotBody["quantity"].(float64)) != 7 {
		t.Fatalf("qty=%v", gotBody["quantity"])
	}
	if int(gotBody["location_id"].(float64)) != 15 {
		t.Fatalf("location_id=%v", gotBody["location_id"])
	}
}

func TestCreateOrderIncludesManualTransactionForPaidOrders(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/orders" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"ID":42}`))
	}))
	defer srv.Close()

	c := NewShopifyClient(srv.URL)
	_, err := c.CreateOrder(context.Background(), "shop-1", CreateOrderInput{
		FinancialStatus: "paid",
		LineItems: []CreateOrderLineItem{
			{Price: "19.95", Quantity: 2},
			{Price: "7.99", Quantity: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	transactions, ok := gotBody["transactions"].([]any)
	if !ok || len(transactions) != 1 {
		t.Fatalf("transactions=%v", gotBody["transactions"])
	}
	transaction, ok := transactions[0].(map[string]any)
	if !ok || transaction["kind"] != "sale" || transaction["status"] != "success" ||
		transaction["gateway"] != "manual" || transaction["amount"] != "47.89" {
		t.Fatalf("transaction=%v", transactions[0])
	}
}

func TestUpdateAndCreateProduct(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/products/"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ID":1,"Title":"x"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/products":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ID":42,"Title":"New","Variants":[{"ID":7,"SKU":"A"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewShopifyClient(srv.URL)
	if err := c.UpdateProductAttributes(context.Background(), "shop-1", "10", "20", map[string]any{"title": "T"}); err != nil {
		t.Fatal(err)
	}
	created, err := c.CreateProduct(context.Background(), "shop-1", CreateProductInput{
		Title: "New", Variants: []CreateVariantInput{{SKU: "A", Price: "1.00"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != 42 || len(created.Variants) != 1 || created.Variants[0].ID != 7 {
		t.Fatalf("created=%+v", created)
	}
	if len(paths) != 2 {
		t.Fatalf("paths=%v", paths)
	}
}

func TestRequireUseCaseMissingScopes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"capabilities": []map[string]any{{
				"use_case_id":     "catalog.inventory_write",
				"satisfied":       false,
				"missing_scopes":  []string{"write_inventory"},
				"granted_unknown": false,
			}},
		})
	}))
	defer srv.Close()

	c := NewShopifyClient(srv.URL)
	err := c.RequireUseCase(context.Background(), "shop-1", UseCaseInventoryWrite)
	if err == nil || !strings.Contains(err.Error(), "write_inventory") {
		t.Fatalf("err=%v", err)
	}
}
