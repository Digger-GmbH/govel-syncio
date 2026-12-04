package syncio

import (
	"testing"
	"time"
)

func TestPlanInventoryDirectionsAndConflict(t *testing.T) {
	srcAt := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	destAt := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)

	got := planInventoryWrite("dest_to_source", ConflictNewest, 1, 4, srcAt, destAt, true, true)
	if got.Skip || got.Side != "source" || got.Qty != 4 {
		t.Fatalf("dest_to_source: %+v", got)
	}

	got = planInventoryWrite("source_to_dest", ConflictDestWins, 5, 1, srcAt, destAt, true, true)
	if got.Skip || got.Side != "dest" || got.Qty != 5 {
		t.Fatalf("source_to_dest ignores dest_wins: %+v", got)
	}

	got = planInventoryWrite("two_way", ConflictSourceWins, 5, 9, destAt, srcAt, true, true)
	if got.Side != "dest" || got.Qty != 5 {
		t.Fatalf("source_wins: %+v", got)
	}
	got = planInventoryWrite("two_way", ConflictDestWins, 5, 9, srcAt, destAt, true, true)
	if got.Side != "source" || got.Qty != 9 {
		t.Fatalf("dest_wins: %+v", got)
	}
	got = planInventoryWrite("two_way", ConflictNewest, 5, 1, destAt, srcAt, true, true)
	if got.Side != "dest" || got.Qty != 5 {
		t.Fatalf("newest source later should write dest: %+v", got)
	}
	got = planInventoryWrite("two_way", ConflictNewest, 2, 9, srcAt, destAt, true, true)
	if got.Side != "source" || got.Qty != 9 {
		t.Fatalf("newest dest later should write source: %+v", got)
	}
	got = planInventoryWrite("two_way", ConflictNewest, 2, 9, srcAt, srcAt, true, true)
	if !got.Skip {
		t.Fatalf("equal timestamps must not overwrite: %+v", got)
	}
	got = planInventoryWrite("two_way", "", 5, 1, time.Time{}, time.Time{}, false, false)
	if !got.Skip || got.Reason == "" {
		t.Fatalf("default newest without timestamps baselines: %+v", got)
	}
	if normalizeConflictPolicy("") != ConflictNewest {
		t.Fatal("default policy")
	}
	clamped := planInventoryWrite("source_to_dest", ConflictNewest, -3, 1, srcAt, destAt, true, true)
	if clamped.Qty != 0 {
		t.Fatalf("negative clamp: %+v", clamped)
	}
}

func TestBuildAttributePayloadCopiesMedia(t *testing.T) {
	ref := variantRef{
		Title: "Tee", Price: "9.00",
		Images:     []map[string]any{{"src": "https://cdn.example/a.jpg", "alt": "front"}},
		Metafields: []map[string]any{{"namespace": "custom", "key": "fit", "value": "regular"}},
		Variants:   []map[string]any{{"sku": "SKU1", "option1": "M", "price": "9.00"}},
	}
	attrs := buildAttributePayload(ref, []string{"images", "variants", "metafields", "title"})
	images, ok := attrs["images"].([]map[string]any)
	if !ok || len(images) != 1 || images[0]["src"] != "https://cdn.example/a.jpg" {
		t.Fatalf("images=%#v", attrs["images"])
	}
	variants, ok := attrs["variants"].([]map[string]any)
	if !ok || variants[0]["option1"] != "M" {
		t.Fatalf("variants=%#v", attrs["variants"])
	}
	mfs, ok := attrs["metafields"].([]map[string]any)
	if !ok || mfs[0]["key"] != "fit" {
		t.Fatalf("metafields=%#v", attrs["metafields"])
	}
	if _, isBool := attrs["images"].(bool); isBool {
		t.Fatal("images must not be a boolean flag")
	}
}
