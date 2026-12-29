package syncio

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type OrderForwardAction struct {
	DestinationShopID string `json:"destination_shop_id"`
	DestOrderID       string `json:"dest_order_id"`
	DestOrderName     string `json:"dest_order_name,omitempty"`
	SourceOrderID     string `json:"source_order_id,omitempty"`
	SourceOrderName   string `json:"source_order_name,omitempty"`
	Action            string `json:"action"` // forward | partial | skip | blocked
	Reason            string `json:"reason,omitempty"`
}

type OrderForwardResult struct {
	Planned int32                `json:"planned"`
	Applied int32                `json:"applied"`
	Skipped int32                `json:"skipped"`
	Blocked int32                `json:"blocked"`
	Partial int32                `json:"partial,omitempty"`
	Actions []OrderForwardAction `json:"actions"`
	Notes   string               `json:"notes"`
}

type FulfillmentSyncAction struct {
	DestinationShopID string `json:"destination_shop_id"`
	DestOrderID       string `json:"dest_order_id"`
	SourceOrderID     string `json:"source_order_id"`
	TrackingNumber    string `json:"tracking_number,omitempty"`
	TrackingCompany   string `json:"tracking_company,omitempty"`
	Action            string `json:"action"` // sync | skip | blocked
	Reason            string `json:"reason,omitempty"`
}

type FulfillmentSyncResult struct {
	Planned int32                   `json:"planned"`
	Applied int32                   `json:"applied"`
	Skipped int32                   `json:"skipped"`
	Blocked int32                   `json:"blocked"`
	Actions []FulfillmentSyncAction `json:"actions"`
	Notes   string                  `json:"notes"`
}

func destVariantToSource(mappings []ProductMapping) map[string]string {
	out := map[string]string{}
	for _, m := range mappings {
		if m.DestVariantID == "" || m.SourceVariantID == "" {
			continue
		}
		out[m.DestVariantID] = m.SourceVariantID
	}
	return out
}

func isPaidFinancial(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "paid")
}

type warehouseLevels struct {
	levels map[int64]inventoryLevel
}

func lineItemVariantIDs(lines []CreateOrderLineItem) []int64 {
	ids := make([]int64, 0, len(lines))
	for _, li := range lines {
		ids = append(ids, li.VariantID)
	}
	return ids
}

// warehouseStockTarget is the shop and Shopify location whose available qty gates
// order forward. There is no ffhead shop id in this repo. The source shop is the
// fulfillment side (CreateOrder). warehouse_shop_id overrides that shop.
// warehouse_location_id overrides the location map's source location, which is
// the warehouse (Lager) side of the mapped pair.
func warehouseStockTarget(conn Connection, destID string) (shopID, locationID string, ok bool) {
	shopID = strings.TrimSpace(conn.WarehouseShopID)
	if shopID == "" {
		shopID = strings.TrimSpace(conn.SourceShopID)
	}
	locationID = strings.TrimSpace(conn.WarehouseLocationID)
	if locationID == "" {
		if link, found := firstLocationLink(conn, destID); found {
			locationID = strings.TrimSpace(link.SourceLocationID)
		}
	}
	if shopID == "" || locationID == "" {
		return "", "", false
	}
	return shopID, locationID, true
}

func (e *Engine) warehouseLevels(ctx context.Context, conn Connection, destID string, cache map[string]warehouseLevels, variantIDs []int64) (shopID, locationID string, levels map[int64]inventoryLevel, err error) {
	shopID, locationID, ok := warehouseStockTarget(conn, destID)
	if !ok {
		return "", "", nil, fmt.Errorf("warehouse location unknown")
	}
	key := shopID + "\n" + locationID
	got := cache[key]
	if got.levels == nil {
		got.levels = map[int64]inventoryLevel{}
	}
	// Read only the order lines' source variants. A full location list can
	// exceed the 180 second client timeout and then block every later order.
	// A failed or missing variant read is unknown stock. Do not fall back to
	// the variant's inventory_quantity: that number is not this warehouse location.
	if _, err = e.fillMappedInventoryLevels(ctx, shopID, locationID, got.levels, variantIDs); err != nil {
		cache[key] = got
		return shopID, locationID, got.levels, err
	}
	cache[key] = got
	return shopID, locationID, got.levels, nil
}

