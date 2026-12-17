package syncio

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	productStatusSynced   = "synced"
	productStatusMapped   = "mapped"
	productStatusUnmapped = "unmapped"
	productStatusExcluded = "excluded"
)

// ProductListRow is one source product on the Syncio product list.
// SyncStatus is synced, mapped, unmapped, or excluded.
// Mapping is the destination link for this product, or why it has none.
type ProductListRow struct {
	SourceProductID   string     `json:"source_product_id"`
	Title             string     `json:"title"`
	Vendor            string     `json:"vendor"`
	SKU               string     `json:"sku"`
	DestinationShopID string     `json:"destination_shop_id"`
	SyncStatus        string     `json:"sync_status"`
	Mapping           string     `json:"mapping"`
	DestProductID     string     `json:"dest_product_id,omitempty"`
	MatchKey          string     `json:"match_key,omitempty"`
	MappedVariants    int        `json:"mapped_variants"`
	VariantCount      int        `json:"variant_count"`
	LastSyncedAt      *time.Time `json:"last_synced_at,omitempty"`
}

// VendorMappingCheck is the gate in front of a vendor bulk map or sync.
// OK is true only when the vendor is assigned to the destination and at least
// one source product carries that vendor. A failed check writes nothing.
type VendorMappingCheck struct {
	OK                bool   `json:"ok"`
	Vendor            string `json:"vendor"`
	DestinationShopID string `json:"destination_shop_id"`
	AssignedShopID    string `json:"assigned_shop_id,omitempty"`
	ProductCount      int    `json:"product_count"`
	Reason            string `json:"reason,omitempty"`
}

// ListProducts reads the source catalog and the stored mappings for one destination.
// It does not map, create, or update any product.
func (e *Engine) ListProducts(ctx context.Context, connectionID, destShopID string) ([]ProductListRow, error) {
	conn, err := e.connectionForDest(connectionID, destShopID)
	if err != nil {
		return nil, err
	}
	products, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return nil, fmt.Errorf("list source products: %w", err)
	}
	rows := buildProductList(conn, destShopID, products, e.Store.ListMappings(conn.ID, destShopID))
	return rows, nil
}

// MapOneProduct links one source product to the destination by the connection match rule.
// Other products are left untouched. It does not create products.
func (e *Engine) MapOneProduct(ctx context.Context, connectionID, destShopID, sourceProductID string) (res *ProductSyncResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		e.recordJob(connectionID, "map_product", false, err, blockedOf(res), "", "")
	}()
	res, err = e.mapOneProduct(ctx, connectionID, destShopID, sourceProductID)
	return res, err
}

func (e *Engine) mapOneProduct(ctx context.Context, connectionID, destShopID, sourceProductID string) (*ProductSyncResult, error) {
	conn, product, err := e.loadOneProduct(ctx, connectionID, destShopID, sourceProductID)
	if err != nil {
		return nil, err
	}
	if !destinationOwnsProduct(conn, destShopID, product.Vendor) {
		return nil, fmt.Errorf("vendor not assigned to this shop")
	}
	destProducts, err := e.Shopify.ListAllProducts(ctx, destShopID)
	if err != nil {
		return nil, fmt.Errorf("list dest products: %w", err)
	}
	destIdx := indexVariants(destProducts, conn.MatchBySKU, conn.MatchByBarcode)
	res := &ProductSyncResult{Notes: "mapped one product"}
	e.linkProduct(conn, destShopID, product, destIdx, res)
	return res, nil
}

// SyncOneProduct pushes the enabled attributes for one already mapped product.
// It does not map or sync any other product, and it does not create products.
func (e *Engine) SyncOneProduct(ctx context.Context, connectionID, destShopID, sourceProductID string) (res *ProductSyncResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		e.recordJob(connectionID, "sync_product", false, err, blockedOf(res), "", "")
	}()
	res, err = e.syncOneProduct(ctx, connectionID, destShopID, sourceProductID)
	return res, err
}

