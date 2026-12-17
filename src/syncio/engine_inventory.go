package syncio

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type invPair struct {
	key        string
	kind       string
	src        variantRef
	dest       variantRef
	srcVarID   string
	dstVarID   string
	mapping    ProductMapping
	hasMapping bool
}

func firstLocationLink(conn Connection, destID string) (LocationLink, bool) {
	for _, l := range conn.LocationLinks {
		if l.DestinationShopID != destID {
			continue
		}
		if strings.TrimSpace(l.SourceLocationID) == "" || strings.TrimSpace(l.DestLocationID) == "" {
			continue
		}
		return l, true
	}
	return LocationLink{}, false
}

func parseLocationID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid location id %q", raw)
	}
	return id, nil
}

func qtyFor(levels map[int64]inventoryLevel, ref variantRef) (int32, time.Time, bool) {
	if lv, ok := levels[ref.VariantID]; ok {
		if lv.KnownAt {
			return lv.Available, lv.UpdatedAt, true
		}
		return lv.Available, ref.UpdatedAt, ref.HasUpdatedAt
	}
	return ref.Qty, ref.UpdatedAt, ref.HasUpdatedAt
}

func (e *Engine) syncInventory(ctx context.Context, connectionID string, dryRun bool) (*InventoryResult, error) {
	conn, ok := e.Store.Get(connectionID)
	if !ok {
		return nil, fmt.Errorf("connection not found")
	}
	if !conn.Enabled || !conn.InventorySyncEnabled {
		return &InventoryResult{Notes: "inventory sync disabled on connection"}, nil
	}
	srcProducts, err := e.Shopify.ListAllProducts(ctx, conn.SourceShopID)
	if err != nil {
		return nil, fmt.Errorf("list source products: %w", err)
	}
	if !conn.MatchBySKU && !conn.MatchByBarcode {
		return nil, fmt.Errorf("match_by_sku or match_by_barcode must be on")
	}
	srcIdx := indexVariants(srcProducts, conn.MatchBySKU, conn.MatchByBarcode)
	policy := normalizeConflictPolicy(conn.ConflictPolicy)
	res := &InventoryResult{
		Notes: "conflict_policy=" + policy + "; every set includes the mapped location_id",
	}
	checked := map[string]error{}
	ensure := func(shop string) error {
		if dryRun {
			return nil
		}
		if err, seen := checked[shop]; seen {
			return err
		}
		err := e.Shopify.RequireUseCase(ctx, shop, UseCaseInventoryWrite)
		checked[shop] = err
		return err
	}

	for _, destID := range conn.DestinationShopIDs {
		link, ok := firstLocationLink(conn, destID)
		if !ok {
			res.Blocked++
			res.Deltas = append(res.Deltas, InventoryDelta{
				DestinationShopID: destID,
				Action:            "blocked",
				Reason:            "no source→destination location map; refusing to write the primary location",
			})
			continue
		}
		destProducts, err := e.Shopify.ListAllProducts(ctx, destID)
		if err != nil {
			return res, fmt.Errorf("list dest products: %w", err)
		}
		destIdx := indexVariants(destProducts, conn.MatchBySKU, conn.MatchByBarcode)
		srcLevels, destLevels := e.levelsOrVariant(ctx, res, conn.SourceShopID, link.SourceLocationID, destID, link.DestLocationID)

		pairs := e.inventoryPairs(conn, destID, srcIdx, destIdx)
		now := time.Now().UTC()
		var remembered []ProductMapping
		for _, p := range pairs {
			srcQty, srcAt, srcKnown := qtyFor(srcLevels, p.src)
			destQty, destAt, destKnown := qtyFor(destLevels, p.dest)
			if p.hasMapping {
				if !srcKnown {
					srcAt, srcKnown = observeChange(srcQty, p.mapping.LastSourceQty, p.mapping.SourceObservedAt, time.Time{}, false, now)
				}
				if !destKnown {
					destAt, destKnown = observeChange(destQty, p.mapping.LastDestQty, p.mapping.DestObservedAt, time.Time{}, false, now)
				}
			}
			plan := planInventoryWrite(conn.InventoryDirection, policy, srcQty, destQty, srcAt, destAt, srcKnown, destKnown)
			d := InventoryDelta{
				MatchKey: p.key, DestinationShopID: destID,
				SourceVariantID: p.srcVarID, DestVariantID: p.dstVarID,
				SourceQty: srcQty, DestQty: destQty, PlannedDestQty: destQty,
			}
			if plan.Skip {
				res.Skipped++
				d.Action = "skip"
				d.Reason = plan.Reason
				res.Deltas = append(res.Deltas, d)
				if !dryRun {
					remembered = append(remembered, rememberedQty(conn, destID, p, srcQty, destQty, srcAt, destAt, srcKnown, destKnown, now))
				}
				continue
			}

			shop := destID
			variant := p.dstVarID
			loc := link.DestLocationID
			if plan.Side == "source" {
				shop = conn.SourceShopID
				variant = p.srcVarID
				loc = link.SourceLocationID
			}
			locID, locErr := parseLocationID(loc)
			if locErr != nil {
				res.Blocked++
				d.Action = "blocked"
				d.Reason = locErr.Error()
				res.Deltas = append(res.Deltas, d)
				continue
			}
			if err := ensure(shop); err != nil {
				res.Blocked++
				d.Action = "blocked"
				d.Side = plan.Side
				d.Reason = err.Error()
				res.Deltas = append(res.Deltas, d)
				continue
			}
			d.Action = "set"
			d.Side = plan.Side
			d.PlannedDestQty = plan.Qty
			d.Reason = plan.Reason
			res.Planned++
			if dryRun {
				d.Reason += "; dry_run"
				res.Deltas = append(res.Deltas, d)
				continue
			}
			if err := e.Shopify.SetInventoryQuantity(ctx, shop, variant, plan.Qty, locID); err != nil {
				res.Blocked++
				d.Action = "blocked"
				d.Reason = err.Error()
				res.Deltas = append(res.Deltas, d)
				continue
			}
			res.Applied++
			res.Deltas = append(res.Deltas, d)
			newSrc, newDest := srcQty, destQty
			newSrcAt, newDestAt := srcAt, destAt
			newSrcKnown, newDestKnown := srcKnown, destKnown
			if plan.Side == "dest" {
				newDest = plan.Qty
				newDestAt = now
				newDestKnown = true
			} else {
				newSrc = plan.Qty
				newSrcAt = now
				newSrcKnown = true
			}
			remembered = append(remembered, rememberedQty(conn, destID, p, newSrc, newDest, newSrcAt, newDestAt, newSrcKnown, newDestKnown, now))
		}
		if len(remembered) > 0 {
			if _, err := e.Store.UpsertMappings(remembered); err != nil {
				return res, fmt.Errorf("save inventory mappings: %w", err)
			}
		}
	}
	return res, nil
}

