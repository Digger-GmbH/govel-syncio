package syncio

import (
	"strings"
	"testing"
	"time"
)

func TestProductMappingInsertIsOneStatement(t *testing.T) {
	when := time.Date(2026, 12, 17, 22, 7, 20, 0, time.UTC)
	qty := int32(4)
	mappings := []ProductMapping{
		{
			ID: "11111111-1111-4111-8111-111111111111", ConnectionID: "22222222-2222-4222-8222-222222222222",
			DestinationShopID: "33333333333333333333333333333333", MatchKey: "sku-a", MatchKind: "sku",
			LastSourceQty: &qty, LastSyncedAt: &when, CreatedAt: when, UpdatedAt: when,
		},
		{
			ID: "44444444-4444-4444-8444-444444444444", ConnectionID: "22222222-2222-4222-8222-222222222222",
			DestinationShopID: "33333333333333333333333333333333", MatchKey: "sku-b",
			CreatedAt: when, UpdatedAt: when,
		},
	}
	queries, argSets, err := productMappingInserts(mappings)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 1 || len(argSets) != 1 {
		t.Fatalf("statements=%d", len(queries))
	}
	if strings.Count(queries[0], ",($") != 1 {
		t.Fatalf("query=%s", queries[0])
	}
	if !strings.Contains(queries[0], "$1") || !strings.Contains(queries[0], "$32") || strings.Contains(queries[0], "$33") {
		t.Fatalf("placeholders=%s", queries[0])
	}
	if len(argSets[0]) != 32 {
		t.Fatalf("args=%d", len(argSets[0]))
	}
	if argSets[0][3] != "sku-a" || argSets[0][19] != "sku-b" {
		t.Fatalf("keys=%v %v", argSets[0][3], argSets[0][19])
	}
	if argSets[0][4] != "sku" {
		t.Fatalf("kind=%v", argSets[0][4])
	}
	if argSets[0][2] != "33333333-3333-3333-3333-333333333333" {
		t.Fatalf("dest=%v", argSets[0][2])
	}
}

func TestProductMappingInsertChunksPastLimit(t *testing.T) {
	when := time.Date(2026, 12, 17, 22, 7, 20, 0, time.UTC)
	mappings := make([]ProductMapping, productMappingInsertChunk+1)
	for i := range mappings {
		mappings[i] = ProductMapping{
			ID: "11111111-1111-4111-8111-111111111111", ConnectionID: "22222222-2222-4222-8222-222222222222",
			DestinationShopID: "33333333-3333-4333-8333-333333333333", MatchKey: "sku",
			CreatedAt: when, UpdatedAt: when,
		}
	}
	queries, argSets, err := productMappingInserts(mappings)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 || len(argSets[0]) != productMappingInsertChunk*16 || len(argSets[1]) != 16 {
		t.Fatalf("queries=%d first=%d second=%d", len(queries), len(argSets[0]), len(argSets[1]))
	}
}

func TestProductMappingInsertRejectsBadShop(t *testing.T) {
	_, _, err := productMappingInserts([]ProductMapping{{
		ID: "11111111-1111-4111-8111-111111111111", ConnectionID: "22222222-2222-4222-8222-222222222222",
		DestinationShopID: "not-a-shop", MatchKey: "sku",
	}})
	if err == nil || !strings.Contains(err.Error(), "destination_shop_id") {
		t.Fatalf("err=%v", err)
	}
}
