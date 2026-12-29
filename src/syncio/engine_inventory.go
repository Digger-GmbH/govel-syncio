package syncio

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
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

func qtyFor(levels map[int64]inventoryLevel, ref variantRef) (qty int32, at time.Time, known bool, present bool) {
	lv, ok := levels[ref.VariantID]
	if !ok {
		return 0, time.Time{}, false, false
	}
	if lv.KnownAt {
		return lv.Available, lv.UpdatedAt, true, true
	}
	return lv.Available, ref.UpdatedAt, ref.HasUpdatedAt, true
}

func clampAvailable(qty int32) int32 {
	if qty < 0 {
		return 0
	}
	return qty
}

func levelsSourceLabel(locationOK, variantUsed bool) string {
	switch {
	case locationOK && variantUsed:
		return "location+variant"
	case locationOK:
		return "location"
	case variantUsed:
		return "variant"
	default:
		return "unavailable"
	}
}

func mergeLevelsSource(current, next string) string {
	if current == "" {
		return next
	}
	if current == next {
		return current
	}
	if current == "unavailable" {
		return next
	}
	if next == "unavailable" {
		return current
	}
	return "location+variant"
}

const inventoryVariantChunk = 50
const inventoryVariantWorkers = 2

func mappedVariantIDs(pairs []invPair, source bool) []int64 {
	ids := make([]int64, 0, len(pairs))
	for _, p := range pairs {
		if source {
			ids = append(ids, p.src.VariantID)
			continue
		}
		ids = append(ids, p.dest.VariantID)
	}
	return ids
}

// fillMappedInventoryLevels reads mapped variants that the location list omitted
// or stored as available <= 0. A cached 0 must not hide a later restock.
func (e *Engine) fillMappedInventoryLevels(ctx context.Context, shopID, locationID string, levels map[int64]inventoryLevel, ids []int64) (bool, error) {
	if e == nil || e.Shopify == nil || levels == nil {
		return false, nil
	}
	seen := map[int64]struct{}{}
	var need []int64
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		lv, ok := levels[id]
		if ok && lv.Available > 0 {
			continue
		}
		need = append(need, id)
	}
	if len(need) == 0 {
		return false, nil
	}
	var chunks [][]int64
	for i := 0; i < len(need); i += inventoryVariantChunk {
		end := i + inventoryVariantChunk
		if end > len(need) {
			end = len(need)
		}
		chunks = append(chunks, need[i:end])
	}
	workers := inventoryVariantWorkers
	if workers > len(chunks) {
		workers = len(chunks)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan []int64)
	errCh := make(chan error, 1)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for chunk := range jobs {
				extra, err := e.Shopify.ListVariantInventoryLevels(ctx, shopID, locationID, chunk)
				if err != nil {
					select {
					case errCh <- err:
						cancel()
					default:
					}
					return
				}
				mu.Lock()
				for id, lv := range extra {
					levels[id] = lv
				}
				mu.Unlock()
			}
		}()
	}
	for _, chunk := range chunks {
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			select {
			case err := <-errCh:
				return true, err
			default:
				return true, ctx.Err()
			}
		case jobs <- chunk:
		}
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errCh:
		return true, err
	default:
		return true, nil
	}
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
		srcLevels, destLevels, srcLocOK, destLocOK, levelErr := e.levelsOrVariant(ctx, res, conn.SourceShopID, link.SourceLocationID, destID, link.DestLocationID)
		if levelErr != nil {
			return res, fmt.Errorf("read location inventory: %w", levelErr)
		}

		pairs := e.inventoryPairs(conn, destID, srcIdx, destIdx)
		srcFilled, srcFillErr := e.fillMappedInventoryLevels(ctx, conn.SourceShopID, link.SourceLocationID, srcLevels, mappedVariantIDs(pairs, true))
		if srcFillErr != nil {
			return res, fmt.Errorf("read source variant inventory: %w", srcFillErr)
		}
		destFilled, destFillErr := e.fillMappedInventoryLevels(ctx, destID, link.DestLocationID, destLevels, mappedVariantIDs(pairs, false))
		if destFillErr != nil {
			return res, fmt.Errorf("read destination variant inventory: %w", destFillErr)
		}
		res.LevelsSource = mergeLevelsSource(res.LevelsSource, levelsSourceLabel(srcLocOK, srcFilled))
		res.LevelsSource = mergeLevelsSource(res.LevelsSource, levelsSourceLabel(destLocOK, destFilled))
		now := time.Now().UTC()
		var remembered []ProductMapping
		for _, p := range pairs {
			srcQty, srcAt, srcKnown, srcPresent := qtyFor(srcLevels, p.src)
			destQty, destAt, destKnown, destPresent := qtyFor(destLevels, p.dest)
			if !srcPresent || !destPresent {
				res.Blocked++
				res.Deltas = append(res.Deltas, InventoryDelta{
					MatchKey: p.key, DestinationShopID: destID,
					SourceVariantID: p.srcVarID, DestVariantID: p.dstVarID,
					Action: "blocked",
					Reason: "warehouse quantity unknown at the mapped location",
				})
				continue
			}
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
				if clampAvailable(srcQty) != clampAvailable(destQty) {
					res.UnappliedMismatch++
				}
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

func inventoryLevelsRouteMissing(err error) bool {
	var hs *HTTPStatusError
	return errors.As(err, &hs) && (hs.Status == 404 || hs.Status == 400 || hs.Status == 405 || hs.Status == 501)
}

func (e *Engine) levelsOrVariant(ctx context.Context, res *InventoryResult, sourceShop, sourceLoc, destShop, destLoc string) (map[int64]inventoryLevel, map[int64]inventoryLevel, bool, bool, error) {
	load := func(shop, loc, label string) (map[int64]inventoryLevel, bool, error) {
		levels, err := e.Shopify.ListInventoryLevels(ctx, shop, loc)
		if err == nil {
			if levels == nil {
				levels = map[int64]inventoryLevel{}
			}
			return levels, true, nil
		}
		if inventoryLevelsRouteMissing(err) {
			if !strings.Contains(res.Notes, label+" inventory levels unavailable") {
				res.Notes += " " + label + " inventory levels unavailable; reading mapped variants at the mapped location."
			}
			return map[int64]inventoryLevel{}, false, nil
		}
		// A timeout or other location-list failure is not an empty warehouse.
		// Returning an empty map would refill every mapped variant and double the wait.
		return nil, false, fmt.Errorf("%s location inventory: %w", label, err)
	}
	src, srcOK, err := load(sourceShop, sourceLoc, "source")
	if err != nil {
		return nil, nil, false, false, err
	}
	dest, destOK, err := load(destShop, destLoc, "destination")
	if err != nil {
		return nil, nil, false, false, err
	}
	return src, dest, srcOK, destOK, nil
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
