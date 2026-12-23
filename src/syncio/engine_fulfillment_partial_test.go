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

func TestSyncFulfillmentsCopiesPartialCloneTracking(t *testing.T) {
	var fulfillLines []map[string]any
	var trackingPosts []string
	var originalTrackingUpdates int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{
					"use_case_id": "orders.fulfillment_write", "satisfied": true,
				}},
			})
		case r.URL.Path == "/api/orders/9870/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 1, OrderID: 9870, TrackingNumber: "OLDTRACK", TrackingCompany: "DHL",
				}},
			})
		case r.URL.Path == "/api/orders/11463/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 2, OrderID: 11463, TrackingNumber: "CLONE-A", TrackingCompany: "DHL",
				}},
			})
		case r.URL.Path == "/api/orders/11466/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 3, OrderID: 11466, TrackingNumber: "CLONE-B", TrackingCompany: "DHL",
				}},
			})
		case r.URL.Path == "/api/orders/71878/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 10, OrderID: 71878, TrackingNumber: "OLDTRACK", TrackingCompany: "DHL",
				}},
			})
		case r.URL.Path == "/api/orders/71878" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{
				ID: 71878, Name: "#FW71878",
				LineItems: []ShopifyLineItem{
					{SKU: "SKU-OLD", VariantID: 1, Quantity: 1},
					{SKU: "SKU-A", VariantID: 21, Quantity: 4},
					{SKU: "SKU-B", VariantID: 22, Quantity: 1},
					{SKU: "SKU-JACKET", VariantID: 23, Quantity: 1},
				},
			})
		case r.URL.Path == "/api/orders/71878/fulfill-lines" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			fulfillLines = append(fulfillLines, body)
			id := int64(100 + len(fulfillLines))
			_ = json.NewEncoder(w).Encode(ShopifyFulfillment{ID: id, OrderID: 71878})
		case strings.HasPrefix(r.URL.Path, "/api/fulfillments/") && strings.HasSuffix(r.URL.Path, "/tracking") && r.Method == http.MethodPost:
			trackingPosts = append(trackingPosts, r.URL.Path)
			if r.URL.Path == "/api/fulfillments/10/tracking" {
				originalTrackingUpdates++
			}
			_ = json.NewEncoder(w).Encode(ShopifyFulfillment{ID: 1, OrderID: 71878})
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
	partials, err := json.Marshal([]partialFulfillment{
		{SKU: "SKU-A", Quantity: 4, PartialSourceOrderID: "11463", PartialSourceOrderName: "#11463"},
		{SKU: "SKU-B", Quantity: 1, PartialSourceOrderID: "11466", PartialSourceOrderName: "#11466"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertOrderMapping(OrderMapping{
		ConnectionID: conn.ID, DestinationShopID: "dest",
		DestOrderID: "71878", DestOrderName: "#FW71878",
		SourceOrderID: "9870", SourceOrderName: "#9870",
		LastTrackingNumber:  "OLDTRACK",
		PartialFulfillments: string(partials),
	}); err != nil {
		t.Fatal(err)
	}

	engine := &Engine{Store: store, Shopify: NewShopifyClient(srv.URL)}
	res, err := engine.SyncFulfillments(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 2 {
		t.Fatalf("res=%+v", res)
	}
	if originalTrackingUpdates != 0 {
		t.Fatalf("older tracking was rewritten: %d", originalTrackingUpdates)
	}
	if len(fulfillLines) != 2 || len(trackingPosts) != 2 {
		t.Fatalf("fulfillLines=%d trackingPosts=%v", len(fulfillLines), trackingPosts)
	}
	if trackingPosts[0] != "/api/fulfillments/101/tracking" || trackingPosts[1] != "/api/fulfillments/102/tracking" {
		t.Fatalf("trackingPosts=%v", trackingPosts)
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].LastTrackingNumber != "OLDTRACK" {
		t.Fatalf("mappings=%+v", maps)
	}
}
