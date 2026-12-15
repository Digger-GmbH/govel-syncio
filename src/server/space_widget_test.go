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
	for _, needle := range []string{`"/intra/"`, `headers["X-CSRF-Token"]`, "raw.trim().slice(0, 240)"} {
		if !strings.Contains(apiJS, needle) {
			t.Fatalf("api.js missing %s", needle)
		}
	}
	for _, needle := range []string{
		`"bundleType": "iife"`,
		`"entryFunction": "mountSyncioConnections"`,
		`"entryFunction": "mountSyncioDashboard"`,
		`syncio-dashboard-entry.js?v=`,
	} {
		if !strings.Contains(manifest, needle) {
			t.Fatalf("manifest missing %s", needle)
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
