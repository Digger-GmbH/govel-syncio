package syncio

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

// OpenPostgres loads and saves state in the manifest tables
// (govel_syncio_connection, destinations, attribute toggles, product mappings,
// order mappings, sync cursors, location map).
func OpenPostgres(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("postgres: %w", err)
	}
	s := &Store{db: db}
	if err := s.ensureSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.loadPostgres(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) ensureSchema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS govel_syncio_connection (
			id uuid PRIMARY KEY,
			name text NOT NULL,
			source_shop_id uuid NOT NULL,
			enabled boolean NOT NULL DEFAULT true,
			inventory_sync_enabled boolean NOT NULL DEFAULT true,
			product_sync_enabled boolean NOT NULL DEFAULT false,
			order_forwarding_enabled boolean NOT NULL DEFAULT false,
			inventory_direction text NOT NULL DEFAULT 'two_way',
			conflict_policy text NOT NULL DEFAULT 'newest',
			match_by_barcode boolean NOT NULL DEFAULT true,
			match_by_sku boolean NOT NULL DEFAULT true,
			create_missing_products boolean NOT NULL DEFAULT false,
			warehouse_shop_id text,
			warehouse_location_id text,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_connection_destination (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			destination_shop_id uuid NOT NULL,
			enabled boolean NOT NULL DEFAULT true,
			forward_delay_minutes integer NOT NULL DEFAULT 0,
			transfer_window_start text,
			transfer_window_end text,
			transfer_window_tz text,
			created_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_vendor_shop (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			vendor text NOT NULL,
			shop_id uuid NOT NULL,
			conditions jsonb NOT NULL DEFAULT '[]'
		)`,
		`ALTER TABLE govel_syncio_vendor_shop ADD COLUMN IF NOT EXISTS conditions jsonb NOT NULL DEFAULT '[]'`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_attribute_toggle (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			attribute text NOT NULL,
			enabled boolean NOT NULL DEFAULT false
		)`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_product_mapping (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			destination_shop_id uuid NOT NULL,
			match_key text NOT NULL,
			match_kind text NOT NULL DEFAULT 'sku',
			source_product_id text,
			source_variant_id text,
			dest_product_id text,
			dest_variant_id text,
			last_synced_at timestamptz,
			last_source_qty integer,
			last_dest_qty integer,
			source_observed_at timestamptz,
			dest_observed_at timestamptz,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_sync_cursor (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			job_kind text NOT NULL,
			cursor text,
			status text,
			last_success_at timestamptz,
			last_error text,
			last_started_at timestamptz,
			updated_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_order_mapping (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			destination_shop_id uuid NOT NULL,
			dest_order_id text NOT NULL,
			dest_order_name text,
			source_order_id text,
			source_order_name text,
			last_tracking_number text,
			last_fulfillment_sync timestamptz,
			dest_in_progress boolean NOT NULL DEFAULT false,
			created_at timestamptz NOT NULL DEFAULT now(),
			updated_at timestamptz NOT NULL DEFAULT now()
		)`,
		`CREATE TABLE IF NOT EXISTS govel_syncio_location_map (
			id uuid PRIMARY KEY,
			connection_id uuid NOT NULL REFERENCES govel_syncio_connection(id) ON DELETE CASCADE,
			destination_shop_id uuid NOT NULL,
			source_location_id text NOT NULL,
			dest_location_id text NOT NULL
		)`,
		`ALTER TABLE govel_syncio_connection ADD COLUMN IF NOT EXISTS match_by_sku boolean NOT NULL DEFAULT true`,
		`ALTER TABLE govel_syncio_connection_destination ADD COLUMN IF NOT EXISTS forward_delay_minutes integer NOT NULL DEFAULT 0`,
		`ALTER TABLE govel_syncio_connection_destination ADD COLUMN IF NOT EXISTS transfer_window_start text`,
		`ALTER TABLE govel_syncio_connection_destination ADD COLUMN IF NOT EXISTS transfer_window_end text`,
		`ALTER TABLE govel_syncio_connection_destination ADD COLUMN IF NOT EXISTS transfer_window_tz text`,
		`ALTER TABLE govel_syncio_order_mapping ADD COLUMN IF NOT EXISTS dest_in_progress boolean NOT NULL DEFAULT false`,
		`ALTER TABLE govel_syncio_order_mapping ADD COLUMN IF NOT EXISTS partial_fulfillments text`,
		`ALTER TABLE govel_syncio_connection ADD COLUMN IF NOT EXISTS order_forwarding_enabled boolean NOT NULL DEFAULT false`,
		`ALTER TABLE govel_syncio_connection ADD COLUMN IF NOT EXISTS conflict_policy text NOT NULL DEFAULT 'newest'`,
		`ALTER TABLE govel_syncio_connection ADD COLUMN IF NOT EXISTS warehouse_shop_id text`,
		`ALTER TABLE govel_syncio_connection ADD COLUMN IF NOT EXISTS warehouse_location_id text`,
		`ALTER TABLE govel_syncio_product_mapping ADD COLUMN IF NOT EXISTS last_source_qty integer`,
		`ALTER TABLE govel_syncio_product_mapping ADD COLUMN IF NOT EXISTS last_dest_qty integer`,
		`ALTER TABLE govel_syncio_product_mapping ADD COLUMN IF NOT EXISTS source_observed_at timestamptz`,
		`ALTER TABLE govel_syncio_product_mapping ADD COLUMN IF NOT EXISTS dest_observed_at timestamptz`,
		`ALTER TABLE govel_syncio_sync_cursor ADD COLUMN IF NOT EXISTS status text`,
		`ALTER TABLE govel_syncio_sync_cursor ADD COLUMN IF NOT EXISTS last_started_at timestamptz`,
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("schema: %w", err)
		}
	}
	return nil
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

// formatManifestUUID accepts the hyphenated manifest form and the 32-hex govel
// shop id the shop list returns (hyphens stripped). The column value is the
// hyphenated form.
func formatManifestUUID(value string) (string, bool) {
	s := strings.TrimSpace(value)
	if isUUID(s) {
		return strings.ToLower(s), true
	}
	if strings.Contains(s, "-") || len(s) != 32 {
		return "", false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", false
		}
	}
	compact := strings.ToLower(s)
	return compact[0:8] + "-" + compact[8:12] + "-" + compact[12:16] + "-" + compact[16:20] + "-" + compact[20:32], true
}

// govelShopID is the shop-list form of a stored uuid: 32 hex characters, no hyphens.
func govelShopID(value string) string {
	formatted, ok := formatManifestUUID(value)
	if !ok {
		return strings.TrimSpace(value)
	}
	return strings.ReplaceAll(formatted, "-", "")
}

func requireUUID(value, field string) (string, error) {
	formatted, ok := formatManifestUUID(value)
	if !ok {
		return "", fmt.Errorf("%s must be a uuid (manifest column type): %q", field, value)
	}
	return formatted, nil
}

func nullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC()
}

func nullInt32(p *int32) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

const productMappingInsertChunk = 200

// productMappingInserts builds multi-row INSERT statements. One statement
// carries a chunk of mappings so a save is a few round trips, not one per row.
func productMappingInserts(mappings []ProductMapping) ([]string, [][]any, error) {
	var queries []string
	var argSets [][]any
	for start := 0; start < len(mappings); start += productMappingInsertChunk {
		end := start + productMappingInsertChunk
		if end > len(mappings) {
			end = len(mappings)
		}
		query, args, err := productMappingInsertSQL(mappings[start:end])
		if err != nil {
			return nil, nil, err
		}
		queries = append(queries, query)
		argSets = append(argSets, args)
	}
	return queries, argSets, nil
}

func productMappingInsertSQL(mappings []ProductMapping) (string, []any, error) {
	const cols = 16
	var b strings.Builder
	b.WriteString(`INSERT INTO govel_syncio_product_mapping (
				id, connection_id, destination_shop_id, match_key, match_kind,
				source_product_id, source_variant_id, dest_product_id, dest_variant_id,
				last_synced_at, last_source_qty, last_dest_qty, source_observed_at, dest_observed_at,
				created_at, updated_at
			) VALUES `)
	args := make([]any, 0, len(mappings)*cols)
	for i, m := range mappings {
		if i > 0 {
			b.WriteByte(',')
		}
		base := i * cols
		b.WriteByte('(')
		for c := 1; c <= cols; c++ {
			if c > 1 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "$%d", base+c)
		}
		b.WriteByte(')')
		id := m.ID
		if id == "" {
			id = newID()
		}
		kind := m.MatchKind
		if kind == "" {
			kind = "sku"
		}
		destShopID, err := requireUUID(m.DestinationShopID, "product_mapping.destination_shop_id")
		if err != nil {
			return "", nil, err
		}
		args = append(args,
			id, m.ConnectionID, destShopID, m.MatchKey, kind,
			nullString(m.SourceProductID), nullString(m.SourceVariantID), nullString(m.DestProductID), nullString(m.DestVariantID),
			nullTime(m.LastSyncedAt), nullInt32(m.LastSourceQty), nullInt32(m.LastDestQty), nullTime(m.SourceObservedAt), nullTime(m.DestObservedAt),
			m.CreatedAt.UTC(), m.UpdatedAt.UTC(),
		)
	}
	return b.String(), args, nil
}

func insertProductMappings(ctx context.Context, tx *sql.Tx, mappings []ProductMapping) error {
	queries, argSets, err := productMappingInserts(mappings)
	if err != nil {
		return err
	}
	for i, query := range queries {
		if _, err := tx.ExecContext(ctx, query, argSets[i]...); err != nil {
			return fmt.Errorf("insert product mapping: %w", err)
		}
	}
	return nil
}

// savePostgres replaces the manifest tables from memory inside one transaction.
// Caller holds s.mu.
func (s *Store) savePostgres() error {
	for _, c := range s.data.Connections {
		if _, err := requireUUID(c.ID, "connection.id"); err != nil {
			return err
		}
		if _, err := requireUUID(c.SourceShopID, "connection.source_shop_id"); err != nil {
			return err
		}
		for _, d := range c.DestinationShopIDs {
			if _, err := requireUUID(d, "destination_shop_id"); err != nil {
				return err
			}
		}
		if c.WarehouseShopID != "" {
			if _, err := requireUUID(c.WarehouseShopID, "connection.warehouse_shop_id"); err != nil {
				return err
			}
		}
		for _, l := range c.LocationLinks {
			if l.DestinationShopID == "" {
				continue
			}
			if _, err := requireUUID(l.DestinationShopID, "location_map.destination_shop_id"); err != nil {
				return err
			}
		}
	}
	for _, m := range s.data.Mappings {
		if _, err := requireUUID(m.ConnectionID, "product_mapping.connection_id"); err != nil {
			return err
		}
		if _, err := requireUUID(m.DestinationShopID, "product_mapping.destination_shop_id"); err != nil {
			return err
		}
		if m.ID != "" {
			if _, err := requireUUID(m.ID, "product_mapping.id"); err != nil {
				return err
			}
		}
	}

	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, table := range []string{
		"govel_syncio_order_mapping",
		"govel_syncio_product_mapping",
		"govel_syncio_sync_cursor",
		"govel_syncio_location_map",
		"govel_syncio_attribute_toggle",
		"govel_syncio_vendor_shop",
		"govel_syncio_connection_destination",
		"govel_syncio_connection",
	} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return err
		}
	}

	for _, c := range s.data.Connections {
		policy := normalizeConflictPolicy(c.ConflictPolicy)
		sourceShopID, err := requireUUID(c.SourceShopID, "connection.source_shop_id")
		if err != nil {
			return err
		}
		warehouseShopID := nullString(c.WarehouseShopID)
		if c.WarehouseShopID != "" {
			warehouseShopID, err = requireUUID(c.WarehouseShopID, "connection.warehouse_shop_id")
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO govel_syncio_connection (
				id, name, source_shop_id, enabled, inventory_sync_enabled, product_sync_enabled,
				order_forwarding_enabled, inventory_direction, conflict_policy, match_by_barcode, match_by_sku,
				create_missing_products, warehouse_shop_id, warehouse_location_id, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			c.ID, c.Name, sourceShopID, c.Enabled, c.InventorySyncEnabled, c.ProductSyncEnabled,
			c.OrderForwardingEnabled, c.InventoryDirection, policy, c.MatchByBarcode, c.MatchBySKU,
			c.CreateMissingProducts, warehouseShopID, nullString(c.WarehouseLocationID),
			c.CreatedAt.UTC(), c.UpdatedAt.UTC(),
		); err != nil {
			return fmt.Errorf("insert connection: %w", err)
		}
		dests := c.Destinations
		if len(dests) == 0 {
			for _, id := range c.DestinationShopIDs {
				dests = append(dests, Destination{ShopID: id})
			}
		}
		for _, dest := range dests {
			if dest.ShopID == "" {
				continue
			}
			destShopID, err := requireUUID(dest.ShopID, "destination_shop_id")
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO govel_syncio_connection_destination (
					id, connection_id, destination_shop_id, enabled,
					forward_delay_minutes, transfer_window_start, transfer_window_end, transfer_window_tz,
					created_at
				) VALUES ($1,$2,$3,true,$4,$5,$6,$7,$8)`,
				newID(), c.ID, destShopID, dest.ForwardDelayMinutes,
				nullString(dest.TransferWindowStart), nullString(dest.TransferWindowEnd), nullString(dest.TransferWindowTZ),
				c.UpdatedAt.UTC(),
			); err != nil {
				return fmt.Errorf("insert destination: %w", err)
			}
		}
		for _, row := range c.VendorShops {
			shopID, err := requireUUID(row.ShopID, "vendor_shop.shop_id")
			if err != nil {
				return err
			}
			conditions := row.Conditions
			if conditions == nil {
				conditions = []TagCondition{}
			}
			rawConditions, err := json.Marshal(conditions)
			if err != nil {
				return fmt.Errorf("insert vendor shop: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO govel_syncio_vendor_shop (id, connection_id, vendor, shop_id, conditions)
				VALUES ($1,$2,$3,$4,$5::jsonb)`,
				newID(), c.ID, row.Vendor, shopID, string(rawConditions),
			); err != nil {
				return fmt.Errorf("insert vendor shop: %w", err)
			}
		}
		for attr, on := range c.AttributeToggles {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO govel_syncio_attribute_toggle (id, connection_id, attribute, enabled)
				VALUES ($1,$2,$3,$4)`,
				newID(), c.ID, attr, on,
			); err != nil {
				return fmt.Errorf("insert attribute: %w", err)
			}
		}
		for _, l := range c.LocationLinks {
			if l.DestinationShopID == "" || l.SourceLocationID == "" || l.DestLocationID == "" {
				continue
			}
			destShopID, err := requireUUID(l.DestinationShopID, "location_map.destination_shop_id")
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO govel_syncio_location_map (id, connection_id, destination_shop_id, source_location_id, dest_location_id)
				VALUES ($1,$2,$3,$4,$5)`,
				newID(), c.ID, destShopID, l.SourceLocationID, l.DestLocationID,
			); err != nil {
				return fmt.Errorf("insert location map: %w", err)
			}
		}
	}

	if err := insertProductMappings(ctx, tx, s.data.Mappings); err != nil {
		return err
	}

	for _, m := range s.data.OrderMappings {
		id := m.ID
		if id == "" {
			id = newID()
		}
		if _, err := requireUUID(m.ConnectionID, "order_mapping.connection_id"); err != nil {
			return err
		}
		destShopID, err := requireUUID(m.DestinationShopID, "order_mapping.destination_shop_id")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO govel_syncio_order_mapping (
				id, connection_id, destination_shop_id, dest_order_id, dest_order_name,
				source_order_id, source_order_name, last_tracking_number, last_fulfillment_sync,
				dest_in_progress, partial_fulfillments, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			id, m.ConnectionID, destShopID, m.DestOrderID, nullString(m.DestOrderName),
			nullString(m.SourceOrderID), nullString(m.SourceOrderName), nullString(m.LastTrackingNumber), nullTime(m.LastFulfillmentSync),
			m.DestInProgress, nullString(m.PartialFulfillments), m.CreatedAt.UTC(), m.UpdatedAt.UTC(),
		); err != nil {
			return fmt.Errorf("insert order mapping: %w", err)
		}
	}

	for _, c := range s.data.Cursors {
		id := c.ID
		if id == "" {
			id = newID()
		}
		if _, err := requireUUID(c.ConnectionID, "sync_cursor.connection_id"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO govel_syncio_sync_cursor (
				id, connection_id, job_kind, cursor, status, last_success_at, last_error, last_started_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			id, c.ConnectionID, c.JobKind, nullString(c.Cursor), nullString(c.Status),
			nullTime(c.LastSuccessAt), nullString(c.LastError), nullTime(c.LastStartedAt), c.UpdatedAt.UTC(),
		); err != nil {
			return fmt.Errorf("insert sync cursor: %w", err)
		}
	}

	return tx.Commit()
}

func (s *Store) loadPostgres(ctx context.Context) error {
	var data storeFile
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, source_shop_id, enabled, inventory_sync_enabled, product_sync_enabled,
			order_forwarding_enabled, inventory_direction, conflict_policy, match_by_barcode, match_by_sku,
			create_missing_products, warehouse_shop_id, warehouse_location_id, created_at, updated_at
		FROM govel_syncio_connection`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var c Connection
		var warehouseShop, warehouseLoc sql.NullString
		if err := rows.Scan(
			&c.ID, &c.Name, &c.SourceShopID, &c.Enabled, &c.InventorySyncEnabled, &c.ProductSyncEnabled,
			&c.OrderForwardingEnabled, &c.InventoryDirection, &c.ConflictPolicy, &c.MatchByBarcode, &c.MatchBySKU,
			&c.CreateMissingProducts, &warehouseShop, &warehouseLoc, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			rows.Close()
			return err
		}
		c.SourceShopID = govelShopID(c.SourceShopID)
		c.WarehouseShopID = govelShopID(warehouseShop.String)
		c.WarehouseLocationID = warehouseLoc.String
		c.DestinationShopIDs = []string{}
		c.AttributeToggles = map[string]bool{}
		data.Connections = append(data.Connections, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	byID := map[string]*Connection{}
	for i := range data.Connections {
		byID[data.Connections[i].ID] = &data.Connections[i]
	}

	drows, err := s.db.QueryContext(ctx, `
		SELECT connection_id, destination_shop_id, enabled,
			forward_delay_minutes, transfer_window_start, transfer_window_end, transfer_window_tz
		FROM govel_syncio_connection_destination`)
	if err != nil {
		return err
	}
	for drows.Next() {
		var connID, destID string
		var enabled bool
		var delay int
		var start, end, tz sql.NullString
		if err := drows.Scan(&connID, &destID, &enabled, &delay, &start, &end, &tz); err != nil {
			drows.Close()
			return err
		}
		if !enabled {
			continue
		}
		destID = govelShopID(destID)
		if c := byID[connID]; c != nil {
			c.DestinationShopIDs = append(c.DestinationShopIDs, destID)
			c.Destinations = append(c.Destinations, Destination{
				ShopID: destID, ForwardDelayMinutes: delay,
				TransferWindowStart: start.String, TransferWindowEnd: end.String, TransferWindowTZ: tz.String,
			})
		}
	}
	if err := drows.Err(); err != nil {
		drows.Close()
		return err
	}
	drows.Close()

	vrows, err := s.db.QueryContext(ctx, `SELECT connection_id, vendor, shop_id, conditions FROM govel_syncio_vendor_shop`)
	if err != nil {
		return err
	}
	for vrows.Next() {
		var connID, vendor, shopID string
		var rawConditions []byte
		if err := vrows.Scan(&connID, &vendor, &shopID, &rawConditions); err != nil {
			vrows.Close()
			return err
		}
		var conditions []TagCondition
		if len(rawConditions) > 0 {
			if err := json.Unmarshal(rawConditions, &conditions); err != nil {
				vrows.Close()
				return fmt.Errorf("vendor conditions: %w", err)
			}
		}
		if c := byID[connID]; c != nil {
			c.VendorShops = append(c.VendorShops, VendorShop{
				Vendor: vendor, ShopID: govelShopID(shopID), Conditions: conditions,
			})
		}
	}
	if err := vrows.Err(); err != nil {
		vrows.Close()
		return err
	}
	vrows.Close()

	arows, err := s.db.QueryContext(ctx, `SELECT connection_id, attribute, enabled FROM govel_syncio_attribute_toggle`)
	if err != nil {
		return err
	}
	for arows.Next() {
		var connID, attr string
		var enabled bool
		if err := arows.Scan(&connID, &attr, &enabled); err != nil {
			arows.Close()
			return err
		}
		if c := byID[connID]; c != nil {
			if c.AttributeToggles == nil {
				c.AttributeToggles = map[string]bool{}
			}
			c.AttributeToggles[attr] = enabled
		}
	}
	if err := arows.Err(); err != nil {
		arows.Close()
		return err
	}
	arows.Close()

	lrows, err := s.db.QueryContext(ctx, `
		SELECT connection_id, destination_shop_id, source_location_id, dest_location_id
		FROM govel_syncio_location_map`)
	if err != nil {
		return err
	}
	for lrows.Next() {
		var connID string
		var link LocationLink
		if err := lrows.Scan(&connID, &link.DestinationShopID, &link.SourceLocationID, &link.DestLocationID); err != nil {
			lrows.Close()
			return err
		}
		link.DestinationShopID = govelShopID(link.DestinationShopID)
		if c := byID[connID]; c != nil {
			c.LocationLinks = append(c.LocationLinks, link)
		}
	}
	if err := lrows.Err(); err != nil {
		lrows.Close()
		return err
	}
	lrows.Close()

	mrows, err := s.db.QueryContext(ctx, `
		SELECT id, connection_id, destination_shop_id, match_key, match_kind,
			source_product_id, source_variant_id, dest_product_id, dest_variant_id,
			last_synced_at, last_source_qty, last_dest_qty, source_observed_at, dest_observed_at,
			created_at, updated_at
		FROM govel_syncio_product_mapping`)
	if err != nil {
		return err
	}
	for mrows.Next() {
		var m ProductMapping
		var srcProd, srcVar, dstProd, dstVar sql.NullString
		var lastSync, srcObs, dstObs sql.NullTime
		var srcQty, dstQty sql.NullInt32
		if err := mrows.Scan(
			&m.ID, &m.ConnectionID, &m.DestinationShopID, &m.MatchKey, &m.MatchKind,
			&srcProd, &srcVar, &dstProd, &dstVar,
			&lastSync, &srcQty, &dstQty, &srcObs, &dstObs,
			&m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			mrows.Close()
			return err
		}
		m.DestinationShopID = govelShopID(m.DestinationShopID)
		m.SourceProductID = srcProd.String
		m.SourceVariantID = srcVar.String
		m.DestProductID = dstProd.String
		m.DestVariantID = dstVar.String
		if lastSync.Valid {
			t := lastSync.Time.UTC()
			m.LastSyncedAt = &t
		}
		if srcQty.Valid {
			v := srcQty.Int32
			m.LastSourceQty = &v
		}
		if dstQty.Valid {
			v := dstQty.Int32
			m.LastDestQty = &v
		}
		if srcObs.Valid {
			t := srcObs.Time.UTC()
			m.SourceObservedAt = &t
		}
		if dstObs.Valid {
			t := dstObs.Time.UTC()
			m.DestObservedAt = &t
		}
		data.Mappings = append(data.Mappings, m)
	}
	if err := mrows.Err(); err != nil {
		mrows.Close()
		return err
	}
	mrows.Close()

	orows, err := s.db.QueryContext(ctx, `
		SELECT id, connection_id, destination_shop_id, dest_order_id, dest_order_name,
			source_order_id, source_order_name, last_tracking_number, last_fulfillment_sync,
			dest_in_progress, partial_fulfillments, created_at, updated_at
		FROM govel_syncio_order_mapping`)
	if err != nil {
		return err
	}
	for orows.Next() {
		var m OrderMapping
		var destName, srcID, srcName, track, partials sql.NullString
		var ful sql.NullTime
		if err := orows.Scan(
			&m.ID, &m.ConnectionID, &m.DestinationShopID, &m.DestOrderID, &destName,
			&srcID, &srcName, &track, &ful, &m.DestInProgress, &partials, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			orows.Close()
			return err
		}
		m.DestinationShopID = govelShopID(m.DestinationShopID)
		m.DestOrderName = destName.String
		m.SourceOrderID = srcID.String
		m.SourceOrderName = srcName.String
		m.LastTrackingNumber = track.String
		m.PartialFulfillments = partials.String
		if ful.Valid {
			t := ful.Time.UTC()
			m.LastFulfillmentSync = &t
		}
		data.OrderMappings = append(data.OrderMappings, m)
	}
	if err := orows.Err(); err != nil {
		orows.Close()
		return err
	}
	orows.Close()

	crows, err := s.db.QueryContext(ctx, `
		SELECT id, connection_id, job_kind, cursor, status, last_success_at, last_error, last_started_at, updated_at
		FROM govel_syncio_sync_cursor`)
	if err != nil {
		return err
	}
	for crows.Next() {
		var c SyncCursor
		var cursor, status, lastErr sql.NullString
		var success, started sql.NullTime
		if err := crows.Scan(
			&c.ID, &c.ConnectionID, &c.JobKind, &cursor, &status, &success, &lastErr, &started, &c.UpdatedAt,
		); err != nil {
			crows.Close()
			return err
		}
		c.Cursor = cursor.String
		c.Status = status.String
		c.LastError = lastErr.String
		if success.Valid {
			t := success.Time.UTC()
			c.LastSuccessAt = &t
		}
		if started.Valid {
			t := started.Time.UTC()
			c.LastStartedAt = &t
		}
		data.Cursors = append(data.Cursors, c)
	}
	if err := crows.Err(); err != nil {
		crows.Close()
		return err
	}
	crows.Close()

	s.data = data
	return nil
}
