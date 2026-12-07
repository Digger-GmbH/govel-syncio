package syncio

import (
	"net/url"
	"os"
	"strings"
)

// ResolveDatabaseDSN returns the Postgres DSN for the manifest tables.
// Accepted sources, in order: DATABASE_URL, PLUGIN_DATABASE_URL, GOVEL_DATABASE_URL,
// PG_DATABASE_URL (host Hasura / metadata convention), POSTGRES_URL, then
// DB_HOST/DB_USER/DB_NAME (or the PG* equivalents).
//
// The host plugin runner does not copy its own database config into the
// container. It only injects plugin_env_vars values (and non-empty defaults)
// plus plugins/<id>/runtime.env and .env. These names are accepted so a value
// set under the host's name is used. An empty result means degraded mode.
func ResolveDatabaseDSN() string {
	for _, k := range []string{"DATABASE_URL", "PLUGIN_DATABASE_URL", "GOVEL_DATABASE_URL", "PG_DATABASE_URL", "POSTGRES_URL"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	host := firstEnv("DB_HOST", "PGHOST")
	name := firstEnv("DB_NAME", "PGDATABASE")
	user := firstEnv("DB_USER", "PGUSER")
	if host == "" || name == "" || user == "" {
		return ""
	}
	pass := firstEnv("DB_PASSWORD", "PGPASSWORD")
	port := firstEnv("DB_PORT", "PGPORT")
	if port == "" {
		port = "5432"
	}
	ssl := firstEnv("DB_SSLMODE", "PGSSLMODE")
	if ssl == "" {
		ssl = "disable"
	}
	return "postgres://" + url.QueryEscape(user) + ":" + url.QueryEscape(pass) + "@" + host + ":" + port + "/" + name + "?sslmode=" + ssl
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}