func (e *Engine) levelsOrVariant(ctx context.Context, res *InventoryResult, sourceShop, sourceLoc, destShop, destLoc string) (map[int64]inventoryLevel, map[int64]inventoryLevel) {
	load := func(shop, loc, label string) map[int64]inventoryLevel {
		levels, err := e.Shopify.ListInventoryLevels(ctx, shop, loc)
		if err == nil {
			return levels
		}
		var hs *HTTPStatusError
		if errors.As(err, &hs) && (hs.Status == 404 || hs.Status == 400 || hs.Status == 405 || hs.Status == 501) {
			return nil
		}
		if !strings.Contains(res.Notes, label+" inventory levels unavailable") {
			res.Notes += " " + label + " inventory levels unavailable; using variant quantity at the mapped location."
		}
		return nil
	}
	return load(sourceShop, sourceLoc, "source"), load(destShop, destLoc, "destination")
}

func findRefByVariant(idx variantIndex, variantID string) (variantRef, bool) {
	if variantID == "" {
		return variantRef{}, false
	}
	id, err := strconv.ParseInt(variantID, 10, 64)
	if err != nil {
		return variantRef{}, false
	}
	ref, ok := idx.byID[id]
	return ref, ok
}

// lookupMappedRef finds a saved link by its match key, then by variant id.
// Manual links are not match keys, so the variant id keeps them working.
func lookupMappedRef(idx variantIndex, kind, key, variantID string) (variantRef, bool) {
	if kind != "" && key != "" {
		if ref, ok := idx.match[kind+":"+strings.ToLower(key)]; ok {
			return ref, true
		}
	}
	return findRefByVariant(idx, variantID)
}