// gateLinesByWarehouseStock keeps lines whose warehouse available qty is > 0.
// A variant absent from the levels map, or with qty <= 0, is not in stock.
// The returned omitted labels are source variant ids (and SKU when present).
func gateLinesByWarehouseStock(levels map[int64]inventoryLevel, lines []CreateOrderLineItem) (kept []CreateOrderLineItem, omitted []string) {
	for _, li := range lines {
		label := strconv.FormatInt(li.VariantID, 10)
		if li.SKU != "" {
			label = li.SKU + "/" + label
		}
		lv, ok := levels[li.VariantID]
		if !ok {
			omitted = append(omitted, label+" (unknown)")
			continue
		}
		if lv.Available <= 0 {
			omitted = append(omitted, fmt.Sprintf("%s (qty %d)", label, lv.Available))
			continue
		}
		kept = append(kept, li)
	}
	return kept, omitted
}

func blockedActionDetail(actions []OrderForwardAction) string {
	parts := make([]string, 0)
	for _, a := range actions {
		if a.Action != "blocked" || strings.TrimSpace(a.Reason) == "" {
			continue
		}
		id := a.DestOrderID
		if id == "" {
			id = "order"
		}
		parts = append(parts, id+": "+a.Reason)
	}
	if len(parts) == 0 {
		return ""
	}
	msg := strings.Join(parts, "; ")
	const max = 800
	if len(msg) > max {
		msg = msg[:max]
	}
	return msg
}

// ForwardOrders creates equivalent paid destination orders on the source shop for fulfillment.
func (e *Engine) ForwardOrders(ctx context.Context, connectionID string, dryRun bool) (res *OrderForwardResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		blocked := int32(0)
		detail := ""
		if res != nil {
			blocked = res.Blocked
			detail = blockedActionDetail(res.Actions)
		}
		e.recordJob(connectionID, "forward_orders", dryRun, err, blocked, "", detail)
	}()
	res, err = e.forwardOrders(ctx, connectionID, dryRun)
	return res, err
}

