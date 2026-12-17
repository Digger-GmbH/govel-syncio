package syncio

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ErrDatabaseNotConfigured is returned when a write is attempted without Postgres
// and without the explicit JSON-store flag. Sync jobs must not run in that mode.
var ErrDatabaseNotConfigured = errors.New("no Postgres DSN: refusing to persist sync state (set DATABASE_URL or PG_DATABASE_URL on the plugin, or SYNCIO_ALLOW_JSON_STORE=1 for local dev only)")

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Connection is a Syncio multi-shop sync link (source ↔ destinations).
type Connection struct {
	ID                     string        `json:"id"`
	Name                   string        `json:"name"`
	SourceShopID           string        `json:"source_shop_id"`
	DestinationShopIDs     []string      `json:"destination_shop_ids"`
	Enabled                bool          `json:"enabled"`
	InventorySyncEnabled   bool          `json:"inventory_sync_enabled"`
	ProductSyncEnabled     bool          `json:"product_sync_enabled"`
	OrderForwardingEnabled bool          `json:"order_forwarding_enabled"`
	Destinations           []Destination `json:"destinations,omitempty"`
	InventoryDirection     string        `json:"inventory_direction"` // source_to_dest | dest_to_source | two_way
	// ConflictPolicy applies when InventoryDirection is two_way and quantities differ.
	// source_wins | dest_wins | newest. Default newest (manifest column default).
	ConflictPolicy string         `json:"conflict_policy,omitempty"`
	LocationLinks  []LocationLink `json:"location_links,omitempty"`
	// WarehouseShopID is the govel shop whose stock gates order forward (ffhead / Lager).
	// Empty uses SourceShopID. This repo has no hardcoded ffhead shop id; the source
	// shop is the fulfillment side orders are created on.
	WarehouseShopID string `json:"warehouse_shop_id,omitempty"`
	// WarehouseLocationID is the Shopify location on the warehouse shop.
	// Empty uses the location map's source_location_id for that destination.
	WarehouseLocationID string `json:"warehouse_location_id,omitempty"`
	// MatchBySKU and MatchByBarcode select the variant key.
	// Both on: SKU and barcode must both match. Either one on: that field only.
	// At least one must be on. A new connection defaults to both on.
	MatchBySKU            bool `json:"match_by_sku"`
	MatchByBarcode        bool `json:"match_by_barcode"`
	CreateMissingProducts bool `json:"create_missing_products"`
	// VendorShops says which vendors belong to which shop. A shop lists every
	// row with its shop id. Each row can carry import conditions. Nil on update
	// keeps the stored rows. An empty list clears them.
	VendorShops      []VendorShop    `json:"vendor_shops,omitempty"`
	AttributeToggles map[string]bool `json:"attribute_toggles"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// Destination is one destination shop and its own order-forward rules.
// ForwardDelayMinutes is how long to wait after the order is paid. 0 forwards on the next pass.
// TransferWindowStart and TransferWindowEnd are warehouse local times, HH:MM.
// Both empty means no window. A set window forwards only inside it, including overnight windows.
type Destination struct {
	ShopID              string `json:"shop_id"`
	ForwardDelayMinutes int    `json:"forward_delay_minutes"`
	TransferWindowStart string `json:"transfer_window_start,omitempty"`
	TransferWindowEnd   string `json:"transfer_window_end,omitempty"`
	TransferWindowTZ    string `json:"transfer_window_tz,omitempty"`
}

// LocationLink maps one source Shopify location onto one destination location.
// Inventory sets use these ids and never omit location_id (no primary fallback).
type LocationLink struct {
	DestinationShopID string `json:"destination_shop_id"`
	SourceLocationID  string `json:"source_location_id"`
	DestLocationID    string `json:"dest_location_id"`
}

// ProductMapping links a source variant to a destination variant by SKU/barcode.
type ProductMapping struct {
	ID                string     `json:"id"`
	ConnectionID      string     `json:"connection_id"`
	DestinationShopID string     `json:"destination_shop_id"`
	MatchKey          string     `json:"match_key"`
	MatchKind         string     `json:"match_kind"` // sku | barcode | both | manual
	SourceProductID   string     `json:"source_product_id,omitempty"`
	SourceVariantID   string     `json:"source_variant_id,omitempty"`
	DestProductID     string     `json:"dest_product_id,omitempty"`
	DestVariantID     string     `json:"dest_variant_id,omitempty"`
	LastSyncedAt      *time.Time `json:"last_synced_at,omitempty"`
	LastSourceQty     *int32     `json:"last_source_qty,omitempty"`
	LastDestQty       *int32     `json:"last_dest_qty,omitempty"`
	SourceObservedAt  *time.Time `json:"source_observed_at,omitempty"`
	DestObservedAt    *time.Time `json:"dest_observed_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// SyncCursor is one row of govel_syncio_sync_cursor. Status and LastError survive process restart.
type SyncCursor struct {
	ID            string     `json:"id"`
	ConnectionID  string     `json:"connection_id"`
	JobKind       string     `json:"job_kind"`
	Cursor        string     `json:"cursor,omitempty"`
	Status        string     `json:"status,omitempty"` // ok | error
	LastError     string     `json:"last_error,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
	LastStartedAt *time.Time `json:"last_started_at,omitempty"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// OrderMapping links a destination order to the forwarded source fulfillment order.
type OrderMapping struct {
	ID                  string     `json:"id"`
	ConnectionID        string     `json:"connection_id"`
	DestinationShopID   string     `json:"destination_shop_id"`
	DestOrderID         string     `json:"dest_order_id"`
	DestOrderName       string     `json:"dest_order_name,omitempty"`
	SourceOrderID       string     `json:"source_order_id,omitempty"`
	SourceOrderName     string     `json:"source_order_name,omitempty"`
	LastTrackingNumber  string     `json:"last_tracking_number,omitempty"`
	LastFulfillmentSync *time.Time `json:"last_fulfillment_sync,omitempty"`
	// DestInProgress is set after the destination order's fulfillment status is in progress.
	DestInProgress bool `json:"dest_in_progress,omitempty"`
	// PartialFulfillments is a JSON list of missing lines sent as their own ffhead
	// orders. Each entry is the fulfillment record for that single item on the
	// original ffhead order (SourceOrderID). Items already on that order are not listed.
	PartialFulfillments string    `json:"partial_fulfillments,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type storeFile struct {
	Connections   []Connection     `json:"connections"`
	Mappings      []ProductMapping `json:"mappings"`
	OrderMappings []OrderMapping   `json:"order_mappings"`
	Cursors       []SyncCursor     `json:"cursors,omitempty"`
}

// Store persists connections, mappings, cursors, and location links.
// With a Postgres DSN (OpenPostgres) the manifest tables are the system of record.
// The JSON file is only for local runs that set SYNCIO_ALLOW_JSON_STORE=1.
type Store struct {
	mu             sync.RWMutex
	path           string
	data           storeFile
	db             *sql.DB
	failOrderSaves int
	// readOnly is the degraded store: reads succeed, writes return ErrDatabaseNotConfigured.
	readOnly bool
	// ephemeral skips the JSON file. Combined with readOnly it is not a silent data-loss path.
	ephemeral bool
}

// NewDegradedStore is an in-memory store that refuses writes.
// Used when no DSN is configured and SYNCIO_ALLOW_JSON_STORE is not set.
func NewDegradedStore() *Store {
	return &Store{readOnly: true, ephemeral: true}
}

func NewStore(path string) (*Store, error) {
	s := &Store{path: path, data: storeFile{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return s, s.flushLocked()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		return nil, fmt.Errorf("parse store: %w", err)
	}
	return s, nil
}

func (s *Store) errReadOnly() error {
	if s != nil && s.readOnly {
		return ErrDatabaseNotConfigured
	}
	return nil
}

func (s *Store) flushLocked() error {
	if s.db != nil {
		return s.savePostgres()
	}
	if s.ephemeral || s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) BootstrapFromJSON(raw string) error {
	if raw == "" {
		return nil
	}
	var items []Connection
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return fmt.Errorf("SYNCIO_CONNECTIONS_JSON: %w", err)
	}
	for _, c := range items {
		if _, err := s.Upsert(c); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) List() []Connection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Connection, len(s.data.Connections))
	copy(out, s.data.Connections)
	return out
}

func (s *Store) Get(id string) (Connection, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.data.Connections {
		if c.ID == id {
			return c, true
		}
	}
	return Connection{}, false
}

func normalizeConnection(c Connection, isCreate bool) (Connection, error) {
	if c.InventoryDirection == "" {
		c.InventoryDirection = "two_way"
	}
	switch c.InventoryDirection {
	case "source_to_dest", "dest_to_source", "two_way":
	default:
		c.InventoryDirection = "two_way"
	}
	c.ConflictPolicy = normalizeConflictPolicy(c.ConflictPolicy)
	if isCreate && !c.MatchBySKU && !c.MatchByBarcode {
		// Omitted flags on a new connection. An explicit both-false body is rejected
		// before Upsert so a save cannot turn the default back into both off.
		c.MatchBySKU = true
		c.MatchByBarcode = true
	}
	if !c.MatchBySKU && !c.MatchByBarcode {
		return c, fmt.Errorf("match_by_sku or match_by_barcode must be on")
	}
	if c.AttributeToggles == nil {
		c.AttributeToggles = DefaultAttributeToggles()
	} else {
		defs := DefaultAttributeToggles()
		for k, v := range defs {
			if _, ok := c.AttributeToggles[k]; !ok {
				c.AttributeToggles[k] = v
			}
		}
	}
	if c.DestinationShopIDs == nil {
		c.DestinationShopIDs = []string{}
	}
	c, err := normalizeDestinations(c)
	if err != nil {
		return c, err
	}
	return normalizeVendorShops(c)
}

func (s *Store) Upsert(in Connection) (Connection, error) {
	if err := s.errReadOnly(); err != nil {
		return Connection{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	isCreate := in.ID == ""
	if !isCreate {
		for _, c := range s.data.Connections {
			if c.ID != in.ID {
				continue
			}
			if in.ConflictPolicy == "" {
				in.ConflictPolicy = c.ConflictPolicy
			}
			if in.LocationLinks == nil {
				in.LocationLinks = c.LocationLinks
			}
			if in.VendorShops == nil {
				in.VendorShops = c.VendorShops
			}
			break
		}
	}
	var err error
	in, err = normalizeConnection(in, isCreate)
	if err != nil {
		return Connection{}, err
	}
	if in.Name == "" || in.SourceShopID == "" {
		return Connection{}, fmt.Errorf("name and source_shop_id are required")
	}
	if isCreate {
		in.ID = newID()
		in.CreatedAt = now
		in.UpdatedAt = now
		s.data.Connections = append(s.data.Connections, in)
		return in, s.flushLocked()
	}
	for i, c := range s.data.Connections {
		if c.ID == in.ID {
			in.CreatedAt = c.CreatedAt
			in.UpdatedAt = now
			s.data.Connections[i] = in
			return in, s.flushLocked()
		}
	}
	in.CreatedAt = now
	in.UpdatedAt = now
	s.data.Connections = append(s.data.Connections, in)
	return in, s.flushLocked()
}

func (s *Store) Delete(id string) bool {
	if s.readOnly {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	kept := s.data.Connections[:0]
	for _, c := range s.data.Connections {
		if c.ID == id {
			found = true
			continue
		}
		kept = append(kept, c)
	}
	s.data.Connections = kept
	if found {
		maps := s.data.Mappings[:0]
		for _, m := range s.data.Mappings {
			if m.ConnectionID == id {
				continue
			}
			maps = append(maps, m)
		}
		s.data.Mappings = maps
		omaps := s.data.OrderMappings[:0]
		for _, m := range s.data.OrderMappings {
			if m.ConnectionID == id {
				continue
			}
			omaps = append(omaps, m)
		}
		s.data.OrderMappings = omaps
		cursors := s.data.Cursors[:0]
		for _, c := range s.data.Cursors {
			if c.ConnectionID == id {
				continue
			}
			cursors = append(cursors, c)
		}
		s.data.Cursors = cursors
		_ = s.flushLocked()
	}
	return found
}

func (s *Store) ListMappings(connectionID, destShopID string) []ProductMapping {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []ProductMapping
	for _, m := range s.data.Mappings {
		if connectionID != "" && m.ConnectionID != connectionID {
			continue
		}
		if destShopID != "" && m.DestinationShopID != destShopID {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (s *Store) UpsertMapping(in ProductMapping) (ProductMapping, error) {
	saved, err := s.UpsertMappings([]ProductMapping{in})
	if err != nil {
		return ProductMapping{}, err
	}
	return saved[0], nil
}

// UpsertMappings applies every mapping in memory, then writes the store once.
func (s *Store) UpsertMappings(in []ProductMapping) ([]ProductMapping, error) {
	if err := s.errReadOnly(); err != nil {
		return nil, err
	}
	if len(in) == 0 {
		return nil, nil
	}
	for _, m := range in {
		if m.ConnectionID == "" || m.DestinationShopID == "" || m.MatchKey == "" {
			return nil, fmt.Errorf("connection_id, destination_shop_id, match_key required")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	out := make([]ProductMapping, 0, len(in))
	for _, m := range in {
		saved, err := s.applyMappingLocked(m, now)
		if err != nil {
			return nil, err
		}
		out = append(out, saved)
	}
	if err := s.flushLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) applyMappingLocked(in ProductMapping, now time.Time) (ProductMapping, error) {
	if in.ConnectionID == "" || in.DestinationShopID == "" || in.MatchKey == "" {
		return ProductMapping{}, fmt.Errorf("connection_id, destination_shop_id, match_key required")
	}
	if in.MatchKind == "" {
		in.MatchKind = "sku"
	}
	for i, m := range s.data.Mappings {
		if m.ConnectionID == in.ConnectionID && m.DestinationShopID == in.DestinationShopID && m.MatchKey == in.MatchKey {
			in.ID = m.ID
			in.CreatedAt = m.CreatedAt
			in.UpdatedAt = now
			if in.LastSyncedAt == nil {
				in.LastSyncedAt = m.LastSyncedAt
			}
			if in.LastSourceQty == nil {
				in.LastSourceQty = m.LastSourceQty
			}
			if in.LastDestQty == nil {
				in.LastDestQty = m.LastDestQty
			}
			if in.SourceObservedAt == nil {
				in.SourceObservedAt = m.SourceObservedAt
			}
			if in.DestObservedAt == nil {
				in.DestObservedAt = m.DestObservedAt
			}
			s.data.Mappings[i] = in
			return in, nil
		}
	}
	if in.ID == "" {
		in.ID = newID()
	}
	in.CreatedAt = now
	in.UpdatedAt = now
	s.data.Mappings = append(s.data.Mappings, in)
	return in, nil
}

func (s *Store) ListOrderMappings(connectionID, destShopID string) []OrderMapping {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []OrderMapping
	for _, m := range s.data.OrderMappings {
		if connectionID != "" && m.ConnectionID != connectionID {
			continue
		}
		if destShopID != "" && m.DestinationShopID != destShopID {
			continue
		}
		out = append(out, m)
	}
	return out
}

func (s *Store) FindOrderMapping(connectionID, destShopID, destOrderID string) (OrderMapping, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.data.OrderMappings {
		if m.ConnectionID == connectionID && m.DestinationShopID == destShopID && m.DestOrderID == destOrderID {
			return m, true
		}
	}
	return OrderMapping{}, false
}

func (s *Store) UpsertOrderMapping(in OrderMapping) (OrderMapping, error) {
	if err := s.errReadOnly(); err != nil {
		return OrderMapping{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	if in.ConnectionID == "" || in.DestinationShopID == "" || in.DestOrderID == "" {
		return OrderMapping{}, fmt.Errorf("connection_id, destination_shop_id, dest_order_id required")
	}
	if s.failOrderSaves > 0 {
		s.failOrderSaves--
		return OrderMapping{}, fmt.Errorf("forced order mapping save failure")
	}
	for i, m := range s.data.OrderMappings {
		if m.ConnectionID == in.ConnectionID && m.DestinationShopID == in.DestinationShopID && m.DestOrderID == in.DestOrderID {
			in.ID = m.ID
			in.CreatedAt = m.CreatedAt
			in.UpdatedAt = now
			s.data.OrderMappings[i] = in
			return in, s.flushLocked()
		}
	}
	if in.ID == "" {
		in.ID = newID()
	}
	in.CreatedAt = now
	in.UpdatedAt = now
	s.data.OrderMappings = append(s.data.OrderMappings, in)
	return in, s.flushLocked()
}

// FailNextOrderSave makes the next UpsertOrderMapping return an error without writing.
// Used to prove order create does not duplicate when the mapping row fails to save.
func (s *Store) FailNextOrderSave() {
	s.mu.Lock()
	s.failOrderSaves++
	s.mu.Unlock()
}

func (s *Store) GetCursor(connectionID, jobKind string) (SyncCursor, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range s.data.Cursors {
		if c.ConnectionID == connectionID && c.JobKind == jobKind {
			return c, true
		}
	}
	return SyncCursor{}, false
}

func (s *Store) ListCursors(connectionID string) []SyncCursor {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []SyncCursor
	for _, c := range s.data.Cursors {
		if connectionID != "" && c.ConnectionID != connectionID {
			continue
		}
		out = append(out, c)
	}
	return out
}

func (s *Store) UpsertCursor(in SyncCursor) (SyncCursor, error) {
	if err := s.errReadOnly(); err != nil {
		return SyncCursor{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	if in.ConnectionID == "" || in.JobKind == "" {
		return SyncCursor{}, fmt.Errorf("connection_id and job_kind required")
	}
	for i, c := range s.data.Cursors {
		if c.ConnectionID == in.ConnectionID && c.JobKind == in.JobKind {
			in.ID = c.ID
			in.UpdatedAt = now
			s.data.Cursors[i] = in
			return in, s.flushLocked()
		}
	}
	if in.ID == "" {
		in.ID = newID()
	}
	in.UpdatedAt = now
	s.data.Cursors = append(s.data.Cursors, in)
	return in, s.flushLocked()
}