func (e *Engine) syncOneProduct(ctx context.Context, connectionID, destShopID, sourceProductID string) (*ProductSyncResult, error) {
	conn, product, err := e.loadOneProduct(ctx, connectionID, destShopID, sourceProductID)
	if err != nil {
		return nil, err
	}
	if !conn.Enabled || !conn.ProductSyncEnabled {
		return &ProductSyncResult{Notes: "product sync disabled on connection"}, nil
	}
	if !destinationOwnsProduct(conn, destShopID, product.Vendor) {
		return nil, fmt.Errorf("vendor not assigned to this shop")
	}
	attrs := enabledProductAttrs(conn)
	if len(attrs) == 0 {
		return &ProductSyncResult{Notes: "no attribute toggles enabled"}, nil
	}
	if err := e.Shopify.RequireUseCase(ctx, destShopID, UseCaseProductWrite); err != nil {
		return nil, err
	}
	res := &ProductSyncResult{Notes: "synced one product"}
	e.pushProduct(ctx, conn, destShopID, product, attrs, res)
	if res.Applied == 0 && res.Blocked == 0 {
		res.Notes = "map this product before syncing it"
	}
	return res, nil
}

// CheckVendorMapping reports whether a vendor bulk is allowed.
// It reads the source catalog and does not write.
func (e *Engine) CheckVendorMapping(ctx context.Context, connectionID, destShopID, vendor string) (VendorMappingCheck, error) {
	conn, err := e.connectionForDest(connectionID, destShopID)
	if err != nil {
		return VendorMappingCheck{}, err
	}
	products, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return VendorMappingCheck{}, fmt.Errorf("list source products: %w", err)
	}
	return evaluateVendorMapping(conn, destShopID, vendor, products), nil
}

// MapVendor links only the products of one vendor, and only after the vendor mapping check passes.
func (e *Engine) MapVendor(ctx context.Context, connectionID, destShopID, vendor string) (res *ProductSyncResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		e.recordJob(connectionID, "map_vendor", false, err, blockedOf(res), "", "")
	}()
	res, err = e.mapVendor(ctx, connectionID, destShopID, vendor)
	return res, err
}

func (e *Engine) mapVendor(ctx context.Context, connectionID, destShopID, vendor string) (*ProductSyncResult, error) {
	conn, owned, err := e.vendorOwnedProducts(ctx, connectionID, destShopID, vendor)
	if err != nil {
		return nil, err
	}
	destProducts, err := e.Shopify.ListAllProducts(ctx, destShopID)
	if err != nil {
		return nil, fmt.Errorf("list dest products: %w", err)
	}
	destIdx := indexVariants(destProducts, conn.MatchBySKU, conn.MatchByBarcode)
	res := &ProductSyncResult{Notes: "mapped one vendor"}
	for _, product := range owned {
		e.linkProduct(conn, destShopID, product, destIdx, res)
	}
	return res, nil
}

// SyncVendor pushes only the products of one vendor, and only after the vendor mapping check passes.
// Products that are not mapped yet are skipped. Other vendors are not written.
func (e *Engine) SyncVendor(ctx context.Context, connectionID, destShopID, vendor string) (res *ProductSyncResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		e.recordJob(connectionID, "sync_vendor", false, err, blockedOf(res), "", "")
	}()
	res, err = e.syncVendor(ctx, connectionID, destShopID, vendor)
	return res, err
}

func (e *Engine) syncVendor(ctx context.Context, connectionID, destShopID, vendor string) (*ProductSyncResult, error) {
	conn, owned, err := e.vendorOwnedProducts(ctx, connectionID, destShopID, vendor)
	if err != nil {
		return nil, err
	}
	if !conn.Enabled || !conn.ProductSyncEnabled {
		return &ProductSyncResult{Notes: "product sync disabled on connection"}, nil
	}
	attrs := enabledProductAttrs(conn)
	if len(attrs) == 0 {
		return &ProductSyncResult{Notes: "no attribute toggles enabled"}, nil
	}
	if err := e.Shopify.RequireUseCase(ctx, destShopID, UseCaseProductWrite); err != nil {
		return nil, err
	}
	res := &ProductSyncResult{Notes: "synced one vendor"}
	for _, product := range owned {
		e.pushProduct(ctx, conn, destShopID, product, attrs, res)
	}
	if res.Applied == 0 && res.Blocked == 0 {
		res.Notes = "map this vendor before syncing it"
	}
	return res, nil
}

