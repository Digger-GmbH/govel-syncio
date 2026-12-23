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
		srcFulfillments, err := e.Shopify.ListFulfillments(ctx, conn.SourceShopID, cloneID)
		if err != nil {
			action.Action = "blocked"
			action.Reason = err.Error()
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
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
