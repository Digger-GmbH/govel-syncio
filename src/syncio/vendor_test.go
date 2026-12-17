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
	if !destinationOwnsProduct(conn, "frei", "frei wild", "") {
		t.Fatal("destination should receive its vendor")
	}
	if destinationOwnsProduct(conn, "frei", "FFHead", "") {
		t.Fatal("source-owned vendor must stay off the destination")
	}
	if destinationOwnsProduct(conn, "frei", "Other", "") {
		t.Fatal("unassigned vendor must stay on the source")
	}
	if destinationOwnsProduct(conn, "frei", "", "") {
		t.Fatal("blank vendor is not assigned")
	}
	got := VendorsForShop(conn, "frei")
	if len(got) != 1 || got[0] != "Frei Wild" {
		t.Fatalf("frei vendors %v", got)
	}
}

func TestShopListsSeveralVendorsAndTagRule(t *testing.T) {
	conn := Connection{
		SourceShopID:       "ffhead",
		DestinationShopIDs: []string{"frei"},
		VendorShops: []VendorShop{
			{Vendor: "Frei Wild", ShopID: "frei", TagRules: []string{"fwsc"}},
			{Vendor: "Frei Wild Club", ShopID: "frei"},
		},
	}
	got := VendorsForShop(conn, "frei")
	if len(got) != 2 || got[0] != "Frei Wild" || got[1] != "Frei Wild Club" {
		t.Fatalf("vendors %v", got)
	}
	if !destinationOwnsProduct(conn, "frei", "Club", "Members, FWSC") {
		t.Fatal("fwsc tag should assign the members area to Frei Wild")
	}
	if !destinationOwnsProduct(conn, "frei", "fwsc", "") {
		t.Fatal("fwsc vendor rule should assign the members area to Frei Wild")
	}
	if destinationOwnsProduct(conn, "frei", "Other Band", "tour") {
		t.Fatal("unassigned product must stay on ffhead")
	}
	if len(VendorsForShop(conn, "ffhead")) != 0 {
		t.Fatal("ffhead has no vendor rows; it keeps what is not assigned")
	}
}

func TestEmptyVendorMapDoesNotCopyNamedVendors(t *testing.T) {
	conn := Connection{SourceShopID: "src", DestinationShopIDs: []string{"frei"}}
	if destinationOwnsProduct(conn, "frei", "Frei Wild", "") {
		t.Fatal("named vendor without a row must not be copied")
	}
	if !destinationOwnsProduct(conn, "frei", "", "") {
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
}
