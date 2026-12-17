package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectionsStayInTheSpace(t *testing.T) {
	root := filepath.Join("..", "..")
	dash := readAsset(t, filepath.Join(root, "assets/admin/syncio-dashboard.js"))
	entry := readAsset(t, filepath.Join(root, "assets/admin/syncio-dashboard-entry.js"))
	connEntry := readAsset(t, filepath.Join(root, "assets/admin/connections-entry.js"))
	apiJS := readAsset(t, filepath.Join(root, "assets/admin/api.js"))
	manifest := readAsset(t, filepath.Join(root, "manifest.json"))

	for _, forbidden := range []string{"location.assign", "location.href", "window.open", "window.top"} {
		if strings.Contains(dash, forbidden) {
			t.Fatalf("dashboard still leaves the space via %s", forbidden)
		}
	}
	for _, needle := range []string{"onOpenConnections", "mountSyncioConnections"} {
		if !strings.Contains(dash, needle) {
			t.Fatalf("dashboard missing %s", needle)
		}
	}
	for _, needle := range []string{
		"function openConnectionsWidget",
		"mountSyncioConnections",
		"connections-entry.js",
		"global.mountSyncioDashboard = mountSyncioDashboard",
	} {
		if !strings.Contains(entry, needle) {
			t.Fatalf("dashboard entry missing %s", needle)
		}
	}
	for _, needle := range []string{
		"global.mountSyncioConnections = mountSyncioConnections",
		"loadSpa",
	} {
		if !strings.Contains(connEntry, needle) {
			t.Fatalf("connections entry missing %s", needle)
		}
	}
	if strings.Contains(connEntry, "registerGovelComponent") && strings.Contains(connEntry, "registerGovelComponent(") {
		t.Fatal("connections entry must not register as a React component")
	}
	for _, needle := range []string{
		`"/intra/"`,
		`headers["X-CSRF-Token"]`,
		"raw.trim().slice(0, 240)",
		"the response was an HTML page, not a JSON result",
		`cur.status !== "running"`,
	} {
		if !strings.Contains(apiJS, needle) {
			t.Fatalf("api.js missing %s", needle)
		}
	}
	for _, needle := range []string{
		`"bundleType": "iife"`,
		`"entryFunction": "mountSyncioConnections"`,
		`"entryFunction": "mountSyncioDashboard"`,
		`syncio-dashboard-entry.js?v=`,
		`connections-entry.js?v=0.3.18`,
	} {
		if !strings.Contains(manifest, needle) {
			t.Fatalf("manifest missing %s", needle)
		}
	}
	dashJS := readAsset(t, filepath.Join(root, "assets/admin/syncio-dashboard.js"))
	if !strings.Contains(dashJS, `mountProductList`) || !strings.Contains(dashJS, "Product list") {
		t.Fatal("dashboard does not open the product list")
	}
	productsJS := readAsset(t, filepath.Join(root, "assets/admin/products.js"))
	for _, needle := range []string{
		"Check mapping",
		"Map vendor",
		"Sync vendor",
		"mapOneProduct",
		"syncOneProduct",
		"checkVendorMapping",
		"bulkReady",
		"sync_status",
		"product.mapping",
	} {
		if !strings.Contains(productsJS, needle) {
			t.Fatalf("products.js missing %s", needle)
		}
	}
	if strings.Contains(productsJS, "/api/jobs/sync-products") || strings.Contains(productsJS, "/api/jobs/map-products") {
		t.Fatal("product list calls the catalog-wide sync")
	}
	if strings.Contains(productsJS, "Add vendor") {
		t.Fatal("product list edits the vendor dropdown")
	}
	connJS := readAsset(t, filepath.Join(root, "assets/admin/connections.js"))
	for _, needle := range []string{
		"locationLinksForSave",
		"listLocations",
		"dest_locations",
		"Source location",
		"Match SKU",
		"match_by_sku",
		"Minutes after paid",
		"Transfer window start",
		"Transfer window end",
		"Vendor ownership",
		"listVendors",
		"vendorOptionValues",
		"Select a source shop first",
		"Add vendor",
		"vendor-row",
	} {
		if !strings.Contains(connJS, needle) {
			t.Fatalf("connections.js missing %s", needle)
		}
	}
	if strings.Contains(connJS, "Shopify location id on each destination") || strings.Contains(connJS, "dest_location_id: dstLoc") {
		t.Fatal("connections form still copies one destination location id onto every shop")
	}
	if !strings.Contains(apiJS, "listLocations") {
		t.Fatal("api.js missing listLocations")
	}
	if !strings.Contains(apiJS, "listVendors") {
		t.Fatal("api.js missing listVendors")
	}
	if strings.Contains(connJS, `placeholder: "Vendor"`) {
		t.Fatal("vendor field is still free text")
	}
	for _, path := range []string{"connections-entry.js", "syncio-dashboard-entry.js"} {
		entryJS := readAsset(t, filepath.Join(root, "assets/admin", path))
		if !strings.Contains(entryJS, `var ASSET_VERSION = "0.3.18"`) {
			t.Fatalf("%s asset query is not cache-busted at 0.3.18", path)
		}
		if !strings.Contains(entryJS, "(function (global)") {
			t.Fatalf("%s is not a classic IIFE", path)
		}
	}
}

func readAsset(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
