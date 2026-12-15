package syncio

import (
	"strconv"
	"testing"
)

func matchCatalogs() (src, dest []ShopifyProduct) {
	src = []ShopifyProduct{{ID: 1, Variants: []ShopifyVariant{
		{ID: 10, SKU: "AAA", Barcode: "111"},
		{ID: 11, SKU: "BBB", Barcode: "222"},
		{ID: 12, SKU: "CCC"},
		{ID: 13, Barcode: "333"},
	}}}
	// Barcode 222 is on two destinations. The different-SKU row is last so a barcode-only
	// index keeps that row. AND matching still finds BBB+222 on variant 22.
	dest = []ShopifyProduct{{ID: 2, Variants: []ShopifyVariant{
		{ID: 20, SKU: "AAA", Barcode: "999"},
		{ID: 22, SKU: "BBB", Barcode: "222"},
		{ID: 23, SKU: "CCC", Barcode: "444"},
		{ID: 24, Barcode: "333"},
		{ID: 21, SKU: "ZZZ", Barcode: "222"},
	}}}
	return src, dest
}

func linkedIDs(src, dest variantIndex) map[int64]int64 {
	out := map[int64]int64{}
	for key, s := range src.match {
		d, ok := dest.match[key]
		if !ok {
			continue
		}
		out[s.VariantID] = d.VariantID
	}
	return out
}

func TestMatchModes(t *testing.T) {
	srcProducts, destProducts := matchCatalogs()

	sku := linkedIDs(indexVariants(srcProducts, true, false), indexVariants(destProducts, true, false))
	if sku[10] != 20 || sku[11] != 22 || sku[12] != 23 {
		t.Fatalf("sku-only links = %v", sku)
	}
	if _, ok := sku[13]; ok {
		t.Fatalf("sku-only linked a barcode-only variant: %v", sku)
	}
	if _, ok := indexVariants(srcProducts, true, false).match["barcode:111"]; ok {
		t.Fatal("sku-only indexed a barcode")
	}

	bar := linkedIDs(indexVariants(srcProducts, false, true), indexVariants(destProducts, false, true))
	if bar[11] != 21 || bar[13] != 24 {
		t.Fatalf("barcode-only links = %v", bar)
	}
	if _, ok := bar[10]; ok {
		t.Fatalf("barcode-only linked AAA, whose barcode is not on the destination: %v", bar)
	}
	if _, ok := bar[12]; ok {
		t.Fatalf("barcode-only linked CCC, which has no barcode: %v", bar)
	}
	if _, ok := indexVariants(srcProducts, false, true).match["sku:aaa"]; ok {
		t.Fatal("barcode-only indexed a sku")
	}

	both := linkedIDs(indexVariants(srcProducts, true, true), indexVariants(destProducts, true, true))
	if len(both) != 1 || both[11] != 22 {
		t.Fatalf("both-on links = %v, want only BBB+222 → 22", both)
	}
	if _, ok := indexVariants(srcProducts, true, true).match["sku:bbb"]; ok {
		t.Fatal("both-on still matches by sku alone")
	}
	if _, ok := indexVariants(srcProducts, true, true).match["barcode:222"]; ok {
		t.Fatal("both-on still matches by barcode alone")
	}

	none := indexVariants(srcProducts, false, false)
	if len(none.match) != 0 {
		t.Fatalf("both-off indexed %d keys", len(none.match))
	}
	if none.byID[11].SKU != "BBB" {
		t.Fatal("both-off dropped the variant id index")
	}
}

func TestManualLinkResolvesWhenFlagsDoNotIndexIt(t *testing.T) {
	products := []ShopifyProduct{{ID: 1, Variants: []ShopifyVariant{
		{ID: 11, SKU: "AAA"},
		{ID: 22, SKU: "BBB", Barcode: "9"},
	}}}
	idx := indexVariants(products, true, true)
	ref, ok := lookupMappedRef(idx, "manual", "MANUAL-1", "11")
	if !ok || ref.VariantID != 11 {
		t.Fatalf("manual link ok=%v ref=%d", ok, ref.VariantID)
	}
	keyed, ok := lookupMappedRef(idx, "both", "bbb\x1f9", "")
	if !ok || keyed.VariantID != 22 {
		id := strconv.FormatInt(keyed.VariantID, 10)
		t.Fatalf("both key ok=%v id=%s", ok, id)
	}
}
