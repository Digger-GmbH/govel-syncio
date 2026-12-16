package main

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/Digger-GmbH/govel-syncio/proto"
	"github.com/Digger-GmbH/govel-syncio/src/server"
	"github.com/Digger-GmbH/govel-syncio/src/syncio"
	"google.golang.org/grpc"
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	storePath := env("CONNECTIONS_STORE_PATH", "data/connections.json")
	store, mode, err := syncio.OpenFromEnv(context.Background(), storePath)
	if err != nil {
		log.Fatalf("state store (%s): %v", mode, err)
	}
	switch mode {
	case syncio.StoreModePostgres:
		log.Printf("state store: postgres manifest tables")
	case syncio.StoreModeJSON:
		log.Printf("SYNCIO_ALLOW_JSON_STORE=1: JSON file %s is dropped on pod restart without a volume", storePath)
	case syncio.StoreModeDegraded:
		log.Printf("degraded: no Postgres DSN (accepted: DATABASE_URL, PLUGIN_DATABASE_URL, GOVEL_DATABASE_URL, PG_DATABASE_URL, POSTGRES_URL, or DB_HOST+DB_USER+DB_NAME). Serving health, dashboard, and / without persisting. Sync jobs are disabled. SYNCIO_ALLOW_JSON_STORE=1 is local-only.")
	default:
		log.Fatalf("unknown store mode %q", mode)
	}
	if mode == syncio.StoreModeDegraded {
		if os.Getenv("SYNCIO_CONNECTIONS_JSON") != "" {
			log.Printf("ignoring SYNCIO_CONNECTIONS_JSON: no database, and the JSON store is not enabled")
		}
	} else if err := store.BootstrapFromJSON(os.Getenv("SYNCIO_CONNECTIONS_JSON")); err != nil {
		log.Fatalf("bootstrap connections: %v", err)
	}

	shopify := syncio.NewShopifyClient(syncio.ResolveShopifyBase(os.Getenv("SHOPIFY_HTTP_BASE"), syncio.InKubernetes()))
	engine := &syncio.Engine{Store: store, Shopify: shopify}
	if mode == syncio.StoreModeDegraded {
		engine.SyncDisabled = syncio.ErrDatabaseNotConfigured.Error()
	}
	grpcSrv := server.NewGRPCServer(store, engine)

	grpcAddr := env("GRPC_ADDR", ":50051")
	lis, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		log.Fatalf("listen gRPC: %v", err)
	}
	gs := grpc.NewServer(grpc.UnaryInterceptor(server.AdminUnaryInterceptor()))
	proto.RegisterSyncioServiceServer(gs, grpcSrv)
	if engine.SyncDisabled != "" {
		log.Printf("in-process schedule not started: %s", engine.SyncDisabled)
	} else {
		startSchedule(engine)
	}

	go func() {
		log.Printf("gRPC listening on %s", grpcAddr)
		if err := gs.Serve(lis); err != nil {
			log.Fatalf("gRPC serve: %v", err)
		}
	}()

	httpSrv := server.NewHTTPServer(store, engine, shopify, "assets")
	httpSrv.StoreMode = mode
	httpAddr := env("HTTP_ADDR", ":8080")
	log.Printf("HTTP listening on %s (Admin SPA + JSON API); shopify=%s", httpAddr, shopify.BaseURL)
	if err := http.ListenAndServe(httpAddr, httpSrv); err != nil {
		log.Fatalf("HTTP serve: %v", err)
	}
}

func startSchedule(engine *syncio.Engine) {
	raw := env("SYNCIO_SCHEDULE_INTERVAL", "15m")
	if raw == "0" || raw == "off" {
		log.Printf("in-process schedule disabled; POST /api/jobs/scheduled still runs a pass")
		return
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		log.Printf("invalid SYNCIO_SCHEDULE_INTERVAL %q: %v", raw, err)
		return
	}
	go func() {
		t := time.NewTicker(d)
		defer t.Stop()
		for range t.C {
			rep := engine.RunScheduled(context.Background())
			log.Printf("scheduled sync pass connections=%d", len(rep))
		}
	}()
	log.Printf("in-process schedule every %s (host can also POST /api/jobs/scheduled)", d)
}
