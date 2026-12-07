package syncio

import (
	"context"
	"os"
)

// StoreMode values returned by OpenFromEnv.
const (
	StoreModePostgres = "postgres"
	StoreModeJSON     = "json"
	StoreModeDegraded = "degraded"
)

// OpenFromEnv opens Postgres when a DSN is configured, the JSON file only when
// SYNCIO_ALLOW_JSON_STORE=1, and otherwise a read-only in-memory store.
// A missing DSN is not a fatal startup error. Sync jobs must stay disabled
// in StoreModeDegraded (see ErrDatabaseNotConfigured).
func OpenFromEnv(ctx context.Context, jsonPath string) (*Store, string, error) {
	if dsn := ResolveDatabaseDSN(); dsn != "" {
		store, err := OpenPostgres(ctx, dsn)
		if err != nil {
			return nil, StoreModePostgres, err
		}
		return store, StoreModePostgres, nil
	}
	if os.Getenv("SYNCIO_ALLOW_JSON_STORE") == "1" {
		store, err := NewStore(jsonPath)
		if err != nil {
			return nil, StoreModeJSON, err
		}
		return store, StoreModeJSON, nil
	}
	return NewDegradedStore(), StoreModeDegraded, nil
}
