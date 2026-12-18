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

func TestBestandArticleAndVariantPick(t *testing.T) {
	article, size, ok := bestandArticle("01274")
	if !ok || article != "01274" || size != "" {
		t.Fatalf("article %q %q %v", article, size, ok)
	}
	article, size, ok = bestandArticle("05665-L")
	if !ok || article != "05665" || size != "L" {
		t.Fatalf("sized %q %q %v", article, size, ok)
	}
	if _, _, ok := bestandArticle("31067-9999-1244-M"); ok {
		t.Fatal("warehouse sku was treated as a Bestand article")
	}
	products := []ShopifyProduct{{
		Title:    "Bestand 012740 Something else",
		Variants: []ShopifyVariant{{ID: 1, Title: "ONESIZE", SKU: "nope"}},
	}, {
		Title:    "Bestand 01274 Auto, Eisschutz",
		Variants: []ShopifyVariant{{ID: 56380731523413, Title: "ONESIZE", SKU: "31302-9999-9000-ONESIZE"}},
	}}
	id, found := pickBestandVariant(products, "01274", "")
	if !found || id != 56380731523413 {
		t.Fatalf("onesize %d %v", id, found)
	}
	sized := []ShopifyProduct{{
		Title: "Bestand 05665 Sieger 2.0, Sweater ohne Kapuze",
		Variants: []ShopifyVariant{
			{ID: 10, Title: "M", SKU: "31104-9999-9000-M"},
			{ID: 11, Title: "L", SKU: "31104-9999-9000-L"},
		},
	}}
	id, found = pickBestandVariant(sized, "05665", "L")
	if !found || id != 11 {
		t.Fatalf("size L %d %v", id, found)
	}
	id, found = pickBestandVariant(sized, "05665", "XL")
	if found || id != 0 {
		t.Fatalf("missing size %d %v", id, found)
	}
}

func TestForwardResolvesBestandArticleWithoutMapping(t *testing.T) {
	var created map[string]any
	var titleQuery string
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
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet:
			titleQuery = r.URL.Query().Get("title")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					Title: "Bestand 01274 Auto, Eisschutz",
					Variants: []ShopifyVariant{{
						ID: 56380731523413, Title: "ONESIZE", SKU: "31302-9999-9000-ONESIZE",
					}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" || r.URL.Query().Get("financial_status") == "partially_paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"orders": []ShopifyOrder{{
					ID: 1, Name: "#4735987", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{{
						VariantID: 59096892703064, Quantity: 1, SKU: "01274", Title: "Frei.Wild - Auto, Eisschutz",
					}},
				}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&created)
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 10770, Name: "#10770"})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"levels": []map[string]any{{"VariantID": 56380731523413, "Available": 4}},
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
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || res.Blocked != 0 {
		t.Fatalf("res=%+v title %q", res, titleQuery)
	}
	if titleQuery != "Bestand 01274" {
		t.Fatalf("title query %q", titleQuery)
	}
	items, _ := created["line_items"].([]any)
	if len(items) != 1 {
		t.Fatalf("created %#v", created)
	}
	line, _ := items[0].(map[string]any)
	if line["variant_id"] != float64(56380731523413) {
		t.Fatalf("line %#v", line)
	}
}