func (e *Engine) vendorOwnedProducts(ctx context.Context, connectionID, destShopID, vendor string) (Connection, []ShopifyProduct, error) {
	conn, err := e.connectionForDest(connectionID, destShopID)
	if err != nil {
		return Connection{}, nil, err
	}
	products, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return Connection{}, nil, fmt.Errorf("list source products: %w", err)
	}
	check := evaluateVendorMapping(conn, destShopID, vendor, products)
	if !check.OK {
		return Connection{}, nil, fmt.Errorf("%s", check.Reason)
	}
	var owned []ShopifyProduct
	for _, product := range products {
		if sameVendor(product.Vendor, vendor) {
			owned = append(owned, product)
		}
	}
	return conn, owned, nil
}

func (e *Engine) loadOneProduct(ctx context.Context, connectionID, destShopID, sourceProductID string) (Connection, ShopifyProduct, error) {
	conn, err := e.connectionForDest(connectionID, destShopID)
	if err != nil {
		return Connection{}, ShopifyProduct{}, err
	}
	sourceProductID = strings.TrimSpace(sourceProductID)
	if sourceProductID == "" {
		return Connection{}, ShopifyProduct{}, fmt.Errorf("source product is required")
	}
	products, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return Connection{}, ShopifyProduct{}, fmt.Errorf("list source products: %w", err)
	}
	for _, product := range products {
		if strconv.FormatInt(product.ID, 10) == sourceProductID {
			return conn, product, nil
		}
	}
	return Connection{}, ShopifyProduct{}, fmt.Errorf("source product not found")
}

func (e *Engine) connectionForDest(connectionID, destShopID string) (Connection, error) {
	if e == nil || e.Store == nil || e.Shopify == nil {
		return Connection{}, fmt.Errorf("syncio is not configured")
	}
	conn, ok := e.Store.Get(strings.TrimSpace(connectionID))
	if !ok {
		return Connection{}, fmt.Errorf("connection not found")
	}
	destShopID = strings.TrimSpace(destShopID)
	if destShopID == "" {
		return Connection{}, fmt.Errorf("destination shop is required")
	}
	if !destinationAllowed(conn, destShopID) {
		return Connection{}, fmt.Errorf("destination shop is not on this connection")
	}
	if !conn.MatchBySKU && !conn.MatchByBarcode {
		return Connection{}, fmt.Errorf("match_by_sku or match_by_barcode must be on")
	}
	return conn, nil
}

func destinationAllowed(conn Connection, destShopID string) bool {
	for _, id := range conn.DestinationShopIDs {
		if govelShopID(id) == govelShopID(destShopID) {
			return true
		}
	}
	return false
}

func evaluateVendorMapping(conn Connection, destShopID, vendor string, products []ShopifyProduct) VendorMappingCheck {
	vendor = strings.TrimSpace(vendor)
	destShopID = strings.TrimSpace(destShopID)
	out := VendorMappingCheck{Vendor: vendor, DestinationShopID: destShopID}
	if vendor == "" {
		out.Reason = "vendor is required"
		return out
	}
	owner, ok := productOwner(conn, vendor)
	if !ok {
		out.Reason = "vendor is not assigned to a shop"
		return out
	}
	out.AssignedShopID = owner
	if govelShopID(owner) != govelShopID(destShopID) {
		if govelShopID(owner) == govelShopID(conn.SourceShopID) {
			out.Reason = "vendor is assigned to the source shop"
			return out
		}
		out.Reason = "vendor is assigned to another shop"
		return out
	}
	for _, product := range products {
		if sameVendor(product.Vendor, vendor) {
			out.ProductCount++
		}
	}
	if out.ProductCount == 0 {
		out.Reason = "no products use this vendor"
		return out
	}
	out.OK = true
	out.Reason = "vendor mapping check passed"
	return out
}

func sameVendor(a, b string) bool {
	return normalizeVendor(a) != "" && normalizeVendor(a) == normalizeVendor(b)
}

func enabledProductAttrs(conn Connection) []string {
	var attrs []string
	for _, name := range DefaultProductAttributes {
		if conn.AttributeToggles[name] {
			attrs = append(attrs, name)
		}
	}
	return attrs
}

