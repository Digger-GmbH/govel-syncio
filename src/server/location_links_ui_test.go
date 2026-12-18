package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocationLinksArePerDestination(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..", "assets", "admin")
	api, err := os.ReadFile(filepath.Join(root, "api.js"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := os.ReadFile(filepath.Join(root, "connections.js"))
	if err != nil {
		t.Fatal(err)
	}
	rewritten := strings.Replace(string(conn), `from "./api.js?v=0.3.22"`, `from "./api.js"`, 1)
	if rewritten == string(conn) {
		t.Fatal("connections.js import was not rewritten for the node check")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "api.js"), api, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "connections.js"), []byte(rewritten), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `
import assert from "node:assert/strict";
import { locationLinksForSave, locationOptionLabel, vendorOptionValues } from "./connections.js";

const links = locationLinksForSave(
  ["dest-a", "dest-b"],
  "src-loc",
  {
    "dest-a": { source: "src-loc", dest: "loc-a" },
    "dest-b": { source: "src-loc", dest: "loc-b" },
  },
);
assert.deepEqual(links, [
  { destination_shop_id: "dest-a", source_location_id: "src-loc", dest_location_id: "loc-a" },
  { destination_shop_id: "dest-b", source_location_id: "src-loc", dest_location_id: "loc-b" },
]);

const partial = locationLinksForSave(
  ["dest-a", "dest-b"],
  "src-loc",
  {
    "dest-a": { source: "src-loc", dest: "loc-a" },
    "dest-b": { source: "src-loc", dest: "" },
  },
);
assert.deepEqual(partial, [
  { destination_shop_id: "dest-a", source_location_id: "src-loc", dest_location_id: "loc-a" },
]);

const mixed = locationLinksForSave(
  ["dest-a", "dest-b"],
  "",
  {
    "dest-a": { source: "src-1", dest: "loc-a" },
    "dest-b": { source: "src-2", dest: "loc-b" },
  },
);
assert.equal(mixed[0].source_location_id, "src-1");
assert.equal(mixed[1].source_location_id, "src-2");
assert.equal(mixed[0].dest_location_id, "loc-a");
assert.equal(mixed[1].dest_location_id, "loc-b");

assert.deepEqual(vendorOptionValues([" Beta ", "alpha", "beta", ""], "Alpha"), ["alpha", "Beta"]);
assert.deepEqual(vendorOptionValues(["Alpha"], "Kept"), ["Alpha", "Kept"]);
assert.deepEqual(vendorOptionValues([], ""), []);

assert.equal(locationOptionLabel({ id: "115365609816", name: "Frei Wild" }), "Frei Wild · 115365609816");
assert.equal(locationOptionLabel({ id: "115365609816" }), "115365609816");
assert.equal(locationOptionLabel({ id: "10", name: "Lager", primary: true, active: false }), "Lager · 10 · primary · inactive");
`
	if err := os.WriteFile(filepath.Join(dir, "check.mjs"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "check.mjs")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}