func (e *Engine) inventoryPairs(conn Connection, destID string, srcIdx, destIdx variantIndex) []invPair {
	mappings := e.Store.ListMappings(conn.ID, destID)
	if len(mappings) > 0 {
		var pairs []invPair
		for _, m := range mappings {
			src, sok := lookupMappedRef(srcIdx, m.MatchKind, m.MatchKey, m.SourceVariantID)
			dest, dok := lookupMappedRef(destIdx, m.MatchKind, m.MatchKey, m.DestVariantID)
			if !sok || !dok {
				continue
			}
			if !destinationOwnsProduct(conn, destID, src.Vendor) {
				continue
			}
			srcVar := m.SourceVariantID
			if srcVar == "" {
				srcVar = strconv.FormatInt(src.VariantID, 10)
			}
			dstVar := m.DestVariantID
			if dstVar == "" {
				dstVar = strconv.FormatInt(dest.VariantID, 10)
			}
			pairs = append(pairs, invPair{
				key: m.MatchKey, kind: m.MatchKind, src: src, dest: dest,
				srcVarID: srcVar, dstVarID: dstVar, mapping: m, hasMapping: true,
			})
		}
		return pairs
	}
	var pairs []invPair
	for key, src := range srcIdx.match {
		if !destinationOwnsProduct(conn, destID, src.Vendor) {
			continue
		}
		dest, ok := destIdx.match[key]
		if !ok {
			continue
		}
		kind, raw := splitIndexKey(key)
		pairs = append(pairs, invPair{
			key: raw, kind: kind, src: src, dest: dest,
			srcVarID: strconv.FormatInt(src.VariantID, 10),
			dstVarID: strconv.FormatInt(dest.VariantID, 10),
		})
	}
	return pairs
}

func rememberedQty(conn Connection, destID string, p invPair, srcQty, destQty int32, srcAt, destAt time.Time, srcKnown, destKnown bool, now time.Time) ProductMapping {
	m := p.mapping
	if !p.hasMapping {
		m = ProductMapping{
			ConnectionID: conn.ID, DestinationShopID: destID,
			MatchKey: p.key, MatchKind: p.kind,
			SourceProductID: strconv.FormatInt(p.src.ProductID, 10),
			SourceVariantID: p.srcVarID,
			DestProductID:   strconv.FormatInt(p.dest.ProductID, 10),
			DestVariantID:   p.dstVarID,
		}
	}
	m.LastSourceQty = &srcQty
	m.LastDestQty = &destQty
	if srcKnown {
		t := srcAt.UTC()
		m.SourceObservedAt = &t
	} else {
		t := now.UTC()
		m.SourceObservedAt = &t
	}
	if destKnown {
		t := destAt.UTC()
		m.DestObservedAt = &t
	} else {
		t := now.UTC()
		m.DestObservedAt = &t
	}
	synced := now.UTC()
	m.LastSyncedAt = &synced
	return m
}

func createInputFromRef(src variantRef, status string, toggles map[string]bool) CreateProductInput {
	in := CreateProductInput{
		Title: src.Title, BodyHTML: src.BodyHTML, Vendor: src.Vendor,
		ProductType: src.Type, Tags: src.Tags, Status: status,
		Variants: []CreateVariantInput{{
			Title: src.Title, SKU: src.SKU, Price: src.Price, Barcode: src.Barcode,
			Option1: src.Option1, Option2: src.Option2, Option3: src.Option3,
		}},
	}
	if toggles["variants"] && len(src.Variants) > 0 {
		in.Variants = nil
		for _, v := range src.Variants {
			in.Variants = append(in.Variants, CreateVariantInput{
				Title:   strMap(v, "title"),
				SKU:     strMap(v, "sku"),
				Price:   strMap(v, "price"),
				Barcode: strMap(v, "barcode"),
				Option1: strMap(v, "option1"),
				Option2: strMap(v, "option2"),
				Option3: strMap(v, "option3"),
			})
		}
	}
	if toggles["images"] {
		in.Images = src.Images
	}
	if toggles["metafields"] {
		in.Metafields = src.Metafields
	}
	return in
}

func strMap(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if ok {
		return s
	}
	return fmt.Sprint(v)
}
