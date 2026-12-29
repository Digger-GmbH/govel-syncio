package syncio

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Engine runs mapping and sync jobs against govel-shopify.
type Engine struct {
	Store   *Store
	Shopify *ShopifyClient
	// Now overrides the clock for order-forward delay and transfer windows. Nil uses time.Now.
	Now func() time.Time
	// SyncDisabled is set when there is no Postgres and the JSON store was not
	// explicitly enabled. Job entry points return this error and do not call Shopify.
	SyncDisabled string
}

func (e *Engine) now() time.Time {
	if e != nil && e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

type variantRef struct {
	ProductID    int64
	VariantID    int64
	SKU          string
	Barcode      string
	Qty          int32
	Title        string
	Price        string
	Status       string
	Vendor       string
	Type         string
	Tags         string
	BodyHTML     string
	Option1      string
	Option2      string
	Option3      string
	UpdatedAt    time.Time
	HasUpdatedAt bool
	Images       []map[string]any
	Metafields   []map[string]any
	Variants     []map[string]any
}

// variantIndexKey is the one key a variant contributes under the connection flags.
// SKU only: sku:<sku>. Barcode only: barcode:<barcode>. Both: both:<sku>\x1f<barcode>,
// which matches only when SKU and barcode are both present and equal. Both off indexes nothing.
func variantIndexKey(sku, barcode string, matchSKU, matchBarcode bool) (key, kind, raw string, ok bool) {
	sku = strings.ToLower(strings.TrimSpace(sku))
	barcode = strings.ToLower(strings.TrimSpace(barcode))
	switch {
	case matchSKU && matchBarcode:
		if sku == "" || barcode == "" {
			return "", "", "", false
		}
		return "both:" + sku + "\x1f" + barcode, "both", sku + "\x1f" + barcode, true
	case matchSKU:
		if sku == "" {
			return "", "", "", false
		}
		return "sku:" + sku, "sku", sku, true
	case matchBarcode:
		if barcode == "" {
			return "", "", "", false
		}
		return "barcode:" + barcode, "barcode", barcode, true
	default:
		return "", "", "", false
	}
}

func splitIndexKey(key string) (kind, raw string) {
	switch {
	case strings.HasPrefix(key, "both:"):
		return "both", strings.TrimPrefix(key, "both:")
	case strings.HasPrefix(key, "barcode:"):
		return "barcode", strings.TrimPrefix(key, "barcode:")
	default:
		return "sku", strings.TrimPrefix(key, "sku:")
	}
}

func matchRuleNotes(matchSKU, matchBarcode bool) string {
	switch {
	case matchSKU && matchBarcode:
		return "matched when SKU and barcode both match; paged"
	case matchSKU:
		return "matched by SKU; paged"
	case matchBarcode:
		return "matched by barcode; paged"
	default:
		return "match_by_sku or match_by_barcode must be on"
	}
}

// variantIndex.match holds one key per variant under the connection flags.
// byID holds every variant so a saved manual link still resolves when that variant
// is not a match key (both flags on, and the variant is missing SKU or barcode).
type variantIndex struct {
	match map[string]variantRef
	byID  map[int64]variantRef
}

func indexVariants(products []ShopifyProduct, matchSKU, matchBarcode bool) variantIndex {
	out := variantIndex{match: map[string]variantRef{}, byID: map[int64]variantRef{}}
	for _, p := range products {
		images, metafields, variants := productMedia(p)
		for _, v := range p.Variants {
			updated, hasUpdated := v.updatedAt()
			ref := variantRef{
				ProductID:    p.ID,
				VariantID:    v.ID,
				SKU:          strings.TrimSpace(v.SKU),
				Barcode:      strings.TrimSpace(v.Barcode),
				Qty:          v.InventoryQuantity,
				Title:        p.Title,
				Price:        v.Price,
				Status:       p.Status,
				Vendor:       p.Vendor,
				Type:         p.ProductType,
				Tags:         p.Tags,
				BodyHTML:     p.BodyHTML,
				Option1:      v.Option1,
				Option2:      v.Option2,
				Option3:      v.Option3,
				UpdatedAt:    updated,
				HasUpdatedAt: hasUpdated,
				Images:       images,
				Metafields:   metafields,
				Variants:     variants,
			}
			out.byID[ref.VariantID] = ref
			key, _, _, ok := variantIndexKey(ref.SKU, ref.Barcode, matchSKU, matchBarcode)
			if !ok {
				continue
			}
			out.match[key] = ref
		}
	}
	return out
}

func productMedia(p ShopifyProduct) (images, metafields, variants []map[string]any) {
	for _, im := range p.allImages() {
		if im.src() == "" {
			continue
		}
		images = append(images, map[string]any{"src": im.src(), "alt": im.alt()})
	}
	for _, mf := range p.allMetafields() {
		if mf.key() == "" {
			continue
		}
		row := map[string]any{"namespace": mf.namespace(), "key": mf.key(), "value": mf.value()}
		if mf.typ() != "" {
			row["type"] = mf.typ()
		}
		metafields = append(metafields, row)
	}
	for _, v := range p.Variants {
		row := map[string]any{
			"title": v.Title, "sku": strings.TrimSpace(v.SKU), "price": v.Price, "barcode": strings.TrimSpace(v.Barcode),
		}
		if v.Option1 != "" {
			row["option1"] = v.Option1
		}
		if v.Option2 != "" {
			row["option2"] = v.Option2
		}
		if v.Option3 != "" {
			row["option3"] = v.Option3
		}
		variants = append(variants, row)
	}
	return images, metafields, variants
}

type MapResult struct {
	Linked          int32
	UnmatchedSource int32
	UnmatchedDest   int32
	Mappings        []ProductMapping
	Notes           string
}

func (e *Engine) MapProductsBySku(ctx context.Context, connectionID, destShopID string, dryRun bool) (res *MapResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		e.recordJob(connectionID, "map_products", dryRun, err, 0, "", "")
	}()
	res, err = e.mapProductsBySku(ctx, connectionID, destShopID, dryRun)
	return res, err
}

