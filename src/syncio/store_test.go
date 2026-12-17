package syncio

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreUpsertAndMapping(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(filepath.Join(dir, "connections.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Upsert(Connection{
		Name:                 "HQ → Brand",
		SourceShopID:         "src-1",
		DestinationShopIDs:   []string{"dst-1", "dst-2"},
		Enabled:              true,
		InventorySyncEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.ID == "" {
		t.Fatal("expected id")
	}
	if c.InventoryDirection != "two_way" {
		t.Fatalf("direction=%s", c.InventoryDirection)
	}
	if !c.AttributeToggles["title"] {
		t.Fatal("expected default title toggle")
	}
	got, ok := store.Get(c.ID)
	if !ok || got.Name != "HQ → Brand" {
		t.Fatalf("get: %+v", got)
	}
	m, err := store.UpsertMapping(ProductMapping{
		ConnectionID:      c.ID,
		DestinationShopID: "dst-1",
		MatchKey:          "sku-1",
		MatchKind:         "sku",
		SourceVariantID:   "11",
		DestVariantID:     "22",
	})
	if err != nil {
		t.Fatal(err)
	}
	list := store.ListMappings(c.ID, "dst-1")
	if len(list) != 1 || list[0].ID != m.ID {
		t.Fatalf("mappings: %+v", list)
	}
	if !store.Delete(c.ID) {
		t.Fatal("delete failed")
	}
	if len(store.ListMappings(c.ID, "")) != 0 {
		t.Fatal("mappings should cascade delete")
	}
}

func TestStoreUpsertAllowsEmptyDestinations(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(filepath.Join(dir, "connections.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Upsert(Connection{
		Name:                 "FFHead",
		SourceShopID:         "src-ffhead",
		DestinationShopIDs:   nil,
		Enabled:              true,
		InventorySyncEnabled: true,
		InventoryDirection:   "source_to_dest",
		MatchByBarcode:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.DestinationShopIDs) != 0 {
		t.Fatalf("destinations=%v", c.DestinationShopIDs)
	}
	if c.MatchBySKU || !c.MatchByBarcode {
		t.Fatalf("explicit barcode-only flags sku=%v barcode=%v", c.MatchBySKU, c.MatchByBarcode)
	}
	got, ok := store.Get(c.ID)
	if !ok || len(got.DestinationShopIDs) != 0 {
		t.Fatalf("stored destinations=%v ok=%v", got.DestinationShopIDs, ok)
	}
}

func TestNewConnectionDefaultsBothMatchFlags(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Upsert(Connection{Name: "new", SourceShopID: "src"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.MatchBySKU || !c.MatchByBarcode {
		t.Fatalf("default sku=%v barcode=%v", c.MatchBySKU, c.MatchByBarcode)
	}
}

func TestUpsertRejectsBothMatchFlagsOff(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Upsert(Connection{Name: "n", SourceShopID: "src", MatchBySKU: true})
	if err != nil {
		t.Fatal(err)
	}
	c.MatchBySKU = false
	c.MatchByBarcode = false
	if _, err := store.Upsert(c); err == nil || !strings.Contains(err.Error(), "match_by_sku or match_by_barcode must be on") {
		t.Fatalf("err=%v", err)
	}
	got, ok := store.Get(c.ID)
	if !ok || !got.MatchBySKU || got.MatchByBarcode {
		t.Fatalf("rejected save changed stored flags: %+v", got)
	}
}

func TestUpsertMappingsWritesBothRows(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "c.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Upsert(Connection{
		Name: "c", SourceShopID: "src", DestinationShopIDs: []string{"dst"},
		Enabled: true, InventorySyncEnabled: true, MatchBySKU: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	qtyA, qtyB := int32(4), int32(9)
	saved, err := store.UpsertMappings([]ProductMapping{
		{ConnectionID: c.ID, DestinationShopID: "dst", MatchKey: "a", MatchKind: "sku", LastSourceQty: &qtyA},
		{ConnectionID: c.ID, DestinationShopID: "dst", MatchKey: "b", MatchKind: "sku", LastSourceQty: &qtyB},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || saved[0].ID == "" || saved[1].ID == "" || saved[0].ID == saved[1].ID {
		t.Fatalf("saved=%+v", saved)
	}
	list := store.ListMappings(c.ID, "dst")
	if len(list) != 2 {
		t.Fatalf("mappings=%d", len(list))
	}
	qtyA = 7
	if _, err := store.UpsertMappings([]ProductMapping{
		{ConnectionID: c.ID, DestinationShopID: "dst", MatchKey: "a", MatchKind: "sku", LastSourceQty: &qtyA},
	}); err != nil {
		t.Fatal(err)
	}
	var gotA int32
	for _, m := range store.ListMappings(c.ID, "dst") {
		if m.MatchKey == "a" && m.LastSourceQty != nil {
			gotA = *m.LastSourceQty
		}
	}
	if gotA != 7 || len(store.ListMappings(c.ID, "dst")) != 2 {
		t.Fatalf("updated list=%+v", store.ListMappings(c.ID, "dst"))
	}
}
