package syncio

import (
	"testing"
)

func TestIndexVariantsSKUAndBarcode(t *testing.T) {
	products := []ShopifyProduct{{
		ID: 1,
		Variants: []ShopifyVariant{
			{ID: 10, SKU: "ABC", Barcode: "111", InventoryQuantity: 5},
			{ID: 11, SKU: "", Barcode: "222", InventoryQuantity: 1},
		},
	}}
	idx := indexVariants(products, true, false)
	if _, ok := idx.match["sku:abc"]; !ok {
		t.Fatal("missing sku")
	}
	if _, ok := idx.match["barcode:111"]; ok {
		t.Fatal("sku-only indexed a barcode")
	}
	bar := indexVariants(products, false, true)
	if _, ok := bar.match["barcode:111"]; !ok || bar.match["barcode:222"].VariantID != 11 {
		t.Fatal("barcode-only index")
	}
	if _, ok := bar.match["sku:abc"]; ok {
		t.Fatal("barcode-only indexed a sku")
	}
}
