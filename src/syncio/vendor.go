package syncio

import (
	"fmt"
	"strings"
)

// VendorShop assigns one product vendor to one shop on a connection.
// A shop lists every row with its shop id, so it can own several vendors.
// TagRules are that vendor's extra matchers. A rule matches a product when the
// product vendor equals the rule or a product tag equals the rule. "fwsc" is
// the Frei Wild members-area rule: vendor fwsc or tag fwsc.
// The source shop keeps every product that matches no row.
type VendorShop struct {
	Vendor   string   `json:"vendor"`
	ShopID   string   `json:"shop_id"`
	TagRules []string `json:"tag_rules,omitempty"`
}

func normalizeVendor(vendor string) string {
	return strings.ToLower(strings.TrimSpace(vendor))
}

func normalizeVendorShops(c Connection) (Connection, error) {
	if len(c.VendorShops) == 0 {
		return c, nil
	}
	allowed := map[string]struct{}{govelShopID(c.SourceShopID): {}}
	for _, id := range c.DestinationShopIDs {
		allowed[govelShopID(id)] = struct{}{}
	}
	seen := map[string]struct{}{}
	out := make([]VendorShop, 0, len(c.VendorShops))
	for _, row := range c.VendorShops {
		vendor := strings.TrimSpace(row.Vendor)
		shopID := strings.TrimSpace(row.ShopID)
		if vendor == "" {
			return c, fmt.Errorf("vendor is required")
		}
		if shopID == "" {
			return c, fmt.Errorf("vendor %q needs a shop", vendor)
		}
		key := normalizeVendor(vendor)
		if _, ok := seen[key]; ok {
			return c, fmt.Errorf("vendor %q is already assigned", vendor)
		}
		if _, ok := allowed[govelShopID(shopID)]; !ok {
			return c, fmt.Errorf("vendor %q must belong to the source shop or a destination", vendor)
		}
		tags := normalizeTagRules(row.TagRules)
		seen[key] = struct{}{}
		out = append(out, VendorShop{Vendor: vendor, ShopID: shopID, TagRules: tags})
	}
	if err := rejectSplitRules(out); err != nil {
		return c, err
	}
	c.VendorShops = out
	return c, nil
}

func normalizeTagRules(rules []string) []string {
	if len(rules) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "" {
			continue
		}
		key := normalizeVendor(rule)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, rule)
	}
	return out
}

// rejectSplitRules keeps one rule on one shop. A tag rule and a vendor name
// that normalize to the same text are the same rule.
func rejectSplitRules(rows []VendorShop) error {
	type claim struct {
		shop string
		what string
	}
	claimed := map[string]claim{}
	note := func(key, shop, what string) error {
		if key == "" {
			return nil
		}
		prev, ok := claimed[key]
		if ok && govelShopID(prev.shop) != govelShopID(shop) {
			return fmt.Errorf("%s %q is already assigned to another shop", what, key)
		}
		if !ok {
			claimed[key] = claim{shop: shop, what: what}
		}
		return nil
	}
	for _, row := range rows {
		if err := note(normalizeVendor(row.Vendor), row.ShopID, "vendor"); err != nil {
			return err
		}
		for _, rule := range row.TagRules {
			if err := note(normalizeVendor(rule), row.ShopID, "tag rule"); err != nil {
				return err
			}
		}
	}
	return nil
}

// VendorsForShop lists the vendors assigned to shopID, in stored order.
// One shop can own several vendors. Tag rules stay on each vendor row.
func VendorsForShop(c Connection, shopID string) []string {
	if govelShopID(shopID) == "" {
		return nil
	}
	var out []string
	for _, row := range c.VendorShops {
		if govelShopID(row.ShopID) == govelShopID(shopID) {
			out = append(out, row.Vendor)
		}
	}
	return out
}

func productTags(tags string) []string {
	if strings.TrimSpace(tags) == "" {
		return nil
	}
	parts := strings.Split(tags, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]struct{}{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		key := normalizeVendor(part)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, part)
	}
	return out
}

func rowMatchesProduct(row VendorShop, vendor string, tags []string) bool {
	if normalizeVendor(vendor) != "" && normalizeVendor(row.Vendor) == normalizeVendor(vendor) {
		return true
	}
	for _, rule := range row.TagRules {
		key := normalizeVendor(rule)
		if key == "" {
			continue
		}
		if normalizeVendor(vendor) == key {
			return true
		}
		for _, tag := range tags {
			if normalizeVendor(tag) == key {
				return true
			}
		}
	}
	return false
}

// productOwner is the shop a product is assigned to. Unassigned products,
// and products that match two shops, stay with the source (ok is false).
func productOwner(c Connection, vendor, tags string) (string, bool) {
	parsed := productTags(tags)
	var owner string
	for _, row := range c.VendorShops {
		if !rowMatchesProduct(row, vendor, parsed) {
			continue
		}
		if owner != "" && govelShopID(owner) != govelShopID(row.ShopID) {
			return "", false
		}
		owner = row.ShopID
	}
	if owner == "" {
		return "", false
	}
	return owner, true
}

// destinationOwnsProduct reports whether destID may receive this product.
// The source keeps every product. A destination receives it only when the
// vendor map assigns it to that shop, by vendor or by one of that vendor's tag rules.
// A blank product with an empty map still matches, so connections that have not
// set ownership keep syncing products that carry no vendor and no tags.
func destinationOwnsProduct(c Connection, destID, vendor, tags string) bool {
	if len(c.VendorShops) == 0 && normalizeVendor(vendor) == "" && len(productTags(tags)) == 0 {
		return true
	}
	owner, ok := productOwner(c, vendor, tags)
	return ok && govelShopID(owner) == govelShopID(destID) && govelShopID(destID) != ""
}