func (e *Engine) mapProductsBySku(ctx context.Context, connectionID, destShopID string, dryRun bool) (*MapResult, error) {
	conn, ok := e.Store.Get(connectionID)
	if !ok {
		return nil, fmt.Errorf("connection not found")
	}
	dests := conn.DestinationShopIDs
	if destShopID != "" {
		dests = []string{destShopID}
	}
	srcProducts, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return nil, fmt.Errorf("list source products: %w", err)
	}
	if !conn.MatchBySKU && !conn.MatchByBarcode {
		return nil, fmt.Errorf("match_by_sku or match_by_barcode must be on")
	}
	srcIdx := indexVariants(srcProducts, conn.MatchBySKU, conn.MatchByBarcode)

	res := &MapResult{Notes: matchRuleNotes(conn.MatchBySKU, conn.MatchByBarcode)}

	for _, destID := range dests {
		destProducts, err := e.Shopify.ListAllProducts(ctx, destID)
		if err != nil {
			return nil, fmt.Errorf("list dest products %s: %w", destID, err)
		}
		destIdx := indexVariants(destProducts, conn.MatchBySKU, conn.MatchByBarcode)
		matchedDest := map[string]bool{}
		seenSource := map[string]bool{}

		for key, src := range srcIdx.match {
			if !destinationOwnsProduct(conn, destID, src.Vendor) {
				continue
			}
			kind, raw := splitIndexKey(key)
			dest, ok := destIdx.match[key]
			if !ok {
				continue
			}
			seenSource[key] = true
			matchedDest[key] = true
			m := ProductMapping{
				ConnectionID:      conn.ID,
				DestinationShopID: destID,
				MatchKey:          raw,
				MatchKind:         kind,
				SourceProductID:   strconv.FormatInt(src.ProductID, 10),
				SourceVariantID:   strconv.FormatInt(src.VariantID, 10),
				DestProductID:     strconv.FormatInt(dest.ProductID, 10),
				DestVariantID:     strconv.FormatInt(dest.VariantID, 10),
			}
			if !dryRun {
				saved, err := e.Store.UpsertMapping(m)
				if err != nil {
					return nil, err
				}
				m = saved
			}
			res.Mappings = append(res.Mappings, m)
			res.Linked++
		}

		for key := range srcIdx.match {
			if !seenSource[key] {
				res.UnmatchedSource++
			}
		}
		for key := range destIdx.match {
			if !matchedDest[key] {
				res.UnmatchedDest++
			}
		}
	}
	return res, nil
}

