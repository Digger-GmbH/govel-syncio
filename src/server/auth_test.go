package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Digger-GmbH/govel-syncio/src/syncio"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestMutatingHTTPRequiresAdminGroup(t *testing.T) {
	dir := t.TempDir()
	store, err := syncio.NewStore(filepath.Join(dir, "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHTTPServer(store, &syncio.Engine{Store: store}, nil, "")

	req := httptest.NewRequest(http.MethodPost, "/api/connections", bytes.NewBufferString(`{"groups":["admin"],"name":"x","source_shop_id":"s"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("body identity must not authorize: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("cors=%q", rec.Header().Get("Access-Control-Allow-Origin"))
	}

	req = httptest.NewRequest(http.MethodPost, "/api/connections", bytes.NewBufferString(`{"name":"x","source_shop_id":"s"}`))
	req.Header.Set("X-Govel-Groups", "staff, administration")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("administration group: %d %s", rec.Code, rec.Body.String())
	}

	get := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	grec := httptest.NewRecorder()
	h.ServeHTTP(grec, get)
	if grec.Code != http.StatusOK {
		t.Fatalf("read without group: %d", grec.Code)
	}
}

func TestConnectionRejectsBothMatchFlagsOff(t *testing.T) {
	store, err := syncio.NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHTTPServer(store, &syncio.Engine{Store: store}, nil, "")
	body := `{"name":"x","source_shop_id":"s","match_by_sku":false,"match_by_barcode":false}`
	req := httptest.NewRequest(http.MethodPost, "/api/connections", bytes.NewBufferString(body))
	req.Header.Set("X-Govel-Groups", "admin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "match_by_sku or match_by_barcode must be on") {
		t.Fatalf("body %s", rec.Body.String())
	}
	if len(store.List()) != 0 {
		t.Fatal("both-off connection was stored")
	}
}

func TestManualSKULink(t *testing.T) {
	store, err := syncio.NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(syncio.Connection{Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dest"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	h := NewHTTPServer(store, &syncio.Engine{Store: store}, nil, "")
	body := `{"connection_id":"` + conn.ID + `","destination_shop_id":"dest","match_key":"MANUAL-1","source_variant_id":"11","dest_variant_id":"22"}`
	req := httptest.NewRequest(http.MethodPost, "/api/mappings", bytes.NewBufferString(body))
	req.Header.Set("X-Govel-Groups", "admin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var saved syncio.ProductMapping
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.MatchKind != "manual" || saved.DestVariantID != "22" {
		t.Fatalf("%+v", saved)
	}
	if len(store.ListMappings(conn.ID, "dest")) != 1 {
		t.Fatal("mapping not stored")
	}
}

func TestWebhookSecretOrAdmin(t *testing.T) {
	t.Setenv("SYNCIO_WEBHOOK_SECRET", "sekrit")
	store, err := syncio.NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	// Engine with no matching connection still accepts the call.
	h := NewHTTPServer(store, &syncio.Engine{Store: store, Shopify: syncio.NewShopifyClient("http://127.0.0.1:1")}, nil, "")
	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/shopify", bytes.NewBufferString(`{"topic":"inventory_levels/update","govel_shop_id":"shop"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("open webhook: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/webhooks/shopify", bytes.NewBufferString(`{"topic":"inventory_levels/update","govel_shop_id":"shop"}`))
	req.Header.Set("X-Syncio-Webhook-Secret", "sekrit")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("secret: %d %s", rec.Code, rec.Body.String())
	}
	_ = ran
	_ = os.Getenv
}

func TestAdminInterceptor(t *testing.T) {
	ic := AdminUnaryInterceptor()
	info := &grpc.UnaryServerInfo{FullMethod: "/plugins.govel_syncio.v1.SyncioService/SyncInventory"}
	_, err := ic(context.Background(), nil, info, func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("err=%v", err)
	}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-govel-groups", "administration"))
	got, err := ic(ctx, nil, info, func(ctx context.Context, req any) (any, error) {
		return "ok", nil
	})
	if err != nil || got != "ok" {
		t.Fatalf("got=%v err=%v", got, err)
	}
	_, err = ic(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/plugins.govel_syncio.v1.SyncioService/ListConnections"}, func(ctx context.Context, req any) (any, error) {
		return "listed", nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
