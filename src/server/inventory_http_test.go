package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Digger-GmbH/govel-syncio/src/syncio"
)

func TestInventoryPostReturnsJSONWhileTheSyncIsStillRunning(t *testing.T) {
	entered := make(chan struct{})
	var enterOnce sync.Once
	release := make(chan struct{})
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo)

	shopifySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enterOnce.Do(func() { close(entered) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"products":[]}`))
	}))
	t.Cleanup(shopifySrv.Close)

	store, err := syncio.NewStore(filepath.Join(t.TempDir(), "connections.json"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := store.Upsert(syncio.Connection{
		Name:                 "Frei Wild",
		SourceShopID:         "source",
		DestinationShopIDs:   []string{"dest"},
		Enabled:              true,
		InventorySyncEnabled: true,
		MatchBySKU:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := syncio.NewShopifyClient(shopifySrv.URL)
	client.MaxAttempts = 1
	h := NewHTTPServer(store, &syncio.Engine{Store: store, Shopify: client}, client, "")

	req := httptest.NewRequest(http.MethodPost, "/api/jobs/sync-inventory", strings.NewReader(`{"connection_id":"`+conn.ID+`"}`))
	rec := httptest.NewRecorder()
	started := time.Now()
	h.Mux.ServeHTTP(rec, req)
	if time.Since(started) > time.Second {
		t.Fatalf("post blocked for %s", time.Since(started))
	}
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"status":"running"`) || strings.Contains(strings.ToLower(body), "<!doctype") {
		t.Fatalf("body %s", body)
	}

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("inventory sync did not reach shopify")
	}
	letGo()

	deadline := time.Now().Add(3 * time.Second)
	var got string
	var code int
	for time.Now().Before(deadline) {
		req = httptest.NewRequest(http.MethodGet, "/api/jobs/sync-inventory?connection_id="+conn.ID, nil)
		rec = httptest.NewRecorder()
		h.Mux.ServeHTTP(rec, req)
		code = rec.Code
		got = rec.Body.String()
		if code == http.StatusOK && !strings.Contains(got, `"status":"running"`) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if code != http.StatusOK || strings.Contains(got, `"status":"running"`) {
		t.Fatalf("status %d body %s", code, got)
	}
	if strings.Contains(strings.ToLower(got), "<!doctype") || strings.Contains(got, "ie6") {
		t.Fatalf("result dumped html: %s", got)
	}
	if !strings.Contains(got, "conflict_policy") {
		t.Fatalf("result %s", got)
	}
}