func (e *Engine) forwardOrders(ctx context.Context, connectionID string, dryRun bool) (*OrderForwardResult, error) {
	conn, ok := e.Store.Get(connectionID)
	if !ok {
		return nil, fmt.Errorf("connection not found")
	}
	res := &OrderForwardResult{
		Notes: "dest paid/open orders → source CreateOrder (orders.write); skip when the source shop already has an order tagged with the destination order number; on hold is not forwarded; Frei Wild → ffhead releases the hold when every line has warehouse stock and forwards only after that release; stock gate keeps lines with warehouse (ffhead / Lager) available > 0 and omits the rest (skip-line); unknown or 0 is not in stock; Frei Wild → ffhead later sends every missing SKU as one new order and fulfills those items on the original ffhead order; link via govel_syncio_order_mapping + note_attributes",
	}
	if !conn.Enabled || !conn.OrderForwardingEnabled {
		res.Notes = "order forwarding disabled on connection"
		return res, nil
	}
	if !dryRun {
		if err := e.Shopify.RequireUseCase(ctx, conn.SourceShopID, UseCaseOrdersWrite); err != nil {
			return nil, err
		}
	}
	sourceOrders, err := e.Shopify.ListAllOrders(ctx, conn.SourceShopID, "any", "")
	if err != nil {
		return nil, fmt.Errorf("list source orders for cutover tags: %w", err)
	}
	sourceByNumber := indexOrdersByNumberTag(sourceOrders)
	shopHosts := map[string]string{}
	if shops, shopErr := e.Shopify.ListShops(ctx); shopErr == nil {
		shopHosts = shopHostsByID(shops)
	}

	for _, destID := range conn.DestinationShopIDs {
		// Live open paid orders. The connector cache is a one-time snapshot and
		// misses orders that were paid after it was filled. Vendor rows assign
		// products for catalog sync; they do not decide which orders forward.
		orders, err := e.Shopify.ListAllOrdersLive(ctx, destID, "open", "paid")
		if err != nil {
			return nil, fmt.Errorf("list dest orders %s: %w", destID, err)
		}

		variantMap := destVariantToSource(e.Store.ListMappings(conn.ID, destID))
		levelCache := map[string]warehouseLevels{}
		articleCache := map[string]bestandLookup{}

		seen := map[int64]struct{}{}
		for _, o := range orders {
			if _, dup := seen[o.ID]; dup {
				continue
			}
			seen[o.ID] = struct{}{}
			destOrderID := strconv.FormatInt(o.ID, 10)
			action := OrderForwardAction{
				DestinationShopID: destID,
				DestOrderID:       destOrderID,
				DestOrderName:     o.Name,
			}
			if !isPaidFinancial(o.FinancialStatus) {
				action.Action = "skip"
				action.Reason = "financial_status not paid"
				res.Skipped++
				res.Actions = append(res.Actions, action)
				continue
			}
			destCfg := destinationSettings(conn, destID)
			if reason := forwardHoldReason(e.now(), o, destCfg); reason != "" {
				action.Action = "skip"
				action.Reason = reason
				res.Skipped++
				res.Actions = append(res.Actions, action)
				continue
			}
			if existing, ok := e.Store.FindOrderMapping(conn.ID, destID, destOrderID); ok && existing.SourceOrderID != "" {
				action.Action = "skip"
				action.Reason = "already forwarded"
				action.SourceOrderID = existing.SourceOrderID
				action.SourceOrderName = existing.SourceOrderName
				if !existing.DestInProgress && !dryRun {
					if err := e.Shopify.MarkOrderInProgress(ctx, destID, o.ID); err != nil {
						action.Reason = "already forwarded; destination fulfillment status was not set: " + err.Error()
					} else if _, err := e.Store.UpsertOrderMapping(existingInProgress(existing)); err != nil {
						action.Action = "blocked"
						action.Reason = "destination in progress but mapping save failed: " + err.Error()
						res.Blocked++
						res.Actions = append(res.Actions, action)
						continue
					}
				}
				res.Skipped++
				res.Actions = append(res.Actions, action)
				continue
			}
			if !dryRun {
				found, findErr := e.Shopify.FindOrderByNoteAttribute(ctx, conn.SourceShopID, "syncio_dest_order_id", destOrderID)
				if findErr != nil {
					action.Action = "blocked"
					action.Reason = "lookup existing source order: " + findErr.Error()
					res.Blocked++
					res.Actions = append(res.Actions, action)
					continue
				}
				if found != nil && found.ID != 0 {
					srcID := strconv.FormatInt(found.ID, 10)
					action.SourceOrderID = srcID
					action.SourceOrderName = found.Name
					inProgress := e.markDestInProgress(ctx, destID, o.ID, &action)
					if _, err := e.Store.UpsertOrderMapping(OrderMapping{
						ConnectionID: conn.ID, DestinationShopID: destID,
						DestOrderID: destOrderID, DestOrderName: o.Name,
						SourceOrderID: srcID, SourceOrderName: found.Name,
						DestInProgress: inProgress,
					}); err != nil {
						action.Action = "blocked"
						action.Reason = "found source order " + srcID + " but mapping save failed: " + err.Error()
						res.Blocked++
						res.Actions = append(res.Actions, action)
						continue
					}
					action.Action = "skip"
					action.Reason = "already forwarded (linked existing source order)"
					res.Skipped++
					res.Actions = append(res.Actions, action)
					continue
				}
			}
			if key := orderNumberKey(o.Name); key != "" {
				if found, ok := sourceByNumber[key]; ok && found.ID != 0 {
					srcID := strconv.FormatInt(found.ID, 10)
					action.SourceOrderID = srcID
					action.SourceOrderName = found.Name
					action.Action = "skip"
					action.Reason = "already forwarded (source order tagged with destination order number)"
					if !dryRun {
						inProgress := e.markDestInProgress(ctx, destID, o.ID, &action)
						if _, err := e.Store.UpsertOrderMapping(OrderMapping{
							ConnectionID: conn.ID, DestinationShopID: destID,
							DestOrderID: destOrderID, DestOrderName: o.Name,
							SourceOrderID: srcID, SourceOrderName: found.Name,
							DestInProgress: inProgress,
						}); err != nil {
							action.Action = "blocked"
							action.Reason = "found tagged source order " + srcID + " but mapping save failed: " + err.Error()
							res.Blocked++
							res.Actions = append(res.Actions, action)
							continue
						}
					}
					res.Skipped++
					res.Actions = append(res.Actions, action)
					continue
				}
			}
			// The cached source list is the most recently updated orders only.
			// A fulfilled ffhead order from weeks ago is not in it, so the check
			// above misses an order that was already forwarded.
			tagged, tagErr := e.liveTaggedSourceOrder(ctx, conn.SourceShopID, o.Name, shopHosts[destID])
			if tagErr != nil {
				action.Action = "blocked"
				action.Reason = "lookup tagged source order: " + tagErr.Error()
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			if tagged != nil && tagged.ID != 0 {
				srcID := strconv.FormatInt(tagged.ID, 10)
				action.SourceOrderID = srcID
				action.SourceOrderName = tagged.Name
				action.Action = "skip"
				action.Reason = "already forwarded (source order tagged with destination order number)"
				if !dryRun {
					inProgress := e.markDestInProgress(ctx, destID, o.ID, &action)
					if _, err := e.Store.UpsertOrderMapping(OrderMapping{
						ConnectionID: conn.ID, DestinationShopID: destID,
						DestOrderID: destOrderID, DestOrderName: o.Name,
						SourceOrderID: srcID, SourceOrderName: tagged.Name,
						DestInProgress: inProgress,
					}); err != nil {
						action.Action = "blocked"
						action.Reason = "found tagged source order " + srcID + " but mapping save failed: " + err.Error()
						res.Blocked++
						res.Actions = append(res.Actions, action)
						continue
					}
				}
				res.Skipped++
				res.Actions = append(res.Actions, action)
				continue
			}
			if len(o.LineItems) == 0 {
				action.Action = "blocked"
				action.Reason = "no line items"
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}

			lineItems := make([]CreateOrderLineItem, 0, len(o.LineItems))
			unmapped := []string{}
			lookupFailed := ""
			for _, li := range o.LineItems {
				srcID, mapped := mappedSourceVariant(variantMap, li.VariantID)
				if !mapped {
					var err error
					srcID, mapped, err = e.bestandSourceVariant(ctx, conn.SourceShopID, li.SKU, articleCache)
					if err != nil {
						lookupFailed = err.Error()
						break
					}
				}
				if !mapped || srcID == 0 {
					unmapped = append(unmapped, unmappedLineLabel(li))
					continue
				}
				qty := li.Quantity
				if qty <= 0 {
					qty = 1
				}
				lineItems = append(lineItems, CreateOrderLineItem{
					VariantID: srcID, Quantity: qty, Title: li.Title, Price: li.Price, SKU: li.SKU,
				})
			}
			if lookupFailed != "" {
				action.Action = "blocked"
				action.Reason = "lookup ffhead article: " + lookupFailed
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			if len(unmapped) > 0 {
				action.Action = "blocked"
				action.Reason = "unmapped dest variants: " + strings.Join(unmapped, ",")
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}

			shopID, locID, levels, stockErr := e.warehouseLevels(ctx, conn, destID, levelCache, lineItemVariantIDs(lineItems))
			proceed, holdReason := e.holdReleaseDecision(ctx, conn, destID, shopHosts, o, levels, lineItems, stockErr, dryRun)
			if !proceed {
				action.Action = "skip"
				action.Reason = holdReason
				res.Skipped++
				res.Actions = append(res.Actions, action)
				continue
			}
			if holdReason != "" {
				action.Reason = holdReason
			}
			if stockErr != nil {
				action.Action = "blocked"
				if shopID == "" || locID == "" {
					action.Reason = "stock gate: warehouse location unknown; set warehouse_location_id (ffhead / Lager) or a source location on the location map. Unknown stock is not in stock"
				} else {
					action.Reason = fmt.Sprintf("stock gate: warehouse inventory unknown at shop %s location %s: %s", shopID, locID, stockErr.Error())
				}
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			// Re-read a cached available qty of 0 or less so a restock is visible.
			if err := e.fillMissingWarehouseVariants(ctx, shopID, locID, levels, lineItems); err != nil {
				action.Action = "blocked"
				action.Reason = fmt.Sprintf("stock gate: warehouse inventory unknown at shop %s location %s: %s", shopID, locID, err.Error())
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			kept, omitted := gateLinesByWarehouseStock(levels, lineItems)
			if len(kept) == 0 {
				action.Action = "blocked"
				action.Reason = "stock gate: no warehouse stock for " + strings.Join(omitted, ", ") + "; order not forwarded"
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			lineItems = kept
			// Skip-line: in-stock lines are forwarded on this order. The mapping stays
			// create-once, so a later Frei Wild → ffhead pass sends every omitted
			// SKU together on one new order and fulfills those items on this one.
			omitNote := ""
			if len(omitted) > 0 {
				omitNote = "stock gate omitted lines without warehouse stock: " + strings.Join(omitted, ", ")
			}

			res.Planned++
			action.Action = "forward"
			if omitNote != "" {
				if action.Reason != "" {
					action.Reason = action.Reason + "; " + omitNote
				} else {
					action.Reason = omitNote
				}
			}
			note := strings.TrimSpace(o.Note)
			fwdNote := fmt.Sprintf("Syncio forward from dest order %s (%s shop %s)", o.Name, destOrderID, destID)
			if note != "" {
				fwdNote = note + "\n" + fwdNote
			}
			if omitNote != "" {
				fwdNote = fwdNote + "\n" + omitNote
			}
			tags := forwardSourceTags(o.Tags, o.Name, shopHosts[destID])
			if dryRun {
				if action.Reason != "" {
					action.Reason += "; dry_run"
				} else {
					action.Reason = "dry_run"
				}
				res.Actions = append(res.Actions, action)
				continue
			}
			noteAttrs := []NoteAttribute{
				{Name: "syncio_dest_order_id", Value: destOrderID},
				{Name: "syncio_dest_order_name", Value: o.Name},
				{Name: "syncio_dest_shop_id", Value: destID},
				{Name: "syncio_connection_id", Value: conn.ID},
			}
			if omitNote != "" {
				noteAttrs = append(noteAttrs, NoteAttribute{Name: "syncio_stock_gate_omitted", Value: strings.Join(omitted, ", ")})
			}
			created, err := e.Shopify.CreateOrder(ctx, conn.SourceShopID, CreateOrderInput{
				Email: o.Email, FinancialStatus: "paid", Note: fwdNote, Tags: tags,
				InventoryBehaviour: "decrement_ignoring_policy",
				LineItems:          lineItems,
				ShippingAddress:    o.ShippingAddress,
				BillingAddress:     o.BillingAddress,
				NoteAttributes:     noteAttrs,
			})
			if err != nil {
				action.Action = "blocked"
				action.Reason = err.Error()
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			srcID := strconv.FormatInt(created.ID, 10)
			action.SourceOrderID = srcID
			action.SourceOrderName = created.Name
			inProgress := e.markDestInProgress(ctx, destID, o.ID, &action)
			e.tagDestWithSourceNumber(ctx, destID, o.ID, created.Name, &action)
			if _, err := e.Store.UpsertOrderMapping(OrderMapping{
				ConnectionID: conn.ID, DestinationShopID: destID,
				DestOrderID: destOrderID, DestOrderName: o.Name,
				SourceOrderID: srcID, SourceOrderName: created.Name,
				DestInProgress: inProgress,
			}); err != nil {
				action.Action = "blocked"
				action.Reason = "created source order but mapping save failed: " + err.Error()
				res.Blocked++
				res.Actions = append(res.Actions, action)
				continue
			}
			res.Applied++
			res.Actions = append(res.Actions, action)
		}
		if err := e.transferPartialOrders(ctx, conn, destID, shopHosts, sourceOrders, levelCache, dryRun, res); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func existingInProgress(m OrderMapping) OrderMapping {
	m.DestInProgress = true
	return m
}

// tagDestWithSourceNumber writes the ffhead order number onto the destination order.
// A failure is recorded and does not drop the forward. Existing destination tags stay.
func (e *Engine) tagDestWithSourceNumber(ctx context.Context, destShopID string, destOrderID int64, sourceOrderName string, action *OrderForwardAction) {
	name := strings.TrimSpace(sourceOrderName)
	if e == nil || e.Shopify == nil || destOrderID == 0 || name == "" || action == nil {
		return
	}
	if err := e.Shopify.AddOrderTags(ctx, destShopID, destOrderID, []string{name}); err != nil {
		note := "destination order was not tagged with " + name + ": " + err.Error()
		if action.Reason != "" {
			action.Reason += "; " + note
		} else {
			action.Reason = note
		}
	}
}

// markDestInProgress sets the destination order to in progress after the source order exists.
// The source order is left unfulfilled. A failure is recorded and does not drop the forward.
func (e *Engine) markDestInProgress(ctx context.Context, destShopID string, destOrderID int64, action *OrderForwardAction) bool {
	if e == nil || e.Shopify == nil || destOrderID == 0 {
		return false
	}
	if err := e.Shopify.MarkOrderInProgress(ctx, destShopID, destOrderID); err != nil {
		note := "destination fulfillment status was not set: " + err.Error()
		if action.Reason != "" {
			action.Reason += "; " + note
		} else {
			action.Reason = note
		}
		return false
	}
	return true
}

// SyncFulfillments copies source tracking/fulfillment status onto mapped destination orders.
func (e *Engine) SyncFulfillments(ctx context.Context, connectionID string, dryRun bool) (res *FulfillmentSyncResult, err error) {
	if err := e.blockSync(); err != nil {
		return nil, err
	}
	defer func() {
		blocked := int32(0)
		if res != nil {
			blocked = res.Blocked
		}
		e.recordJob(connectionID, "fulfillments", dryRun, err, blocked, "", "")
	}()
	res, err = e.syncFulfillments(ctx, connectionID, dryRun)
	return res, err
}

func (e *Engine) syncFulfillments(ctx context.Context, connectionID string, dryRun bool) (*FulfillmentSyncResult, error) {
	conn, ok := e.Store.Get(connectionID)
	if !ok {
		return nil, fmt.Errorf("connection not found")
	}
	res := &FulfillmentSyncResult{
		Notes: "source fulfillments → dest CreateFulfillment / UpdateFulfillmentTracking (orders.fulfillment_write)",
	}
	if !conn.Enabled || !conn.OrderForwardingEnabled {
		res.Notes = "order forwarding disabled on connection"
		return res, nil
	}

	mappings := e.Store.ListOrderMappings(conn.ID, "")
	for _, m := range mappings {
		e.syncMappedFulfillment(ctx, conn, m, dryRun, res)
	}
	return res, nil
}

func (e *Engine) syncMappedFulfillment(ctx context.Context, conn Connection, m OrderMapping, dryRun bool, res *FulfillmentSyncResult) {
	action := FulfillmentSyncAction{
		DestinationShopID: m.DestinationShopID,
		DestOrderID:       m.DestOrderID,
		SourceOrderID:     m.SourceOrderID,
	}
	if m.SourceOrderID == "" || m.DestOrderID == "" {
		action.Action = "skip"
		action.Reason = "incomplete mapping"
		res.Skipped++
		res.Actions = append(res.Actions, action)
		return
	}
	srcOrderID, err := strconv.ParseInt(m.SourceOrderID, 10, 64)
	if err != nil || srcOrderID == 0 {
		action.Action = "blocked"
		action.Reason = "invalid source_order_id"
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}
	destOrderID, err := strconv.ParseInt(m.DestOrderID, 10, 64)
	if err != nil || destOrderID == 0 {
		action.Action = "blocked"
		action.Reason = "invalid dest_order_id"
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}

	srcFulfillments, err := e.Shopify.ListFulfillments(ctx, conn.SourceShopID, srcOrderID)
	if err != nil {
		action.Action = "blocked"
		action.Reason = err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
	} else if best := fulfillmentWithTracking(srcFulfillments); best == nil {
		action.Action = "skip"
		action.Reason = "no source tracking yet"
		res.Skipped++
		res.Actions = append(res.Actions, action)
	} else {
		action.TrackingNumber = best.TrackingNumber
		action.TrackingCompany = best.TrackingCompany
		if m.LastTrackingNumber != "" && m.LastTrackingNumber == best.TrackingNumber {
			action.Action = "skip"
			action.Reason = "tracking already synced"
			res.Skipped++
			res.Actions = append(res.Actions, action)
		} else {
			e.applyOriginalFulfillment(ctx, m, destOrderID, best, dryRun, action, res)
		}
	}

	e.syncPartialCloneFulfillments(ctx, conn, m, destOrderID, dryRun, res)
}

func (e *Engine) applyOriginalFulfillment(ctx context.Context, m OrderMapping, destOrderID int64, best *ShopifyFulfillment, dryRun bool, action FulfillmentSyncAction, res *FulfillmentSyncResult) {
	res.Planned++
	action.Action = "sync"
	if dryRun {
		action.Reason = "dry_run"
		res.Actions = append(res.Actions, action)
		return
	}
	if err := e.Shopify.RequireUseCase(ctx, m.DestinationShopID, UseCaseFulfillmentWrite); err != nil {
		action.Action = "blocked"
		action.Reason = err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}

	destFulfillments, err := e.Shopify.ListFulfillments(ctx, m.DestinationShopID, destOrderID)
	if err != nil {
		action.Action = "blocked"
		action.Reason = err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}
	trackIn := CreateFulfillmentInput{
		NotifyCustomer:  false,
		TrackingCompany: best.TrackingCompany,
		TrackingNumber:  best.TrackingNumber,
		TrackingURL:     best.TrackingURL,
	}
	var syncErr error
	if len(destFulfillments) > 0 {
		_, syncErr = e.Shopify.UpdateFulfillmentTracking(ctx, m.DestinationShopID, destFulfillments[0].ID, trackIn)
	} else {
		_, syncErr = e.Shopify.CreateFulfillment(ctx, m.DestinationShopID, destOrderID, trackIn)
	}
	if syncErr != nil {
		action.Action = "blocked"
		action.Reason = syncErr.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}
	now := time.Now().UTC()
	m.LastTrackingNumber = best.TrackingNumber
	m.LastFulfillmentSync = &now
	if _, err := e.Store.UpsertOrderMapping(m); err != nil {
		action.Action = "blocked"
		action.Reason = "synced but mapping update failed: " + err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}
	res.Applied++
	res.Actions = append(res.Actions, action)
}

func fulfillmentWithTracking(list []ShopifyFulfillment) *ShopifyFulfillment {
	var best *ShopifyFulfillment
	for i := range list {
		f := &list[i]
		if strings.TrimSpace(f.TrackingNumber) == "" && strings.TrimSpace(f.TrackingURL) == "" {
			continue
		}
		best = f
	}
	return best
}

func (e *Engine) sourceOrdersByNumberTag(ctx context.Context, sourceShopID string) (map[string]ShopifyOrder, error) {
	orders, err := e.Shopify.ListAllOrders(ctx, sourceShopID, "any", "")
	if err != nil {
		return nil, err
	}
	return indexOrdersByNumberTag(orders), nil
}

// liveTaggedSourceOrder finds an ffhead order Shopify already tagged with the
// Frei Wild order number and the Frei Wild shop. The shop tag may be the
// myshopify host or the bare handle used by the previous forwarder.
// The oldest match is the original order, not a later duplicate.
func (e *Engine) liveTaggedSourceOrder(ctx context.Context, sourceShopID, destName, shopHost string) (*ShopifyOrder, error) {
	key := orderNumberKey(destName)
	if key == "" || e == nil || e.Shopify == nil {
		return nil, nil
	}
	orders, err := e.Shopify.ListOrdersByTag(ctx, sourceShopID, "#"+key)
	if err != nil {
		return nil, err
	}
	var best *ShopifyOrder
	for i := range orders {
		o := orders[i]
		if o.ID == 0 || isPartialFollowUp(o) || !orderHasNumberTag(o, key) {
			continue
		}
		if shopHost != "" && !orderHasShopTag(o, shopHost) {
			continue
		}
		if best == nil || o.ID < best.ID {
			cp := o
			best = &cp
		}
	}
	return best, nil
}

func orderHasNumberTag(o ShopifyOrder, key string) bool {
	for _, tag := range splitOrderTags(o.Tags) {
		if orderNumberKey(tag) == key {
			return true
		}
	}
	return false
}

func orderHasShopTag(o ShopifyOrder, shopHost string) bool {
	want := myshopifyHost(shopHost)
	if want == "" {
		return false
	}
	for _, tag := range splitOrderTags(o.Tags) {
		if myshopifyHost(tag) == want {
			return true
		}
	}
	return false
}

// fillMissingWarehouseVariants loads qty for order-line variants that the
// stock-gate read omitted, and re-reads a cached available qty of 0 or less so
// a restock is visible. It leaves the on-hold decision on the filled result.
func (e *Engine) fillMissingWarehouseVariants(ctx context.Context, shopID, locationID string, levels map[int64]inventoryLevel, lines []CreateOrderLineItem) error {
	if e == nil || e.Shopify == nil || levels == nil {
		return nil
	}
	ids := make([]int64, 0, len(lines))
	for _, li := range lines {
		ids = append(ids, li.VariantID)
	}
	_, err := e.fillMappedInventoryLevels(ctx, shopID, locationID, levels, ids)
	return err
}

func indexOrdersByNumberTag(orders []ShopifyOrder) map[string]ShopifyOrder {
	out := map[string]ShopifyOrder{}
	for _, o := range orders {
		// A follow-up order for one missing line also carries the destination
		// order number in its note. It must not replace the original ffhead order.
		if isPartialFollowUp(o) {
			continue
		}
		for _, tag := range splitOrderTags(o.Tags) {
			key := orderNumberKey(tag)
			if key == "" {
				continue
			}
			if _, exists := out[key]; !exists {
				out[key] = o
			}
		}
	}
	return out
}

func orderNumberKey(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "#")
}

func splitOrderTags(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func forwardSourceTags(destTags, orderName, shopHost string) string {
	seen := map[string]struct{}{}
	parts := make([]string, 0, 6)
	add := func(tag string) {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			return
		}
		if _, ok := seen[tag]; ok {
			return
		}
		seen[tag] = struct{}{}
		parts = append(parts, tag)
	}
	for _, tag := range splitOrderTags(destTags) {
		add(tag)
	}
	add(orderName)
	add(shopHost)
	add("syncio")
	add("forwarded")
	return strings.Join(parts, ",")
}

func shopHostsByID(shops []ShopifyShop) map[string]string {
	out := map[string]string{}
	for _, shop := range shops {
		host := myshopifyHost(shop.ShopDomain)
		if shop.ID == "" || host == "" {
			continue
		}
		out[shop.ID] = host
	}
	return out
}

func myshopifyHost(domain string) string {
	domain = strings.TrimSpace(strings.ToLower(domain))
	domain = strings.TrimPrefix(domain, "https://")
	domain = strings.TrimPrefix(domain, "http://")
	domain = strings.TrimSuffix(domain, "/")
	if i := strings.Index(domain, "/"); i >= 0 {
		domain = domain[:i]
	}
	if domain == "" {
		return ""
	}
	if !strings.Contains(domain, ".") {
		domain += ".myshopify.com"
	}
	return domain
}
