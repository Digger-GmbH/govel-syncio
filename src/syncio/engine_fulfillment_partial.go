package syncio

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// syncPartialCloneFulfillments copies tracking from ffhead clone orders stored
// on the mapping. The original mapped order keeps its own tracking. Each clone
// fulfills only its SKUs on the destination order, so older fulfillments stay.
// When the stored clone was cancelled and a later copy holds the warehouse
// tracking, that later copy is the source.
func (e *Engine) syncPartialCloneFulfillments(ctx context.Context, conn Connection, m OrderMapping, destOrderID int64, dryRun bool, res *FulfillmentSyncResult) {
	partials, err := parsePartialFulfillments(m.PartialFulfillments)
	if err != nil {
		res.Blocked++
		res.Actions = append(res.Actions, FulfillmentSyncAction{
			DestinationShopID: m.DestinationShopID,
			DestOrderID:       m.DestOrderID,
			SourceOrderID:     m.SourceOrderID,
			Action:            "blocked",
			Reason:            "partial_fulfillments unreadable: " + err.Error(),
		})
		return
	}
	if len(partials) == 0 {
		return
	}

	type cloneGroup struct {
		id    string
		name  string
		lines []partialFulfillment
	}
	order := make([]string, 0)
	groups := map[string]*cloneGroup{}
	for _, rec := range partials {
		id := strings.TrimSpace(rec.PartialSourceOrderID)
		if id == "" || rec.Quantity <= 0 || strings.TrimSpace(rec.SKU) == "" {
			continue
		}
		g, ok := groups[id]
		if !ok {
			g = &cloneGroup{id: id, name: rec.PartialSourceOrderName}
			groups[id] = g
			order = append(order, id)
		}
		g.lines = append(g.lines, rec)
	}

	var destFulfillments []ShopifyFulfillment
	var destOrder *ShopifyOrder
	laterCache := map[string][]ShopifyOrder{}
	for _, id := range order {
		g := groups[id]
		action := FulfillmentSyncAction{
			DestinationShopID: m.DestinationShopID,
			DestOrderID:       m.DestOrderID,
			SourceOrderID:     g.id,
		}
		cloneID, err := strconv.ParseInt(g.id, 10, 64)
		if err != nil || cloneID == 0 {
			action.Action = "blocked"
			action.Reason = "invalid partial_source_order_id"
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		srcOrder, srcFulfillments, err := e.cloneSourceForTracking(ctx, conn, m, cloneID, g.name, g.lines, laterCache)
		if err != nil {
			action.Action = "blocked"
			action.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		if srcOrder != nil && srcOrder.ID != 0 {
			action.SourceOrderID = strconv.FormatInt(srcOrder.ID, 10)
		}
		best := fulfillmentWithTracking(srcFulfillments)
		if best == nil {
			action.Action = "skip"
			action.Reason = "no source tracking yet"
			res.Skipped++
			res.Actions = append(res.Actions, action)
			continue
		}
		action.TrackingNumber = best.TrackingNumber
		action.TrackingCompany = best.TrackingCompany

		if destFulfillments == nil {
			destFulfillments, err = e.Shopify.ListFulfillments(ctx, m.DestinationShopID, destOrderID)
			if err != nil {
				action.Action = "blocked"
				action.Reason = err.Error()
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
		}
		if destHasTracking(destFulfillments, best.TrackingNumber) {
			action.Action = "skip"
			action.Reason = "tracking already synced"
			res.Skipped++
			res.Actions = append(res.Actions, action)
			continue
		}

		res.Planned++
		action.Action = "sync"
		if dryRun {
			action.Reason = "dry_run"
			res.Actions = append(res.Actions, action)
			continue
		}
		if err := e.Shopify.RequireUseCase(ctx, m.DestinationShopID, UseCaseFulfillmentWrite); err != nil {
			action.Action = "blocked"
			action.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		if destOrder == nil {
			destOrder, err = e.Shopify.GetOrder(ctx, m.DestinationShopID, destOrderID)
			if err != nil {
				action.Action = "blocked"
				action.Reason = err.Error()
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
		}
		lines, err := destFulfillLines(destOrder, g.lines)
		if err != nil {
			action.Action = "blocked"
			action.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		created, err := e.Shopify.FulfillOrderLines(ctx, m.DestinationShopID, destOrderID, lines)
		if err != nil {
			action.Action = "blocked"
			action.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		if created == nil || created.ID == 0 {
			action.Action = "blocked"
			action.Reason = "fulfill-lines returned no fulfillment id"
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		if _, err := e.Shopify.UpdateFulfillmentTracking(ctx, m.DestinationShopID, created.ID, CreateFulfillmentInput{
			NotifyCustomer:  false,
			TrackingCompany: best.TrackingCompany,
			TrackingNumber:  best.TrackingNumber,
			TrackingURL:     best.TrackingURL,
		}); err != nil {
			action.Action = "blocked"
			action.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		created.TrackingNumber = best.TrackingNumber
		created.TrackingCompany = best.TrackingCompany
		created.TrackingURL = best.TrackingURL
		destFulfillments = append(destFulfillments, *created)
		res.Applied++
		res.Actions = append(res.Actions, action)
	}
}

// cloneSourceForTracking returns the ffhead order whose tracking should be
// copied. A live stored clone with tracking stays the source. A cancelled
// stored clone is replaced by a later copy tagged for that dest order.
func (e *Engine) cloneSourceForTracking(ctx context.Context, conn Connection, m OrderMapping, cloneID int64, cloneName string, lines []partialFulfillment, laterCache map[string][]ShopifyOrder) (*ShopifyOrder, []ShopifyFulfillment, error) {
	stored, err := e.Shopify.GetOrder(ctx, conn.SourceShopID, cloneID)
	if err != nil {
		later, laterErr := e.laterCloneForPartial(ctx, conn, m, cloneID, cloneName, lines, laterCache)
		if laterErr != nil {
			return nil, nil, laterErr
		}
		if later == nil {
			return nil, nil, err
		}
		srcFulfillments, listErr := e.Shopify.ListFulfillments(ctx, conn.SourceShopID, later.ID)
		if listErr != nil {
			return later, nil, listErr
		}
		return later, srcFulfillments, nil
	}
	if stored != nil && strings.TrimSpace(cloneName) == "" {
		cloneName = stored.Name
	}
	useStored := stored != nil && !orderCancelled(*stored)
	var storedFulfillments []ShopifyFulfillment
	if useStored {
		storedFulfillments, err = e.Shopify.ListFulfillments(ctx, conn.SourceShopID, cloneID)
		if err != nil {
			return stored, nil, err
		}
		if fulfillmentWithTracking(storedFulfillments) != nil {
			return stored, storedFulfillments, nil
		}
	}

	later, err := e.laterCloneForPartial(ctx, conn, m, cloneID, cloneName, lines, laterCache)
	if err != nil {
		return stored, nil, err
	}
	if later == nil {
		return stored, storedFulfillments, nil
	}
	srcFulfillments, err := e.Shopify.ListFulfillments(ctx, conn.SourceShopID, later.ID)
	if err != nil {
		return later, nil, err
	}
	return later, srcFulfillments, nil
}

func (e *Engine) laterCloneForPartial(ctx context.Context, conn Connection, m OrderMapping, storedID int64, storedName string, lines []partialFulfillment, laterCache map[string][]ShopifyOrder) (*ShopifyOrder, error) {
	origID, _ := strconv.ParseInt(strings.TrimSpace(m.SourceOrderID), 10, 64)
	cloneNum := orderNumberKey(storedName)
	wantSKUs := map[string]struct{}{}
	for _, rec := range lines {
		sku := strings.ToLower(strings.TrimSpace(rec.SKU))
		if sku != "" {
			wantSKUs[sku] = struct{}{}
		}
	}

	candidates, err := e.laterCloneCandidates(ctx, conn, m, cloneNum, laterCache)
	if err != nil {
		return nil, err
	}
	var tagMatch *ShopifyOrder
	var skuMatch *ShopifyOrder
	for i := range candidates {
		o := candidates[i]
		if o.ID == 0 || o.ID == storedID || (origID != 0 && o.ID == origID) {
			continue
		}
		if orderCancelled(o) {
			continue
		}
		if cloneNum != "" && orderHasExactTag(o, "klon-von-"+cloneNum) {
			cp := o
			tagMatch = &cp
			break
		}
		if skuMatch == nil && orderCoversSKUs(o, wantSKUs) {
			cp := o
			skuMatch = &cp
		}
	}
	if tagMatch != nil {
		return tagMatch, nil
	}
	return skuMatch, nil
}

func (e *Engine) laterCloneCandidates(ctx context.Context, conn Connection, m OrderMapping, cloneNum string, laterCache map[string][]ShopifyOrder) ([]ShopifyOrder, error) {
	var out []ShopifyOrder
	seen := map[int64]struct{}{}
	add := func(orders []ShopifyOrder) {
		for _, o := range orders {
			if o.ID == 0 {
				continue
			}
			if _, ok := seen[o.ID]; ok {
				continue
			}
			seen[o.ID] = struct{}{}
			out = append(out, o)
		}
	}
	destKey := orderNumberKey(m.DestOrderName)
	if destKey == "" && strings.TrimSpace(m.DestOrderID) != "" {
		if destID, err := strconv.ParseInt(m.DestOrderID, 10, 64); err == nil && destID != 0 {
			if dest, getErr := e.Shopify.GetOrder(ctx, m.DestinationShopID, destID); getErr == nil && dest != nil {
				destKey = orderNumberKey(dest.Name)
			}
		}
	}
	if destKey != "" {
		orders, err := e.cachedOrdersByTag(ctx, conn.SourceShopID, "#"+destKey, laterCache)
		if err != nil {
			return nil, err
		}
		add(orders)
	}
	if cloneNum != "" {
		orders, err := e.cachedOrdersByTag(ctx, conn.SourceShopID, "klon-von-"+cloneNum, laterCache)
		if err != nil {
			return nil, err
		}
		add(orders)
	}
	return out, nil
}

func (e *Engine) cachedOrdersByTag(ctx context.Context, sourceShopID, tag string, cache map[string][]ShopifyOrder) ([]ShopifyOrder, error) {
	if cache != nil {
		if orders, ok := cache[tag]; ok {
			return orders, nil
		}
	}
	orders, err := e.Shopify.ListOrdersByTag(ctx, sourceShopID, tag)
	if err != nil {
		return nil, err
	}
	if cache != nil {
		cache[tag] = orders
	}
	return orders, nil
}

func orderHasExactTag(o ShopifyOrder, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return false
	}
	for _, tag := range splitOrderTags(o.Tags) {
		if strings.ToLower(tag) == want {
			return true
		}
	}
	return false
}

func orderCoversSKUs(o ShopifyOrder, want map[string]struct{}) bool {
	if len(want) == 0 {
		return false
	}
	have := map[string]struct{}{}
	for _, li := range o.LineItems {
		sku := strings.ToLower(strings.TrimSpace(li.SKU))
		if sku == "" {
			continue
		}
		if lineQty(li) <= 0 {
			continue
		}
		have[sku] = struct{}{}
	}
	for sku := range want {
		if _, ok := have[sku]; !ok {
			return false
		}
	}
	return true
}

func destHasTracking(list []ShopifyFulfillment, number string) bool {
	want := strings.TrimSpace(number)
	if want == "" {
		return false
	}
	for _, f := range list {
		if strings.TrimSpace(f.TrackingNumber) == want {
			return true
		}
	}
	return false
}

func destFulfillLines(dest *ShopifyOrder, recs []partialFulfillment) ([]FulfillLine, error) {
	if dest == nil {
		return nil, fmt.Errorf("destination order missing")
	}
	bySKU := map[string]int64{}
	for _, li := range dest.LineItems {
		sku := strings.TrimSpace(li.SKU)
		if sku == "" || li.VariantID == 0 {
			continue
		}
		bySKU[strings.ToLower(sku)] = li.VariantID
	}
	need := map[int64]int32{}
	for _, rec := range recs {
		sku := strings.ToLower(strings.TrimSpace(rec.SKU))
		variantID, ok := bySKU[sku]
		if !ok {
			return nil, fmt.Errorf("destination variant missing for sku %s", rec.SKU)
		}
		need[variantID] += rec.Quantity
	}
	out := make([]FulfillLine, 0, len(need))
	for variantID, qty := range need {
		out = append(out, FulfillLine{VariantID: variantID, Quantity: qty})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no destination lines for partial clone")
	}
	return out, nil
}
