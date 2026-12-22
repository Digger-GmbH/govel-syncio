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

func TestPartialOrderTransfersOnlyTheShortfall(t *testing.T) {
	sourceOrders := []ShopifyOrder{{
		ID: 900, Name: "#S900", Tags: "#FW1,syncio,forwarded",
		LineItems: []ShopifyLineItem{{SKU: "SKU-A", Quantity: 1, VariantID: 10, Title: "Tee"}},
	}}
	var posts []map[string]any
	var fulfills []map[string]any
	var destTags []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 10, "Available": 4},
				{"VariantID": 11, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": sourceOrders})
				return
			}
			if shop == "dest" && r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#FW1", Email: "a@b.c", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{
						{SKU: "SKU-A", Quantity: 2, VariantID: 21, Title: "Tee", Price: "10.00"},
						{SKU: "SKU-B", Quantity: 1, VariantID: 22, Title: "Cap", Price: "12.00"},
					},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			posts = append(posts, body)
			items, _ := body["line_items"].([]any)
			var lines []ShopifyLineItem
			for _, raw := range items {
				row, _ := raw.(map[string]any)
				lines = append(lines, ShopifyLineItem{
					SKU:       str(row["sku"]),
					Title:     str(row["title"]),
					Quantity:  int32(num(row["quantity"])),
					VariantID: int64(num(row["variant_id"])),
				})
			}
			var notes []NoteAttribute
			if raw, ok := body["note_attributes"].([]any); ok {
				for _, item := range raw {
					row, _ := item.(map[string]any)
					notes = append(notes, NoteAttribute{Name: str(row["name"]), Value: str(row["value"])})
				}
			}
			id := int64(8000 + len(posts))
			sourceOrders = append(sourceOrders, ShopifyOrder{
				ID: id, Name: "#P" + str(id), LineItems: lines, NoteAttributes: notes,
			})
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: id, Name: "#P" + str(id)})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/fulfill-lines"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			fulfills = append(fulfills, body)
			if !strings.Contains(r.URL.Path, "/api/orders/900/") {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "order_id": 900})
		case strings.HasSuffix(r.URL.Path, "/tags") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["path"] = r.URL.Path
			destTags = append(destTags, body)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, conn := partialTestStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || len(fulfills) != 1 || res.Partial != 1 || res.Applied != 1 {
		t.Fatalf("posts=%d fulfills=%d partial=%d applied=%d actions=%+v", len(posts), len(fulfills), res.Partial, res.Applied, res.Actions)
	}
	items, _ := posts[0]["line_items"].([]any)
	if len(items) != 2 {
		t.Fatalf("expected both missing SKUs on one order, got %#v", posts[0]["line_items"])
	}
	got := map[string]int{}
	for _, raw := range items {
		row := raw.(map[string]any)
		got[str(row["sku"])] = int(num(row["quantity"]))
		if str(row["sku"]) == "SKU-A" && int(num(row["variant_id"])) != 10 {
			t.Fatalf("SKU-A variant %#v", row)
		}
		if str(row["sku"]) == "SKU-B" && int(num(row["variant_id"])) != 11 {
			t.Fatalf("SKU-B variant %#v", row)
		}
	}
	if got["SKU-A"] != 1 || got["SKU-B"] != 1 {
		t.Fatalf("shortfall quantities %#v", got)
	}
	if len(destTags) != 1 || destTags[0]["path"] != "/api/orders/1/tags" || destTags[0]["govel_shop_id"] != "dest" {
		t.Fatalf("dest tags %#v", destTags)
	}
	partialTags, _ := destTags[0]["tags"].([]any)
	if len(partialTags) != 1 || partialTags[0] != "#P" {
		t.Fatalf("partial dest tag %#v", destTags[0]["tags"])
	}
	tags := str(posts[0]["tags"])
	for _, want := range []string{"#FW1", "frei-wild-shop-c1u3nst0.myshopify.com", "syncio", "forwarded", "partial"} {
		if !strings.Contains(tags, want) {
			t.Fatalf("partial tags %q missing %s", tags, want)
		}
	}
	notes, _ := posts[0]["note_attributes"].([]any)
	foundOriginal := false
	for _, item := range notes {
		row, _ := item.(map[string]any)
		if str(row["name"]) == partialOriginalNote && str(row["value"]) == "900" {
			foundOriginal = true
		}
	}
	if !foundOriginal {
		t.Fatalf("new order does not point at original ffhead order: %#v", notes)
	}
	lines, _ := fulfills[0]["lines"].([]any)
	if len(lines) != 2 {
		t.Fatalf("fulfillment lines %#v", fulfills[0])
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].SourceOrderID != "900" {
		t.Fatalf("original mapping changed: %+v", maps)
	}
	recs, err := parsePartialFulfillments(maps[0].PartialFulfillments)
	if err != nil || len(recs) != 2 {
		t.Fatalf("fulfillment record %+v err=%v", maps[0].PartialFulfillments, err)
	}
	sameOrder := recs[0].PartialSourceOrderID
	for _, rec := range recs {
		if rec.OriginalSourceOrderID != "900" || rec.PartialSourceOrderID == "" || rec.PartialSourceOrderID != sameOrder || rec.Quantity != 1 || !rec.Fulfilled {
			t.Fatalf("record %+v", rec)
		}
	}

	again, err := engine.ForwardOrders(context.Background(), conn.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || len(fulfills) != 1 || again.Partial != 0 || again.Applied != 0 {
		t.Fatalf("resent missing lines: posts=%d fulfills=%d partial=%d applied=%d", len(posts), len(fulfills), again.Partial, again.Applied)
	}
}

