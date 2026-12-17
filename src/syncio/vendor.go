package syncio

import (
	"fmt"
	"strings"
)

// VendorShop assigns one product vendor to one shop on a connection.
// A shop lists every row with its shop id, so it can own several vendors.
// Conditions do not choose the shop. On import they add extra tags when they match.
// The source shop keeps every product whose vendor matches no row.
type VendorShop struct {
	Vendor     string         `json:"vendor"`
	ShopID     string         `json:"shop_id"`
	Conditions []TagCondition `json:"conditions,omitempty"`
}

// TagCondition is one import rule stored on a vendor row.
// Match names the product field. Equals is the value that field must have.
// ExtraTags is the list applied when the condition matches. The example
// vendor fwsc stores match "vendor", equals "fwsc", extra_tags ["fwsc"].
type TagCondition struct {
	Match     string   `json:"match"`
	Equals    string   `json:"equals"`
	ExtraTags []string `json:"extra_tags"`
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
		conditions, err := normalizeConditions(row.Conditions)
		if err != nil {
			return c, fmt.Errorf("vendor %q: %w", vendor, err)
		}
		seen[key] = struct{}{}
		out = append(out, VendorShop{Vendor: vendor, ShopID: shopID, Conditions: conditions})
	}
	c.VendorShops = out
	return c, nil
}

func normalizeConditions(conditions []TagCondition) ([]TagCondition, error) {
	if len(conditions) == 0 {
		return nil, nil
	}
	out := make([]TagCondition, 0, len(conditions))
	for _, cond := range conditions {
		match := strings.ToLower(strings.TrimSpace(cond.Match))
		switch match {
		case "vendor":
		case "":
			return nil, fmt.Errorf("a condition needs a match")
		default:
			return nil, fmt.Errorf("condition match %q is not supported", cond.Match)
		}
		equals := strings.TrimSpace(cond.Equals)
		if equals == "" {
			return nil, fmt.Errorf("a condition needs a value")
		}
		tags := normalizeTagList(cond.ExtraTags)
		if len(tags) == 0 {
			return nil, fmt.Errorf("a condition needs extra tags")
		}
		out = append(out, TagCondition{Match: match, Equals: equals, ExtraTags: tags})
	}
	return out, nil
}

func normalizeTagList(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		key := normalizeVendor(tag)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, tag)
	}
	return out
}

// VendorsForShop lists the vendors assigned to shopID, in stored order.
// One shop can own several vendors. Conditions stay on each vendor row.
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

func conditionMatches(cond TagCondition, vendor string) bool {
	switch strings.ToLower(strings.TrimSpace(cond.Match)) {
	case "vendor":
		return normalizeVendor(cond.Equals) != "" && normalizeVendor(cond.Equals) == normalizeVendor(vendor)
	default:
		return false
	}
}

// importTags appends the extra tags of every condition that matches this product.
// Only the row for the product's own vendor is considered. Tags never choose the shop.
func importTags(c Connection, vendor, tags string) string {
	existing := productTags(tags)
	seen := map[string]struct{}{}
	for _, tag := range existing {
		seen[normalizeVendor(tag)] = struct{}{}
	}
	out := append([]string{}, existing...)
	if normalizeVendor(vendor) == "" {
		return strings.Join(out, ", ")
	}
	for _, row := range c.VendorShops {
		if normalizeVendor(row.Vendor) != normalizeVendor(vendor) {
			continue
		}
		for _, cond := range row.Conditions {
			if !conditionMatches(cond, vendor) {
				continue
			}
			for _, tag := range cond.ExtraTags {
				key := normalizeVendor(tag)
				if key == "" {
					continue
				}
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
				out = append(out, strings.TrimSpace(tag))
			}
		}
	}
	return strings.Join(out, ", ")
}

// productOwner is the shop a product is assigned to. Unassigned products stay
// with the source (ok is false). A product tag does not assign a shop.
func productOwner(c Connection, vendor string) (string, bool) {
	key := normalizeVendor(vendor)
	if key == "" {
		return "", false
	}
	var owner string
	for _, row := range c.VendorShops {
		if normalizeVendor(row.Vendor) != key {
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
// vendor map assigns that vendor to the destination.
// A blank product with an empty map still matches, so connections that have not
// set ownership keep syncing products that carry no vendor.
func destinationOwnsProduct(c Connection, destID, vendor string) bool {
	if len(c.VendorShops) == 0 && normalizeVendor(vendor) == "" {
		return true
	}
	owner, ok := productOwner(c, vendor)
	return ok && govelShopID(owner) == govelShopID(destID) && govelShopID(destID) != ""
}