func buildProductList(conn Connection, destShopID string, products []ShopifyProduct, mappings []ProductMapping) []ProductListRow {
	rows := make([]ProductListRow, 0, len(products))
	for _, product := range products {
		rows = append(rows, productRow(conn, destShopID, product, mappings))
	}
	slices.SortFunc(rows, func(a, b ProductListRow) int {
		if c := strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
			return c
		}
		return strings.Compare(a.SourceProductID, b.SourceProductID)
	})
	return rows
}

func productRow(conn Connection, destShopID string, product ShopifyProduct, mappings []ProductMapping) ProductListRow {
	row := ProductListRow{
		SourceProductID:   strconv.FormatInt(product.ID, 10),
		Title:             product.Title,
		Vendor:            product.Vendor,
		SKU:               productSKUList(product),
		DestinationShopID: destShopID,
		VariantCount:      len(product.Variants),
	}
	if !destinationOwnsProduct(conn, destShopID, product.Vendor) {
		row.SyncStatus = productStatusExcluded
		row.Mapping = "Stays on the source"
		return row
	}
	matchable := 0
	mapped := 0
	synced := 0
	var destIDs []string
	var matchKey string
	var last *time.Time
	for _, variant := range product.Variants {
		_, kind, raw, ok := variantIndexKey(variant.SKU, variant.Barcode, conn.MatchBySKU, conn.MatchByBarcode)
		if !ok {
			continue
		}
		matchable++
		link, found := findVariantMapping(mappings, row.SourceProductID, strconv.FormatInt(variant.ID, 10), kind, raw)
		if !found || strings.TrimSpace(link.DestProductID) == "" {
			continue
		}
		mapped++
		if matchKey == "" {
			matchKey = link.MatchKey
		}
		destIDs = appendUnique(destIDs, link.DestProductID)
		if link.LastSyncedAt != nil {
			synced++
			if last == nil || link.LastSyncedAt.After(*last) {
				t := link.LastSyncedAt.UTC()
				last = &t
			}
		}
	}
	row.MappedVariants = mapped
	row.MatchKey = matchKey
	row.LastSyncedAt = last
	if len(destIDs) == 1 {
		row.DestProductID = destIDs[0]
	}
	switch {
	case matchable == 0 || mapped == 0:
		row.SyncStatus = productStatusUnmapped
	case synced == matchable && mapped == matchable:
		row.SyncStatus = productStatusSynced
	default:
		row.SyncStatus = productStatusMapped
	}
	row.Mapping = formatProductMapping(row.SyncStatus, mapped, matchable, destIDs, matchKey)
	return row
}

func formatProductMapping(status string, mapped, matchable int, destIDs []string, matchKey string) string {
	switch status {
	case productStatusExcluded:
		return "Stays on the source"
	case productStatusUnmapped:
		if matchable == 0 {
			return "No SKU or barcode"
		}
		return "Not mapped"
	case productStatusSynced, productStatusMapped:
		dest := strings.Join(destIDs, ", ")
		if dest == "" {
			dest = "mapped"
		} else {
			dest = "Dest " + dest
		}
		if matchable > 1 {
			return fmt.Sprintf("%d of %d · %s", mapped, matchable, dest)
		}
		if matchKey != "" {
			return dest + " · " + matchKey
		}
		return dest
	default:
		return "Not mapped"
	}
}

func findVariantMapping(mappings []ProductMapping, productID, variantID, kind, raw string) (ProductMapping, bool) {
	for _, mapping := range mappings {
		if mapping.SourceVariantID != "" && mapping.SourceVariantID == variantID {
			return mapping, true
		}
	}
	for _, mapping := range mappings {
		if mapping.SourceProductID != productID || !strings.EqualFold(mapping.MatchKey, raw) {
			continue
		}
		if mapping.MatchKind != "" && mapping.MatchKind != kind {
			continue
		}
		return mapping, true
	}
	return ProductMapping{}, false
}