func TestPartialOrderDryRunCreatesNothing(t *testing.T) {
	var posts int
	srv := partialShopServer(t, &posts, []ShopifyOrder{{
		ID: 900, Name: "#S900", Tags: "#FW1",
		LineItems: []ShopifyLineItem{{SKU: "SKU-A", Quantity: 1, VariantID: 10}},
	}})
	defer srv.Close()
	store, conn := partialTestStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Partial != 1 || res.Applied != 0 {
		t.Fatalf("dry run posts=%d res=%+v", posts, res)
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].PartialFulfillments != "" || maps[0].SourceOrderID != "900" {
		t.Fatalf("dry run wrote a fulfillment record: %+v", maps)
	}
}

func TestPartialOrderStaysOffOtherShops(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "other.myshopify.com"},
				{ID: "dest", ShopDomain: "elsewhere.myshopify.com"},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 900, Name: "#S900", Tags: "#FW1",
					LineItems: []ShopifyLineItem{{SKU: "SKU-A", Quantity: 1}},
				}}})
				return
			}
			if r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#FW1", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{
						{SKU: "SKU-A", Quantity: 1, VariantID: 21},
						{SKU: "SKU-B", Quantity: 1, VariantID: 22},
					},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	store, conn := partialTestStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Partial != 0 {
		t.Fatalf("other shops transferred posts=%d partial=%d", posts, res.Partial)
	}
}

