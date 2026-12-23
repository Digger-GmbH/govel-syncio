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
		case r.URL.Path == "/api/orders/11463" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 11463, Name: "#11463"})
		case r.URL.Path == "/api/orders/11466" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 11466, Name: "#11466"})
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

func TestSyncFulfillmentsCopiesLaterCloneTrackingWhenStoredCloneCancelled(t *testing.T) {
	var fulfillLines []map[string]any
	var trackingBodies []map[string]any
	var originalTrackingUpdates int
	one := int32(1)
	four := int32(4)
	zero := int32(0)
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
		case r.URL.Path == "/api/orders/10787" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{
				ID: 10787, Name: "#10787", CancelledAt: "2026-12-22T14:05:58Z",
				LineItems: []ShopifyLineItem{{SKU: "SKU-A", Quantity: 4, CurrentQuantity: &zero}},
			})
		case r.URL.Path == "/api/orders/10860" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{
				ID: 10860, Name: "#10860", CancelledAt: "2026-12-22T14:06:01Z",
				LineItems: []ShopifyLineItem{{SKU: "SKU-B", Quantity: 1, CurrentQuantity: &zero}},
			})
		case r.URL.Path == "/api/orders/11483" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(ShopifyOrder{
				ID: 11483, Name: "#11483", CancelledAt: "2026-12-22T16:06:33Z",
				Tags:      "#FW71878,partial,syncio",
				LineItems: []ShopifyLineItem{{SKU: "SKU-OLD", Quantity: 1, CurrentQuantity: &one}},
			})
		case r.URL.Path == "/api/orders/10787/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillments": []ShopifyFulfillment{}})
		case r.URL.Path == "/api/orders/10860/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillments": []ShopifyFulfillment{}})
		case r.URL.Path == "/api/orders/11483/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillments": []ShopifyFulfillment{}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet && r.URL.Query().Get("tag") == "#FW71878":
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{
				{
					ID: 9870, Name: "#9870", Tags: "#FW71878,syncio",
					LineItems: []ShopifyLineItem{{SKU: "SKU-OLD", Quantity: 1, CurrentQuantity: &one}},
				},
				{
					ID: 11463, Name: "#11463", Tags: "#FW71878,klon-von-10787,syncio",
					LineItems: []ShopifyLineItem{{SKU: "SKU-A", Quantity: 4, CurrentQuantity: &four}},
				},
				{
					ID: 11466, Name: "#11466", Tags: "#FW71878,klon-von-10860,syncio",
					LineItems: []ShopifyLineItem{{SKU: "SKU-B", Quantity: 1, CurrentQuantity: &one}},
				},
				{
					ID: 11483, Name: "#11483", CancelledAt: "2026-12-22T16:06:33Z", Tags: "#FW71878,partial,syncio",
					LineItems: []ShopifyLineItem{{SKU: "SKU-OLD", Quantity: 1, CurrentQuantity: &one}},
				},
			}})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Query().Get("tag"), "klon-von-"):
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
		case r.URL.Path == "/api/orders/11463/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 2, OrderID: 11463, TrackingNumber: "00340433930611011397", TrackingCompany: "DHL",
				}},
			})
		case r.URL.Path == "/api/orders/11466/fulfillments" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"fulfillments": []ShopifyFulfillment{{
					ID: 3, OrderID: 11466, TrackingNumber: "00340433930611011434", TrackingCompany: "DHL",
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
				},
			})
		case r.URL.Path == "/api/orders/71878/fulfill-lines" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			fulfillLines = append(fulfillLines, body)
			id := int64(100 + len(fulfillLines))
			_ = json.NewEncoder(w).Encode(ShopifyFulfillment{ID: id, OrderID: 71878})
		case strings.HasPrefix(r.URL.Path, "/api/fulfillments/") && strings.HasSuffix(r.URL.Path, "/tracking") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			trackingBodies = append(trackingBodies, body)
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
		{SKU: "SKU-A", Quantity: 4, PartialSourceOrderID: "10787", PartialSourceOrderName: "#10787"},
		{SKU: "SKU-B", Quantity: 1, PartialSourceOrderID: "10860", PartialSourceOrderName: "#10860"},
		{SKU: "SKU-OLD", Quantity: 1, PartialSourceOrderID: "11483", PartialSourceOrderName: "#11483"},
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
	if len(fulfillLines) != 2 || len(trackingBodies) != 2 {
		t.Fatalf("fulfillLines=%d trackingBodies=%v actions=%+v", len(fulfillLines), trackingBodies, res.Actions)
	}
	got := map[string]bool{}
	for _, body := range trackingBodies {
		num, _ := body["tracking_number"].(string)
		if num == "" {
			num, _ = body["TrackingNumber"].(string)
		}
		got[num] = true
	}
	if !got["00340433930611011397"] || !got["00340433930611011434"] {
		t.Fatalf("later clone tracking missing: %v actions=%+v", trackingBodies, res.Actions)
	}
	if got["OLDTRACK"] {
		t.Fatalf("copied original tracking from cancelled clone path: %v", trackingBodies)
	}
	maps := store.ListOrderMappings(conn.ID, "dest")
	if len(maps) != 1 || maps[0].LastTrackingNumber != "OLDTRACK" {
		t.Fatalf("mappings=%+v", maps)
	}
}