func productSKUList(product ShopifyProduct) string {
	var skus []string
	for _, variant := range product.Variants {
		sku := strings.TrimSpace(variant.SKU)
		if sku == "" {
			continue
		}
		skus = appendUnique(skus, sku)
	}
	return strings.Join(skus, ", ")
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func (e *Engine) linkProduct(conn Connection, destShopID string, product ShopifyProduct, destIdx variantIndex, res *ProductSyncResult) {
	productID := strconv.FormatInt(product.ID, 10)
	for _, variant := range product.Variants {
		key, kind, raw, ok := variantIndexKey(variant.SKU, variant.Barcode, conn.MatchBySKU, conn.MatchByBarcode)
		if !ok {
			res.Skipped++
			res.Actions = append(res.Actions, ProductSyncAction{
				MatchKey: strings.TrimSpace(variant.SKU), DestinationShopID: destShopID,
				Action: "skip", Reason: "no SKU or barcode",
			})
			continue
		}
		dest, found := destIdx.match[key]
		if !found {
			res.Skipped++
			res.Actions = append(res.Actions, ProductSyncAction{
				MatchKey: raw, DestinationShopID: destShopID,
				Action: "skip", Reason: "no destination match",
			})
			continue
		}
		_, err := e.Store.UpsertMapping(ProductMapping{
			ConnectionID:      conn.ID,
			DestinationShopID: destShopID,
			MatchKey:          raw,
			MatchKind:         kind,
			SourceProductID:   productID,
			SourceVariantID:   strconv.FormatInt(variant.ID, 10),
			DestProductID:     strconv.FormatInt(dest.ProductID, 10),
			DestVariantID:     strconv.FormatInt(dest.VariantID, 10),
		})
		if err != nil {
			res.Blocked++
			res.Actions = append(res.Actions, ProductSyncAction{
				MatchKey: raw, DestinationShopID: destShopID,
				Action: "blocked", Reason: err.Error(),
			})
			continue
		}
		res.Applied++
		res.Actions = append(res.Actions, ProductSyncAction{
			MatchKey: raw, DestinationShopID: destShopID, Action: "link",
		})
	}
}

func (e *Engine) pushProduct(ctx context.Context, conn Connection, destShopID string, product ShopifyProduct, attrs []string, res *ProductSyncResult) {
	productID := strconv.FormatInt(product.ID, 10)
	mappings := e.Store.ListMappings(conn.ID, destShopID)
	for _, variant := range product.Variants {
		_, kind, raw, ok := variantIndexKey(variant.SKU, variant.Barcode, conn.MatchBySKU, conn.MatchByBarcode)
		if !ok {
			continue
		}
		link, found := findVariantMapping(mappings, productID, strconv.FormatInt(variant.ID, 10), kind, raw)
		if !found || strings.TrimSpace(link.DestProductID) == "" {
			res.Skipped++
			res.Actions = append(res.Actions, ProductSyncAction{
				MatchKey: raw, DestinationShopID: destShopID,
				Action: "skip", Reason: "not mapped",
			})
			continue
		}
		images, metafields, variants := productMedia(product)
		ref := variantRef{
			ProductID: product.ID, VariantID: variant.ID,
			SKU: strings.TrimSpace(variant.SKU), Barcode: strings.TrimSpace(variant.Barcode),
			Title: product.Title, Price: variant.Price, Status: product.Status,
			Vendor: product.Vendor, Type: product.ProductType, Tags: product.Tags, BodyHTML: product.BodyHTML,
			Images: images, Metafields: metafields, Variants: variants,
		}
		payload := buildAttributePayload(ref, attrs)
		if _, ok := payload["tags"]; ok {
			payload["tags"] = importTags(conn, product.Vendor, product.Tags)
		}
		act := ProductSyncAction{
			MatchKey: raw, DestinationShopID: destShopID,
			Action: "update", Attributes: attrs,
		}
		res.Planned++
		if err := e.Shopify.UpdateProductAttributes(ctx, destShopID, link.DestProductID, link.DestVariantID, payload); err != nil {
			act.Action = "blocked"
			act.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, act)
			continue
		}
		now := time.Now().UTC()
		link.LastSyncedAt = &now
		if _, err := e.Store.UpsertMapping(link); err != nil {
			act.Reason = "updated but mapping timestamp failed: " + err.Error()
		}
		res.Applied++
		res.Actions = append(res.Actions, act)
	}
}

func blockedOf(res *ProductSyncResult) int32 {
	if res == nil {
		return 0
	}
	return res.Blocked
}
