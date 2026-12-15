package syncio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestForwardHoldDelayCancelAndWindow(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	paid := time.Date(2026, 12, 15, 16, 0, 0, 0, loc)
	order := ShopifyOrder{ProcessedAt: paid.UTC().Format(time.RFC3339)}
	dest := Destination{ForwardDelayMinutes: 30}
	if got := forwardHoldReason(paid.Add(10*time.Minute), order, dest); !strings.Contains(got, "waiting 30 minutes") {
		t.Fatalf("delay hold = %q", got)
	}
	if got := forwardHoldReason(paid.Add(30*time.Minute), order, dest); got != "" {
		t.Fatalf("delay elapsed = %q", got)
	}
	order.CancelReason = "customer"
	if got := forwardHoldReason(paid.Add(time.Hour), order, dest); got != "cancelled" {
		t.Fatalf("cancel = %q", got)
	}
	order.CancelReason = ""
	window := Destination{
		ForwardDelayMinutes: 0,
		TransferWindowStart: "02:00",
		TransferWindowEnd:   "06:00",
		TransferWindowTZ:    "Europe/Berlin",
	}
	at1600 := time.Date(2026, 12, 15, 16, 0, 0, 0, loc)
	if got := forwardHoldReason(at1600, ShopifyOrder{}, window); !strings.Contains(got, "outside transfer window 02:00-06:00") {
		t.Fatalf("window = %q", got)
	}
	at0300 := time.Date(2026, 12, 16, 3, 0, 0, 0, loc)
	if got := forwardHoldReason(at0300, ShopifyOrder{}, window); got != "" {
		t.Fatalf("inside window = %q", got)
	}
	overnight := Destination{TransferWindowStart: "22:00", TransferWindowEnd: "06:00", TransferWindowTZ: "Europe/Berlin"}
	if got := forwardHoldReason(at1600, ShopifyOrder{}, overnight); !strings.Contains(got, "outside transfer window") {
		t.Fatalf("afternoon vs overnight = %q", got)
	}
	if got := forwardHoldReason(at0300, ShopifyOrder{}, overnight); got != "" {
		t.Fatalf("overnight inside = %q", got)
	}
}

