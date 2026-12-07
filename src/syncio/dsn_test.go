package syncio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDatabaseDSNHostNames(t *testing.T) {
	keys := []string{
		"DATABASE_URL", "PLUGIN_DATABASE_URL", "GOVEL_DATABASE_URL",
		"PG_DATABASE_URL", "POSTGRES_URL",
		"DB_HOST", "DB_USER", "DB_NAME", "DB_PASSWORD", "DB_PORT", "DB_SSLMODE",
		"PGHOST", "PGUSER", "PGDATABASE", "PGPASSWORD", "PGPORT", "PGSSLMODE",
	}
	for _, k := range keys {
		t.Setenv(k, "")
	}

	if got := ResolveDatabaseDSN(); got != "" {
		t.Fatalf("empty env got %q", got)
	}

	t.Setenv("PG_DATABASE_URL", "postgres://hasura@postgres:5432/govel?sslmode=disable")
	if got := ResolveDatabaseDSN(); got != "postgres://hasura@postgres:5432/govel?sslmode=disable" {
		t.Fatalf("PG_DATABASE_URL: %q", got)
	}

	t.Setenv("DATABASE_URL", "postgres://plugin@db/govel")
	if got := ResolveDatabaseDSN(); got != "postgres://plugin@db/govel" {
		t.Fatalf("DATABASE_URL wins over PG_DATABASE_URL: %q", got)
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("PG_DATABASE_URL", "")

	t.Setenv("DB_HOST", "postgres")
	t.Setenv("DB_USER", "govel")
	t.Setenv("DB_NAME", "govel")
	t.Setenv("DB_PASSWORD", "s3cret")
	got := ResolveDatabaseDSN()
	want := "postgres://govel:s3cret@postgres:5432/govel?sslmode=disable"
	if got != want {
		t.Fatalf("parts: got %q want %q", got, want)
	}
}

func TestOpenFromEnvDegradedDoesNotWriteJSON(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("PLUGIN_DATABASE_URL", "")
	t.Setenv("GOVEL_DATABASE_URL", "")
	t.Setenv("PG_DATABASE_URL", "")
	t.Setenv("POSTGRES_URL", "")
	t.Setenv("DB_HOST", "")
	t.Setenv("DB_USER", "")
	t.Setenv("DB_NAME", "")
	t.Setenv("PGHOST", "")
	t.Setenv("PGUSER", "")
	t.Setenv("PGDATABASE", "")
	t.Setenv("SYNCIO_ALLOW_JSON_STORE", "")

	dir := t.TempDir()
	path := filepath.Join(dir, "connections.json")
	store, mode, err := OpenFromEnv(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if mode != StoreModeDegraded {
		t.Fatalf("mode %s", mode)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("degraded mode wrote %s: %v", path, err)
	}
	if _, err := store.Upsert(Connection{Name: "x", SourceShopID: "s"}); !errors.Is(err, ErrDatabaseNotConfigured) {
		t.Fatalf("upsert: %v", err)
	}
	if store.Delete("nope") {
		t.Fatal("delete should refuse")
	}

	eng := &Engine{Store: store, SyncDisabled: ErrDatabaseNotConfigured.Error()}
	if _, err := eng.SyncInventory(context.Background(), "c", false); !errors.Is(err, ErrDatabaseNotConfigured) {
		t.Fatalf("sync: %v", err)
	}
	if rep := eng.RunScheduled(context.Background()); rep != nil {
		t.Fatalf("scheduled ran: %+v", rep)
	}
}

func TestOpenFromEnvJSONFlag(t *testing.T) {
	for _, k := range []string{
		"DATABASE_URL", "PLUGIN_DATABASE_URL", "GOVEL_DATABASE_URL", "PG_DATABASE_URL", "POSTGRES_URL",
		"DB_HOST", "DB_USER", "DB_NAME", "PGHOST", "PGUSER", "PGDATABASE",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("SYNCIO_ALLOW_JSON_STORE", "1")

	path := filepath.Join(t.TempDir(), "connections.json")
	store, mode, err := OpenFromEnv(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if mode != StoreModeJSON {
		t.Fatalf("mode %s", mode)
	}
	if _, err := store.Upsert(Connection{Name: "x", SourceShopID: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