func partialTestStore(t *testing.T) (*Store, Connection) {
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
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "1", DestOrderName: "#FW1",
		SourceOrderID: "900", SourceOrderName: "#S900",
		DestInProgress: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, ln := range []struct{ dest, src, sku string }{
		{"21", "10", "SKU-A"},
		{"22", "11", "SKU-B"},
	} {
		if _, err := store.UpsertMapping(ProductMapping{
			ConnectionID: conn.ID, DestinationShopID: "dest",
			MatchKey: ln.sku, MatchKind: "sku",
			SourceVariantID: ln.src, DestVariantID: ln.dest,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return store, conn
}

func partialShopServer(t *testing.T, posts *int, source []ShopifyOrder) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 10, "Available": 4},
				{"VariantID": 11, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": source})
				return
			}
			if shop == "dest" && r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#FW1", FinancialStatus: "paid",
					LineItems: []ShopifyLineItem{
						{SKU: "SKU-A", Quantity: 2, VariantID: 21, Title: "Tee"},
						{SKU: "SKU-B", Quantity: 1, VariantID: 22, Title: "Cap"},
					},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			*posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 1})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestPartialIgnoresRemovedLineAndMatchesMappedVariant(t *testing.T) {
	zero := int32(0)
	one := int32(1)
	sourceOrders := []ShopifyOrder{{
		ID: 900, Name: "#S900", Tags: "#FW1,syncio,forwarded",
		LineItems: []ShopifyLineItem{{SKU: "31194-9999-1185-ONESIZE", Quantity: 1, VariantID: 10, Title: "Calendar"}},
	}}
	var posts []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 10, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": sourceOrders})
				return
			}
			if shop == "dest" && r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#FW1", Email: "a@b.c", FinancialStatus: "paid", FulfillmentStatus: "unfulfilled",
					Tags: "STOQ-preorder",
					LineItems: []ShopifyLineItem{
						{SKU: "31194-9999-1185-M", Quantity: 1, CurrentQuantity: &zero, VariantID: 21, Title: "Calendar", Price: "10.00"},
						{SKU: "31194-9999-1185-ONESIZE", Quantity: 1, CurrentQuantity: &one, VariantID: 21, Title: "Calendar", Price: "10.00"},
					},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			posts = append(posts, body)
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 8001, Name: "#P8001"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store, conn := partialTestStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 0 || res.Partial != 0 {
		t.Fatalf("removed calendar was forwarded again: posts=%d partial=%d actions=%+v", len(posts), res.Partial, res.Actions)
	}
}

func TestPartialSkipsFulfilledDestOrder(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 10, "Available": 4},
				{"VariantID": 11, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 900, Name: "#S900", Tags: "#FW1",
					LineItems: []ShopifyLineItem{{SKU: "SKU-A", Quantity: 1, VariantID: 10}},
				}}})
				return
			}
			if r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#FW1", FinancialStatus: "paid", FulfillmentStatus: "fulfilled",
					LineItems: []ShopifyLineItem{
						{SKU: "SKU-A", Quantity: 1, VariantID: 21},
						{SKU: "SKU-B", Quantity: 1, VariantID: 22},
					},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 1})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	store, conn := partialTestStore(t)
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Partial != 0 {
		t.Fatalf("fulfilled dest order forwarded posts=%d partial=%d", posts, res.Partial)
	}
}

func TestPartialDoesNotResendBestandVariantAlreadyOnOriginal(t *testing.T) {
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/products" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"products": []ShopifyProduct{{
					Title: "Bestand 01274 Auto, Eisschutz",
					Variants: []ShopifyVariant{{
						ID: 56380731523413, Title: "ONESIZE", SKU: "31302-9999-9000-ONESIZE",
					}},
				}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 56380731523413, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			if r.URL.Query().Get("govel_shop_id") == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 900, Name: "#S900", Tags: "#FW1",
					LineItems: []ShopifyLineItem{{
						SKU: "31302-9999-9000-ONESIZE", Quantity: 1, VariantID: 56380731523413, Title: "Bestand 01274",
					}},
				}}})
				return
			}
			if r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#FW1", FinancialStatus: "paid", FulfillmentStatus: "unfulfilled",
					LineItems: []ShopifyLineItem{{
						SKU: "01274", Quantity: 1, VariantID: 59096892703064, Title: "Frei.Wild - Auto, Eisschutz", Price: "10.00",
					}},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 1})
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
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "1", DestOrderName: "#FW1",
		SourceOrderID: "900", SourceOrderName: "#S900",
		DestInProgress: true,
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Partial != 0 {
		t.Fatalf("Bestand variant already on original was forwarded again posts=%d partial=%d actions=%+v", posts, res.Partial, res.Actions)
	}
}

