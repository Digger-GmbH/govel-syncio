package syncio

import "testing"

func TestDestinationOwnsOnlyAssignedVendor(t *testing.T) {
	conn := Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"dest"},
		VendorShops: []VendorShop{
			{Vendor: "Alpha", ShopID: "dest"},
			{Vendor: "Source", ShopID: "src"},
		},
	}
	if !destinationOwnsProduct(conn, "dest", "alpha") {
		t.Fatal("destination should receive its vendor")
	}
	if destinationOwnsProduct(conn, "dest", "Source") {
		t.Fatal("source-owned vendor must stay off the destination")
	}
	if destinationOwnsProduct(conn, "dest", "Other") {
		t.Fatal("unassigned vendor must stay on the source")
	}
	if destinationOwnsProduct(conn, "dest", "") {
		t.Fatal("blank vendor is not assigned")
	}
	got := VendorsForShop(conn, "dest")
	if len(got) != 1 || got[0] != "Alpha" {
		t.Fatalf("dest vendors %v", got)
	}
}

func TestShopListsSeveralVendorsAndImportTags(t *testing.T) {
	conn := Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"dest"},
		VendorShops: []VendorShop{
			{Vendor: "Alpha", ShopID: "dest"},
			{
				Vendor: "Beta", ShopID: "dest",
				Conditions: []TagCondition{{
					Match: "vendor", Equals: "Beta", ExtraTags: []string{"season"},
				}},
			},
		},
	}
	conn, err := normalizeVendorShops(conn)
	if err != nil {
		t.Fatal(err)
	}
	got := VendorsForShop(conn, "dest")
	if len(got) != 2 || got[0] != "Alpha" || got[1] != "Beta" {
		t.Fatalf("vendors %v", got)
	}
	if !destinationOwnsProduct(conn, "dest", "Beta") {
		t.Fatal("the second vendor should belong to the destination")
	}
	if destinationOwnsProduct(conn, "dest", "Club") {
		t.Fatal("a product tag must not assign the shop")
	}
	if destinationOwnsProduct(conn, "dest", "Other Band") {
		t.Fatal("unassigned product must stay on the source")
	}
	if len(VendorsForShop(conn, "src")) != 0 {
		t.Fatal("the source has no vendor rows; it keeps what is not assigned")
	}
	if tags := importTags(conn, "Beta", "members"); tags != "members, season" {
		t.Fatalf("import tags %q", tags)
	}
	if tags := importTags(conn, "Beta", "Season, members"); tags != "Season, members" {
		t.Fatalf("duplicate tag %q", tags)
	}
	if tags := importTags(conn, "Alpha", ""); tags != "" {
		t.Fatalf("vendor without a condition was tagged %q", tags)
	}
	cond := conn.VendorShops[1].Conditions
	if len(cond) != 1 || len(cond[0].ExtraTags) != 1 || cond[0].ExtraTags[0] != "season" {
		t.Fatalf("condition %#v", cond)
	}
}

func TestEmptyVendorMapDoesNotCopyNamedVendors(t *testing.T) {
	conn := Connection{SourceShopID: "src", DestinationShopIDs: []string{"dest"}}
	if destinationOwnsProduct(conn, "dest", "Alpha") {
		t.Fatal("named vendor without a row must not be copied")
	}
	if !destinationOwnsProduct(conn, "dest", "") {
		t.Fatal("blank vendor stays matchable until ownership is set")
	}
}

func TestNormalizeVendorShopsRejectsDuplicateAndForeignShop(t *testing.T) {
	_, err := normalizeVendorShops(Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"dest"},
		VendorShops: []VendorShop{
			{Vendor: "Alpha", ShopID: "other"},
		},
	})
	if err == nil {
		t.Fatal("expected a shop that is not on the connection to be rejected")
	}
	_, err = normalizeVendorShops(Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"dest"},
		VendorShops: []VendorShop{
			{Vendor: "Alpha", ShopID: "dest"},
			{Vendor: "alpha", ShopID: "src"},
		},
	})
	if err == nil {
		t.Fatal("expected a duplicate vendor to be rejected")
	}
	_, err = normalizeVendorShops(Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"dest"},
		VendorShops: []VendorShop{
			{Vendor: "Beta", ShopID: "dest", Conditions: []TagCondition{{Match: "tag", Equals: "Beta", ExtraTags: []string{"season"}}}},
		},
	})
	if err == nil {
		t.Fatal("expected an unsupported condition match to be rejected")
	}
}