func TestNormalizeDestinationWindow(t *testing.T) {
	_, err := normalizeDestinations(Connection{Destinations: []Destination{{
		ShopID: "dest", TransferWindowStart: "02:00",
	}}})
	if err == nil || !strings.Contains(err.Error(), "both a start and an end") {
		t.Fatalf("one-sided window err = %v", err)
	}
	got, err := normalizeDestinations(Connection{DestinationShopIDs: []string{"dest"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Destinations) != 1 || got.Destinations[0].ForwardDelayMinutes != 0 || got.Destinations[0].TransferWindowStart != "" {
		t.Fatalf("default dest = %+v", got.Destinations)
	}
}

func TestForwardRespectsDelayWindowAndMarksDestination(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	var creates []map[string]any
	var progress []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/capabilities"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"capabilities": []map[string]any{{"use_case_id": "orders.write", "satisfied": true}},
			})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodGet:
			shop := r.URL.Query().Get("govel_shop_id")
			fin := r.URL.Query().Get("financial_status")
			if fin == "partially_paid" || shop == "src" {
				_ = json.NewEncoder(w).Encode(map[string]any{"orders": []ShopifyOrder{}})
				return
			}
			paidAt := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC).Format(time.RFC3339)
			orders := []ShopifyOrder{}
			switch shop {
			case "early":
				orders = []ShopifyOrder{{
					ID: 1, Name: "#1", FinancialStatus: "paid", ProcessedAt: paidAt,
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "A"}},
				}}
			case "ready":
				orders = []ShopifyOrder{{
					ID: 2, Name: "#2", FinancialStatus: "paid", ProcessedAt: paidAt,
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "A"}},
				}}
			case "cancelled":
				orders = []ShopifyOrder{{
					ID: 3, Name: "#3", FinancialStatus: "paid", ProcessedAt: paidAt, CancelReason: "customer",
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "A"}},
				}}
			case "later":
				orders = []ShopifyOrder{{
					ID: 4, Name: "#4", FinancialStatus: "paid", ProcessedAt: paidAt,
					LineItems: []ShopifyLineItem{{VariantID: 22, Quantity: 1, SKU: "A"}},
				}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"orders": orders})
		case r.URL.Path == "/api/orders" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			creates = append(creates, body)
			if _, ok := body["fulfillment_status"]; ok {
				t.Errorf("source order must stay unfulfilled: %#v", body)
			}
			_ = json.NewEncoder(w).Encode(ShopifyOrder{ID: 5000 + int64(len(creates)), Name: "#S"})
		case strings.HasSuffix(r.URL.Path, "/in-progress") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			progress = append(progress, body)
			_ = json.NewEncoder(w).Encode(map[string]any{"fulfillment_status": "in_progress"})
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
		Name: "c", SourceShopID: "src",
		Enabled: true, OrderForwardingEnabled: true,
		Destinations: []Destination{
			{ShopID: "early", ForwardDelayMinutes: 120},
			{ShopID: "ready", ForwardDelayMinutes: 30},
			{ShopID: "cancelled", ForwardDelayMinutes: 0},
			{ShopID: "later", ForwardDelayMinutes: 0, TransferWindowStart: "02:00", TransferWindowEnd: "06:00", TransferWindowTZ: "Europe/Berlin"},
		},
		LocationLinks: []LocationLink{
			{DestinationShopID: "early", SourceLocationID: "10", DestLocationID: "20"},
			{DestinationShopID: "ready", SourceLocationID: "10", DestLocationID: "20"},
			{DestinationShopID: "cancelled", SourceLocationID: "10", DestLocationID: "20"},
			{DestinationShopID: "later", SourceLocationID: "10", DestLocationID: "20"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertMapping(ProductMapping{
		ConnectionID: conn.ID, DestinationShopID: "early", MatchKey: "A", MatchKind: "sku",
		SourceVariantID: "11", DestVariantID: "22",
	}); err != nil {
		t.Fatal(err)
	}
	for _, shop := range []string{"ready", "cancelled", "later"} {
		if _, err := store.UpsertMapping(ProductMapping{
			ConnectionID: conn.ID, DestinationShopID: shop, MatchKey: "A", MatchKind: "sku",
			SourceVariantID: "11", DestVariantID: "22",
		}); err != nil {
			t.Fatal(err)
		}
	}
	engine := &Engine{
		Store: store, Shopify: NewShopifyClient(srv.URL),
		Now: func() time.Time { return time.Date(2026, 12, 15, 16, 0, 0, 0, loc) },
	}
	res, err := engine.ForwardOrders(context.Background(), conn.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 1 || len(creates) != 1 {
		t.Fatalf("applied=%d creates=%d res=%+v", res.Applied, len(creates), res.Actions)
	}
	if creates[0]["govel_shop_id"] != "src" {
		t.Fatalf("source shop = %#v", creates[0]["govel_shop_id"])
	}
	if len(progress) != 1 || progress[0]["govel_shop_id"] != "ready" || progress[0]["fulfillment_status"] != "in_progress" {
		t.Fatalf("progress = %#v", progress)
	}
	reasons := map[string]string{}
	for _, a := range res.Actions {
		reasons[a.DestinationShopID] = a.Reason
	}
	if !strings.Contains(reasons["early"], "waiting 120 minutes") {
		t.Fatalf("early = %q", reasons["early"])
	}
	if reasons["cancelled"] != "cancelled" {
		t.Fatalf("cancelled = %q", reasons["cancelled"])
	}
	if !strings.Contains(reasons["later"], "outside transfer window 02:00-06:00") {
		t.Fatalf("later = %q", reasons["later"])
	}
	if maps := store.ListOrderMappings(conn.ID, "ready"); len(maps) != 1 || !maps[0].DestInProgress {
		t.Fatalf("ready mapping = %+v", maps)
	}
	if maps := store.ListOrderMappings(conn.ID, "early"); len(maps) != 0 {
		t.Fatalf("early was forwarded: %+v", maps)
	}
	if maps := store.ListOrderMappings(conn.ID, "cancelled"); len(maps) != 0 {
		t.Fatalf("cancelled was forwarded: %+v", maps)
	}
	if maps := store.ListOrderMappings(conn.ID, "later"); len(maps) != 0 {
		t.Fatalf("outside window was forwarded: %+v", maps)
	}
}