func TestPartialSkipsVariantAlreadyOnLaterTaggedCopy(t *testing.T) {
	zero := int32(0)
	one := int32(1)
	sourceOrders := []ShopifyOrder{
		{
			ID: 900, Name: "#S900", Tags: "#4735686,syncio,forwarded",
			CancelledAt: "2026-12-22T14:05:57Z",
			LineItems: []ShopifyLineItem{{
				SKU: "73417-XL", Quantity: 1, CurrentQuantity: &zero, VariantID: 10, Title: "Gold tee",
			}},
		},
		{
			ID: 949, Name: "#S949", Tags: "#4735686,syncio,forwarded",
			LineItems: []ShopifyLineItem{{
				SKU: "31177-9999-9000-XL", Quantity: 1, CurrentQuantity: &one, VariantID: 10, Title: "Gold tee",
			}},
		},
	}
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 10, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": sourceOrders})
				return
			}
			if r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#4735686", FinancialStatus: "paid", FulfillmentStatus: "unfulfilled",
					LineItems: []ShopifyLineItem{{
						SKU: "73417-XL", Quantity: 1, CurrentQuantity: &one, VariantID: 21, Title: "Gold tee", Price: "10.00",
					}},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 1})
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
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "1", DestOrderName: "#4735686",
		SourceOrderID: "900", SourceOrderName: "#S900",
		DestInProgress: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		MatchKey: "73417-XL", MatchKind: "sku",
		SourceVariantID: "10", DestVariantID: "21",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Partial != 0 {
		t.Fatalf("later tagged copy already holds the mapped variant: posts=%d partial=%d actions=%+v", posts, res.Partial, res.Actions)
	}
}

func TestPartialUsesLiveTaggedCopyMissingFromCache(t *testing.T) {
	zero := int32(0)
	one := int32(1)
	cached := []ShopifyOrder{{
		ID: 900, Name: "#S900", Tags: "#4735686,syncio,forwarded",
		CancelledAt: "2026-12-22T14:05:57Z",
		LineItems: []ShopifyLineItem{{
			SKU: "73417-XL", Quantity: 1, CurrentQuantity: &zero, VariantID: 10, Title: "Gold tee",
		}},
	}}
	liveCopy := ShopifyOrder{
		ID: 949, Name: "#S949", Tags: "#4735686,syncio,forwarded",
		LineItems: []ShopifyLineItem{{
			SKU: "31177-9999-9000-XL", Quantity: 1, CurrentQuantity: &one, VariantID: 10, Title: "Gold tee",
		}},
	}
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/shops":
			_ = json.NewEncoder(w).Encode(map[string]any{"shops": []ShopifyShop{
				{ID: "src", ShopDomain: "ffhead.myshopify.com"},
				{ID: "dest", ShopDomain: "frei-wild-shop-c1u3nst0.myshopify.com"},
			}})
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/inventory/levels":
			_ = json.NewEncoder(w).Encode(map[string]any{"levels": []map[string]any{
				{"VariantID": 10, "Available": 4},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			if shop == "src" && r.URL.Query().Get("tag") != "" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{cached[0], liveCopy}})
				return
			}
			if shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": cached})
				return
			}
			if r.URL.Query().Get("financial_status") == "paid" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{{
					ID: 1, Name: "#4735686", FinancialStatus: "paid", FulfillmentStatus: "unfulfilled",
					LineItems: []ShopifyLineItem{{
						SKU: "73417-XL", Quantity: 1, CurrentQuantity: &one, VariantID: 21, Title: "Gold tee", Price: "10.00",
					}},
				}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			posts++
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 1})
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
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "1", DestOrderName: "#4735686",
		SourceOrderID: "900", SourceOrderName: "#S900",
		DestInProgress: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		MatchKey: "73417-XL", MatchKind: "sku",
		SourceVariantID: "10", DestVariantID: "21",
	}); err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if posts != 0 || res.Partial != 0 {
		t.Fatalf("live tagged copy missing from cache was treated as missing: posts=%d partial=%d actions=%+v", posts, res.Partial, res.Actions)
	}
}

func TestPartialSourceTagsKeepForwardTags(t *testing.T) {
	got := partialSourceTags("STOQ-preorder", "#FW70610", "frei-wild-shop-c1u3nst0.myshopify.com")
	want := "STOQ-preorder,#FW70610,frei-wild-shop-c1u3nst0.myshopify.com,syncio,forwarded,partial"
	if got != want {
		t.Fatalf("tags %q", got)
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func num(v any) float64 {
	n, _ := v.(float64)
	return n
}
