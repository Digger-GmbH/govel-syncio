package syncio

import "testing"

func TestDestinationOwnsOnlyAssignedVendor(t *testing.T) {
	conn := Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"frei"},
		VendorShops: []VendorShop{
			{Vendor: "Frei Wild", ShopID: "frei"},
			{Vendor: "FFHead", ShopID: "src"},
		},
	}
	if !destinationOwnsProduct(conn, "frei", "frei wild") {
		t.Fatal("destination should receive its vendor")
	}
	if destinationOwnsProduct(conn, "frei", "FFHead") {
		t.Fatal("source-owned vendor must stay off the destination")
	}
	if destinationOwnsProduct(conn, "frei", "Other") {
		t.Fatal("unassigned vendor must stay on the source")
	}
	if destinationOwnsProduct(conn, "frei", "") {
		t.Fatal("blank vendor is not assigned")
	}
	got := VendorsForShop(conn, "frei")
	if len(got) != 1 || got[0] != "Frei Wild" {
		t.Fatalf("frei vendors %v", got)
	}
}

func TestShopListsSeveralVendorsAndImportTags(t *testing.T) {
	conn := Connection{
		SourceShopID:       "ffhead",
		DestinationShopIDs: []string{"frei"},
		VendorShops: []VendorShop{
			{Vendor: "Frei Wild", ShopID: "frei"},
			{
				Vendor: "fwsc", ShopID: "frei",
				Conditions: []TagCondition{{
					Match: "vendor", Equals: "fwsc", ExtraTags: []string{"fwsc"},
				}},
			},
		},
	}
	conn, err := normalizeVendorShops(conn)
	if err != nil {
		t.Fatal(err)
	}
	got := VendorsForShop(conn, "frei")
	if len(got) != 2 || got[0] != "Frei Wild" || got[1] != "fwsc" {
		t.Fatalf("vendors %v", got)
	}
	if !destinationOwnsProduct(conn, "frei", "fwsc") {
		t.Fatal("vendor fwsc should belong to Frei Wild")
	}
	if destinationOwnsProduct(conn, "frei", "Club") {
		t.Fatal("a product tag must not assign the shop")
	}
	if destinationOwnsProduct(conn, "frei", "Other Band") {
		t.Fatal("unassigned product must stay on ffhead")
	}
	if len(VendorsForShop(conn, "ffhead")) != 0 {
		t.Fatal("ffhead has no vendor rows; it keeps what is not assigned")
	}
	if tags := importTags(conn, "fwsc", "members"); tags != "members, fwsc" {
		t.Fatalf("import tags %q", tags)
	}
	if tags := importTags(conn, "fwsc", "FWSC, members"); tags != "FWSC, members" {
		t.Fatalf("duplicate tag %q", tags)
	}
	if tags := importTags(conn, "Frei Wild", ""); tags != "" {
		t.Fatalf("vendor without a condition was tagged %q", tags)
	}
	if len(conn.VendorShops[1].Conditions) != 1 || len(conn.VendorShops[1].Conditions[0].ExtraTags) != 1 || conn.VendorShops[1].Conditions[0].ExtraTags[0] != "fwsc" {
		t.Fatalf("condition %#v", conn.VendorShops[1].Conditions)
	}
}

func TestEmptyVendorMapDoesNotCopyNamedVendors(t *testing.T) {
	conn := Connection{SourceShopID: "src", DestinationShopIDs: []string{"frei"}}
	if destinationOwnsProduct(conn, "frei", "Frei Wild") {
		t.Fatal("named vendor without a row must not be copied")
	}
	if !destinationOwnsProduct(conn, "frei", "") {
		t.Fatal("blank vendor stays matchable until ownership is set")
	}
}

func TestNormalizeVendorShopsRejectsDuplicateAndForeignShop(t *testing.T) {
	_, err := normalizeVendorShops(Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"frei"},
		VendorShops: []VendorShop{
			{Vendor: "Frei Wild", ShopID: "other"},
		},
	})
	if err == nil {
		t.Fatal("expected a shop that is not on the connection to be rejected")
	}
	_, err = normalizeVendorShops(Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"frei"},
		VendorShops: []VendorShop{
			{Vendor: "Frei Wild", ShopID: "frei"},
			{Vendor: "frei wild", ShopID: "src"},
		},
	})
	if err == nil {
		t.Fatal("expected a duplicate vendor to be rejected")
	}
	_, err = normalizeVendorShops(Connection{
		SourceShopID:       "src",
		DestinationShopIDs: []string{"frei"},
		VendorShops: []VendorShop{
			{Vendor: "fwsc", ShopID: "frei", Conditions: []TagCondition{{Match: "tag", Equals: "fwsc", ExtraTags: []string{"fwsc"}}}},
		},
	})
	if err == nil {
		t.Fatal("expected an unsupported condition match to be rejected")
	}
}