type InventoryDelta struct {
	MatchKey          string `json:"match_key"`
	DestinationShopID string `json:"destination_shop_id"`
	SourceVariantID   string `json:"source_variant_id"`
	DestVariantID     string `json:"dest_variant_id"`
	SourceQty         int32  `json:"source_qty"`
	DestQty           int32  `json:"dest_qty"`
	PlannedDestQty    int32  `json:"planned_dest_qty"`
	Side              string `json:"side,omitempty"` // dest | source
	Action            string `json:"action"`
	Reason            string `json:"reason,omitempty"`
}

type InventoryResult struct {
	Planned           int32            `json:"planned"`
	Applied           int32            `json:"applied"`
	Skipped           int32            `json:"skipped"`
	Blocked           int32            `json:"blocked"`
	UnappliedMismatch int32            `json:"unapplied_mismatch,omitempty"`
	LevelsSource      string           `json:"levels_source,omitempty"`
	Deltas            []InventoryDelta `json:"deltas,omitempty"`
	Notes             string           `json:"notes"`
	Cursor            string           `json:"cursor,omitempty"`
}

func (e *Engine) SyncInventory(ctx context.Context, connectionID string, dryRun bool) (res *InventoryResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		cursor := ""
		blocked := int32(0)
		if res != nil {
			cursor = res.Cursor
			blocked = res.Blocked
		}
		e.recordJob(connectionID, "inventory", dryRun, err, blocked, cursor, "")
		e.logInventoryJob(connectionID, dryRun, err, res)
	}()
	res, err = e.syncInventory(ctx, connectionID, dryRun)
	return res, err
}

type ProductSyncAction struct {
	MatchKey          string   `json:"match_key"`
	DestinationShopID string   `json:"destination_shop_id"`
	Action            string   `json:"action"`
	Attributes        []string `json:"attributes,omitempty"`
	Reason            string   `json:"reason,omitempty"`
}

type ProductSyncResult struct {
	Planned int32               `json:"planned"`
	Applied int32               `json:"applied"`
	Skipped int32               `json:"skipped"`
	Blocked int32               `json:"blocked"`
	Actions []ProductSyncAction `json:"actions,omitempty"`
	Notes   string              `json:"notes"`
}

func buildAttributePayload(src variantRef, enabledAttrs []string) map[string]any {
	attrs := map[string]any{}
	for _, a := range enabledAttrs {
		switch a {
		case "title":
			attrs["title"] = src.Title
		case "description":
			attrs["body_html"] = src.BodyHTML
		case "price":
			attrs["price"] = src.Price
		case "tags":
			attrs["tags"] = src.Tags
		case "status":
			attrs["status"] = src.Status
		case "vendor":
			attrs["vendor"] = src.Vendor
		case "product_type":
			attrs["product_type"] = src.Type
		case "images":
			if len(src.Images) > 0 {
				attrs["images"] = src.Images
			}
		case "variants":
			if len(src.Variants) > 0 {
				attrs["variants"] = src.Variants
			}
		case "metafields":
			if len(src.Metafields) > 0 {
				attrs["metafields"] = src.Metafields
			}
		}
	}
	return attrs
}

func (e *Engine) SyncProducts(ctx context.Context, connectionID string, dryRun bool) (res *ProductSyncResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		blocked := int32(0)
		if res != nil {
			blocked = res.Blocked
		}
		e.recordJob(connectionID, "products", dryRun, err, blocked, "", "")
	}()
	res, err = e.syncProducts(ctx, connectionID, dryRun)
	return res, err
}

func (e *Engine) syncProducts(ctx context.Context, connectionID string, dryRun bool) (*ProductSyncResult, error) {
	conn, ok := e.Store.Get(connectionID)
	if !ok {
		return nil, fmt.Errorf("connection not found")
	}
	if !conn.Enabled || !conn.ProductSyncEnabled {
		return &ProductSyncResult{Notes: "product sync disabled on connection"}, nil
	}
	var enabledAttrs []string
	for _, a := range DefaultProductAttributes {
		if conn.AttributeToggles[a] {
			enabledAttrs = append(enabledAttrs, a)
		}
	}
	if len(enabledAttrs) == 0 && !conn.CreateMissingProducts {
		return &ProductSyncResult{Notes: "no attribute toggles enabled"}, nil
	}

	srcProducts, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return nil, err
	}
	if !conn.MatchBySKU && !conn.MatchByBarcode {
		return nil, fmt.Errorf("match_by_sku or match_by_barcode must be on")
	}
	srcIdx := indexVariants(srcProducts, conn.MatchBySKU, conn.MatchByBarcode)
	res := &ProductSyncResult{
		Notes: "updates via PATCH /api/products/{id}; create-missing via POST /api/products (catalog.product_write; dest granted_scopes need write_products+read_products)",
	}

	for _, destID := range conn.DestinationShopIDs {
		if !dryRun {
			if err := e.Shopify.RequireUseCase(ctx, destID, UseCaseProductWrite); err != nil {
				res.Blocked++
				res.Actions = append(res.Actions, ProductSyncAction{
					DestinationShopID: destID,
					Action:            "blocked",
					Reason:            err.Error(),
				})
				continue
			}
		}

		destProducts, err := e.Shopify.ListAllProducts(ctx, destID)
		if err != nil {
			return nil, fmt.Errorf("list dest products: %w", err)
		}
		destIdx := indexVariants(destProducts, conn.MatchBySKU, conn.MatchByBarcode)

		mappings := e.Store.ListMappings(conn.ID, destID)
		if len(mappings) == 0 {
			mr, err := e.MapProductsBySku(ctx, conn.ID, destID, dryRun)
			if err != nil {
				return nil, err
			}
			mappings = mr.Mappings
		}

		mappedKeys := map[string]bool{}
		for _, m := range mappings {
			sk := m.MatchKind + ":" + strings.ToLower(m.MatchKey)
			mappedKeys[sk] = true
			src, ok := lookupMappedRef(srcIdx, m.MatchKind, m.MatchKey, m.SourceVariantID)
			if !ok {
				res.Skipped++
				res.Actions = append(res.Actions, ProductSyncAction{
					MatchKey: m.MatchKey, DestinationShopID: destID,
					Action: "skip", Reason: "source variant missing",
				})
				continue
			}
			if !destinationOwnsProduct(conn, destID, src.Vendor) {
				res.Skipped++
				res.Actions = append(res.Actions, ProductSyncAction{
					MatchKey: m.MatchKey, DestinationShopID: destID,
					Action: "skip", Reason: "vendor not assigned to this shop",
				})
				continue
			}
			for key, ref := range srcIdx.match {
				if ref.VariantID == src.VariantID {
					mappedKeys[key] = true
				}
			}
			if len(enabledAttrs) == 0 {
				continue
			}
			attrs := buildAttributePayload(src, enabledAttrs)
			if _, ok := attrs["tags"]; ok {
				attrs["tags"] = importTags(conn, src.Vendor, src.Tags)
			}
			act := ProductSyncAction{
				MatchKey: m.MatchKey, DestinationShopID: destID,
				Action: "update", Attributes: enabledAttrs,
			}
			res.Planned++
			if dryRun {
				act.Reason = "dry_run"
				res.Actions = append(res.Actions, act)
				continue
			}
			if err := e.Shopify.UpdateProductAttributes(ctx, destID, m.DestProductID, m.DestVariantID, attrs); err != nil {
				act.Action = "blocked"
				act.Reason = err.Error()
				res.Blocked++
				res.Actions = append(res.Actions, act)
				continue
			}
			now := time.Now().UTC()
			m.LastSyncedAt = &now
			if _, err := e.Store.UpsertMapping(m); err != nil {
				act.Reason = "updated but mapping timestamp failed: " + err.Error()
			}
			res.Applied++
			res.Actions = append(res.Actions, act)
		}

		if !conn.CreateMissingProducts {
			continue
		}

		seenCreate := map[string]bool{}
		for key, src := range srcIdx.match {
			if mappedKeys[key] {
				continue
			}
			if !destinationOwnsProduct(conn, destID, src.Vendor) {
				res.Skipped++
				_, raw := splitIndexKey(key)
				res.Actions = append(res.Actions, ProductSyncAction{
					MatchKey: raw, DestinationShopID: destID,
					Action: "skip", Reason: "vendor not assigned to this shop",
				})
				continue
			}
			kind, raw := splitIndexKey(key)
			if dest, exists := destIdx.match[key]; exists {
				// Product already exists (previous create whose mapping row was lost). Link it.
				act := ProductSyncAction{
					MatchKey: raw, DestinationShopID: destID, Action: "link",
				}
				if dryRun {
					act.Reason = "dry_run"
					res.Actions = append(res.Actions, act)
					continue
				}
				if _, err := e.Store.UpsertMapping(ProductMapping{
					ConnectionID: conn.ID, DestinationShopID: destID,
					MatchKey: raw, MatchKind: kind,
					SourceProductID: strconv.FormatInt(src.ProductID, 10),
					SourceVariantID: strconv.FormatInt(src.VariantID, 10),
					DestProductID:   strconv.FormatInt(dest.ProductID, 10),
					DestVariantID:   strconv.FormatInt(dest.VariantID, 10),
				}); err != nil {
					act.Action = "blocked"
					act.Reason = err.Error()
					res.Blocked++
				} else {
					res.Applied++
					mappedKeys[key] = true
				}
				res.Actions = append(res.Actions, act)
				continue
			}
			dedupe := kind + ":" + raw + ":" + strconv.FormatInt(src.VariantID, 10)
			if seenCreate[dedupe] {
				continue
			}
			seenCreate[dedupe] = true

			status := src.Status
			if status == "" {
				status = "draft"
			}
			act := ProductSyncAction{
				MatchKey: raw, DestinationShopID: destID,
				Action: "create", Attributes: enabledAttrs,
			}
			res.Planned++
			if dryRun {
				act.Reason = "dry_run"
				res.Actions = append(res.Actions, act)
				continue
			}
			imported := src
			imported.Tags = importTags(conn, src.Vendor, src.Tags)
			created, err := e.Shopify.CreateProduct(ctx, destID, createInputFromRef(imported, status, conn.AttributeToggles))
			if err != nil {
				act.Action = "blocked"
				act.Reason = err.Error()
				res.Blocked++
				res.Actions = append(res.Actions, act)
				continue
			}
			destProductID := strconv.FormatInt(created.ID, 10)
			destVariantID := ""
			if len(created.Variants) > 0 {
				destVariantID = strconv.FormatInt(created.Variants[0].ID, 10)
			}
			if _, err := e.Store.UpsertMapping(ProductMapping{
				ConnectionID:      conn.ID,
				DestinationShopID: destID,
				MatchKey:          raw,
				MatchKind:         kind,
				SourceProductID:   strconv.FormatInt(src.ProductID, 10),
				SourceVariantID:   strconv.FormatInt(src.VariantID, 10),
				DestProductID:     destProductID,
				DestVariantID:     destVariantID,
			}); err != nil {
				act.Action = "blocked"
				act.Reason = "created but mapping failed: " + err.Error() + "; retry links the existing SKU"
				res.Blocked++
				res.Actions = append(res.Actions, act)
				continue
			}
			res.Applied++
			res.Actions = append(res.Actions, act)
		}
	}
	return res, nil
}
