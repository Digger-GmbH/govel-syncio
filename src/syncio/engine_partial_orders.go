package syncio

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// partialFulfillment is one missing destination line that was sent as its own
// ffhead order. It is stored on the mapping whose source order is the original
// ffhead order, so the fulfillment of that single item stays on the original.
type partialFulfillment struct {
	SKU                    string `json:"sku,omitempty"`
	Title                  string `json:"title,omitempty"`
	Quantity               int32  `json:"quantity"`
	OriginalSourceOrderID  string `json:"original_source_order_id"`
	PartialSourceOrderID   string `json:"partial_source_order_id"`
	PartialSourceOrderName string `json:"partial_source_order_name,omitempty"`
	SourceVariantID        int64  `json:"source_variant_id,omitempty"`
	Fulfilled              bool   `json:"fulfilled"`
}

const partialOriginalNote = "syncio_original_source_order_id"

func isPartialFollowUp(o ShopifyOrder) bool {
	return strings.TrimSpace(noteValue(o, partialOriginalNote)) != ""
}

func noteValue(o ShopifyOrder, name string) string {
	for _, na := range o.noteAttributes() {
		if na.name() == name {
			return na.value()
		}
	}
	return ""
}

// transferPartialOrders sends destination lines that never landed on the
// original ffhead order. Every missing SKU goes on one new ffhead order.
// Lines already on the original order are not sent again. After that order
// exists, those items are fulfilled on the original ffhead order in Shopify.
func (e *Engine) transferPartialOrders(ctx context.Context, conn Connection, destID string, hosts map[string]string, sourceOrders []ShopifyOrder, levelCache map[string]warehouseLevels, dryRun bool, res *OrderForwardResult) error {
	if e == nil || e.Shopify == nil || res == nil || !freiWildFfheadPath(hosts, conn.SourceShopID, destID) {
		return nil
	}
	orders, err := e.Shopify.ListAllOrders(ctx, destID, "any", "paid")
	if err != nil {
		return fmt.Errorf("list dest orders for partial sync %s: %w", destID, err)
	}
	variantMap := destVariantToSource(e.Store.ListMappings(conn.ID, destID))
	var vendorByVariant map[int64]string
	if len(conn.VendorShops) > 0 {
		products, err := e.Shopify.ListAllProducts(ctx, destID)
		if err != nil {
			return fmt.Errorf("list dest products for partial sync %s: %w", destID, err)
		}
		vendorByVariant = map[int64]string{}
		for _, p := range products {
			for _, v := range p.Variants {
				vendorByVariant[v.ID] = p.Vendor
			}
		}
	}
	seen := map[int64]struct{}{}
	for _, dest := range orders {
		if dest.ID == 0 {
			continue
		}
		if _, dup := seen[dest.ID]; dup {
			continue
		}
		seen[dest.ID] = struct{}{}
		if !isPaidFinancial(dest.FinancialStatus) || orderCancelled(dest) {
			continue
		}
		destOrderID := strconv.FormatInt(dest.ID, 10)
		existing, _ := e.Store.FindOrderMapping(conn.ID, destID, destOrderID)
		original, ok := originalFfheadOrder(sourceOrders, existing, dest)
		if !ok {
			continue
		}
		recorded, recErr := parsePartialFulfillments(existing.PartialFulfillments)
		if recErr != nil {
			res.Blocked++
			res.Actions = append(res.Actions, OrderForwardAction{
				DestinationShopID: destID,
				DestOrderID:       destOrderID,
				DestOrderName:     dest.Name,
				SourceOrderID:     strconv.FormatInt(original.ID, 10),
				SourceOrderName:   original.Name,
				Action:            "blocked",
				Reason:            "partial fulfillment record on original ffhead order " + strconv.FormatInt(original.ID, 10) + " is unreadable",
			})
			continue
		}
		if err := e.retryPartialFulfillment(ctx, conn, destID, dest, original, &existing, &recorded, dryRun, res); err != nil {
			res.Blocked++
			res.Actions = append(res.Actions, OrderForwardAction{
				DestinationShopID: destID,
				DestOrderID:       destOrderID,
				DestOrderName:     dest.Name,
				SourceOrderID:     strconv.FormatInt(original.ID, 10),
				Action:            "blocked",
				Reason:            "fulfillment on original ffhead order " + strconv.FormatInt(original.ID, 10) + " failed: " + err.Error(),
			})
		}
		missing := missingOrderLines(dest, original, sourceOrders, recorded, variantMap, conn, destID, vendorByVariant)
		if len(missing) == 0 {
			continue
		}
		shopID, locID, levels, stockErr := e.warehouseLevels(ctx, conn, destID, levelCache)
		if stockErr != nil {
			reason := fmt.Sprintf("partial sync: warehouse inventory unknown at shop %s location %s: %s", shopID, locID, stockErr.Error())
			if shopID == "" || locID == "" {
				reason = "partial sync: warehouse location unknown; unknown stock is not in stock"
			}
			res.Blocked++
			res.Actions = append(res.Actions, OrderForwardAction{
				DestinationShopID: destID,
				DestOrderID:       destOrderID,
				DestOrderName:     dest.Name,
				SourceOrderID:     strconv.FormatInt(original.ID, 10),
				Action:            "blocked",
				Reason:            reason,
			})
			continue
		}
		e.transferMissingLines(ctx, conn, destID, dest, original, missing, levels, dryRun, &existing, &recorded, res)
	}
	return nil
}

type missingLine struct {
	SKU         string
	Title       string
	Price       string
	DestVariant int64
	SourceVar   int64
	Qty         int32
}

func (e *Engine) transferMissingLines(ctx context.Context, conn Connection, destID string, dest, original ShopifyOrder, missing []missingLine, levels map[int64]inventoryLevel, dryRun bool, existing *OrderMapping, recorded *[]partialFulfillment, res *OrderForwardResult) {
	destOrderID := strconv.FormatInt(dest.ID, 10)
	originalID := strconv.FormatInt(original.ID, 10)
	var ready []missingLine
	for _, line := range missing {
		action := OrderForwardAction{
			DestinationShopID: destID,
			DestOrderID:       destOrderID,
			DestOrderName:     dest.Name,
			SourceOrderID:     originalID,
			SourceOrderName:   original.Name,
		}
		label := line.SKU
		if label == "" {
			label = line.Title
		}
		if line.SourceVar == 0 {
			action.Action = "blocked"
			action.Reason = "partial sync: unmapped dest variant for " + label
			res.Blocked++
			res.Actions = append(res.Actions, action)
			continue
		}
		lv, inStock := levels[line.SourceVar]
		if !inStock || lv.Available <= 0 {
			detail := "unknown"
			if inStock {
				detail = fmt.Sprintf("qty %d", lv.Available)
			}
			action.Action = "skip"
			action.Reason = fmt.Sprintf("partial sync: %s is not in stock (%s); not transferred", label, detail)
			res.Skipped++
			res.Actions = append(res.Actions, action)
			continue
		}
		ready = append(ready, line)
	}
	if len(ready) == 0 {
		return
	}
	labels := make([]string, 0, len(ready))
	items := make([]CreateOrderLineItem, 0, len(ready))
	fulfill := make([]FulfillLine, 0, len(ready))
	for _, line := range ready {
		label := line.SKU
		if label == "" {
			label = line.Title
		}
		labels = append(labels, fmt.Sprintf("%s x%d", label, line.Qty))
		items = append(items, CreateOrderLineItem{
			VariantID: line.SourceVar, Quantity: line.Qty, Title: line.Title, Price: line.Price, SKU: line.SKU,
		})
		fulfill = append(fulfill, FulfillLine{VariantID: line.SourceVar, Quantity: line.Qty})
	}
	action := OrderForwardAction{
		DestinationShopID: destID,
		DestOrderID:       destOrderID,
		DestOrderName:     dest.Name,
		SourceOrderID:     originalID,
		SourceOrderName:   original.Name,
		Action:            "partial",
		Reason:            fmt.Sprintf("transfer %s as one new order; fulfill those items on original ffhead order %s", strings.Join(labels, ", "), original.Name),
	}
	res.Partial++
	res.Planned++
	if dryRun {
		action.Reason += "; dry_run"
		res.Actions = append(res.Actions, action)
		return
	}
	note := fmt.Sprintf("Syncio partial forward of %s from dest order %s (%s). Fulfillment of these items is written on original ffhead order %s (%s).",
		strings.Join(labels, ", "), dest.Name, destOrderID, original.Name, originalID)
	created, err := e.Shopify.CreateOrder(ctx, conn.SourceShopID, CreateOrderInput{
		Email: dest.Email, FinancialStatus: "paid", Note: note, Tags: "syncio,partial",
		InventoryBehaviour: "decrement_ignoring_policy",
		LineItems:          items,
		ShippingAddress:    dest.ShippingAddress,
		BillingAddress:     dest.BillingAddress,
		NoteAttributes: []NoteAttribute{
			{Name: "syncio_dest_order_id", Value: destOrderID},
			{Name: "syncio_dest_order_name", Value: dest.Name},
			{Name: "syncio_dest_shop_id", Value: destID},
			{Name: "syncio_connection_id", Value: conn.ID},
			{Name: partialOriginalNote, Value: originalID},
			{Name: "syncio_original_source_order_name", Value: original.Name},
		},
	})
	if err != nil {
		action.Action = "blocked"
		action.Reason = err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}
	createdID := strconv.FormatInt(created.ID, 10)
	action.SourceOrderID = createdID
	action.SourceOrderName = created.Name
	if err := e.Shopify.FulfillOrderLines(ctx, conn.SourceShopID, original.ID, fulfill); err != nil {
		action.Action = "blocked"
		action.Reason = "created partial order " + createdID + " but fulfillment on original ffhead order " + originalID + " failed: " + err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		_ = e.savePartialFulfillments(conn, destID, dest, original, existing, recorded, ready, created, false)
		return
	}
	if err := e.savePartialFulfillments(conn, destID, dest, original, existing, recorded, ready, created, true); err != nil {
		action.Action = "blocked"
		action.Reason = "fulfilled original ffhead order " + originalID + " but the local record failed: " + err.Error()
		res.Blocked++
		res.Actions = append(res.Actions, action)
		return
	}
	action.Reason = fmt.Sprintf("transferred %s as %s; fulfilled those items on original ffhead order %s (%s)", strings.Join(labels, ", "), created.Name, original.Name, originalID)
	res.Applied++
	res.Actions = append(res.Actions, action)
}

func (e *Engine) retryPartialFulfillment(ctx context.Context, conn Connection, destID string, dest, original ShopifyOrder, existing *OrderMapping, recorded *[]partialFulfillment, dryRun bool, res *OrderForwardResult) error {
	var pending []FulfillLine
	for _, rec := range *recorded {
		if rec.Fulfilled || rec.SourceVariantID == 0 || rec.Quantity <= 0 {
			continue
		}
		pending = append(pending, FulfillLine{VariantID: rec.SourceVariantID, Quantity: rec.Quantity})
	}
	if len(pending) == 0 || dryRun {
		return nil
	}
	if err := e.Shopify.FulfillOrderLines(ctx, conn.SourceShopID, original.ID, pending); err != nil {
		return err
	}
	next := append([]partialFulfillment{}, (*recorded)...)
	for i := range next {
		if !next[i].Fulfilled && next[i].SourceVariantID != 0 {
			next[i].Fulfilled = true
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	row := *existing
	row.PartialFulfillments = string(raw)
	saved, err := e.Store.UpsertOrderMapping(row)
	if err != nil {
		return err
	}
	*existing = saved
	*recorded = next
	res.Actions = append(res.Actions, OrderForwardAction{
		DestinationShopID: destID,
		DestOrderID:       strconv.FormatInt(dest.ID, 10),
		DestOrderName:     dest.Name,
		SourceOrderID:     strconv.FormatInt(original.ID, 10),
		SourceOrderName:   original.Name,
		Action:            "partial",
		Reason:            fmt.Sprintf("fulfilled %d pending item(s) on original ffhead order %s", len(pending), original.Name),
	})
	res.Applied++
	return nil
}

func (e *Engine) savePartialFulfillments(conn Connection, destID string, dest, original ShopifyOrder, existing *OrderMapping, recorded *[]partialFulfillment, lines []missingLine, created *ShopifyOrder, fulfilled bool) error {
	next := append([]partialFulfillment{}, *recorded...)
	createdID := ""
	createdName := ""
	if created != nil {
		createdID = strconv.FormatInt(created.ID, 10)
		createdName = created.Name
	}
	originalID := strconv.FormatInt(original.ID, 10)
	for _, line := range lines {
		next = append(next, partialFulfillment{
			SKU:                    line.SKU,
			Title:                  line.Title,
			Quantity:               line.Qty,
			OriginalSourceOrderID:  originalID,
			PartialSourceOrderID:   createdID,
			PartialSourceOrderName: createdName,
			SourceVariantID:        line.SourceVar,
			Fulfilled:              fulfilled,
		})
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	row := *existing
	if row.ConnectionID == "" {
		row = OrderMapping{
			ConnectionID: conn.ID, DestinationShopID: destID,
			DestOrderID: strconv.FormatInt(dest.ID, 10), DestOrderName: dest.Name,
			SourceOrderID: originalID, SourceOrderName: original.Name,
		}
	}
	if row.SourceOrderID == "" {
		row.SourceOrderID = originalID
		row.SourceOrderName = original.Name
	}
	row.PartialFulfillments = string(raw)
	saved, err := e.Store.UpsertOrderMapping(row)
	if err != nil {
		return err
	}
	*existing = saved
	*recorded = next
	return nil
}

func originalFfheadOrder(sourceOrders []ShopifyOrder, mapping OrderMapping, dest ShopifyOrder) (ShopifyOrder, bool) {
	byID := map[string]ShopifyOrder{}
	for _, o := range sourceOrders {
		if o.ID == 0 || isPartialFollowUp(o) {
			continue
		}
		byID[strconv.FormatInt(o.ID, 10)] = o
	}
	if mapping.SourceOrderID != "" {
		if src, ok := byID[mapping.SourceOrderID]; ok {
			return src, true
		}
	}
	destID := strconv.FormatInt(dest.ID, 10)
	for _, o := range sourceOrders {
		if o.ID == 0 || isPartialFollowUp(o) {
			continue
		}
		if noteValue(o, "syncio_dest_order_id") == destID {
			return o, true
		}
	}
	if key := orderNumberKey(dest.Name); key != "" {
		if src, ok := indexOrdersByNumberTag(sourceOrders)[key]; ok && src.ID != 0 {
			return src, true
		}
	}
	return ShopifyOrder{}, false
}

func missingOrderLines(dest, original ShopifyOrder, sourceOrders []ShopifyOrder, recorded []partialFulfillment, variantMap map[string]string, conn Connection, destID string, vendorByVariant map[int64]string) []missingLine {
	have := coveredLineQty(original, sourceOrders, recorded)
	type acc struct {
		line missingLine
	}
	want := map[string]*acc{}
	var order []string
	for _, li := range dest.LineItems {
		if vendorByVariant != nil && !destinationOwnsProduct(conn, destID, vendorByVariant[li.VariantID]) {
			continue
		}
		key, label := lineSyncKey(li)
		if key == "" {
			continue
		}
		cur := want[key]
		if cur == nil {
			order = append(order, key)
			cur = &acc{line: missingLine{SKU: strings.TrimSpace(li.SKU), Title: firstNonEmpty(li.Title, label), Price: li.Price}}
			want[key] = cur
		}
		cur.line.Qty += lineQty(li)
		if cur.line.DestVariant == 0 {
			cur.line.DestVariant = li.VariantID
		}
		if cur.line.Title == "" {
			cur.line.Title = li.Title
		}
		if cur.line.Price == "" {
			cur.line.Price = li.Price
		}
	}
	var missing []missingLine
	for _, key := range order {
		cur := want[key]
		short := cur.line.Qty - have[key]
		if short <= 0 {
			continue
		}
		cur.line.Qty = short
		if cur.line.DestVariant != 0 {
			if src, ok := variantMap[strconv.FormatInt(cur.line.DestVariant, 10)]; ok {
				id, err := strconv.ParseInt(src, 10, 64)
				if err == nil {
					cur.line.SourceVar = id
				}
			}
		}
		missing = append(missing, cur.line)
	}
	return missing
}

func coveredLineQty(original ShopifyOrder, sourceOrders []ShopifyOrder, recorded []partialFulfillment) map[string]int32 {
	have := map[string]int32{}
	add := func(lines []ShopifyLineItem) {
		for _, li := range lines {
			key, _ := lineSyncKey(li)
			if key == "" {
				continue
			}
			have[key] += lineQty(li)
		}
	}
	add(original.LineItems)
	seen := map[int64]struct{}{}
	if original.ID != 0 {
		seen[original.ID] = struct{}{}
	}
	origID := strconv.FormatInt(original.ID, 10)
	for _, o := range sourceOrders {
		if o.ID == 0 {
			continue
		}
		if _, ok := seen[o.ID]; ok {
			continue
		}
		if noteValue(o, partialOriginalNote) != origID {
			continue
		}
		seen[o.ID] = struct{}{}
		add(o.LineItems)
	}
	for _, rec := range recorded {
		if rec.OriginalSourceOrderID != origID || rec.Quantity <= 0 {
			continue
		}
		id, err := strconv.ParseInt(rec.PartialSourceOrderID, 10, 64)
		if err == nil && id != 0 {
			if _, ok := seen[id]; ok {
				continue
			}
		}
		key, _ := lineSyncKey(ShopifyLineItem{SKU: rec.SKU, Title: rec.Title})
		if key == "" {
			continue
		}
		have[key] += rec.Quantity
	}
	return have
}

func lineSyncKey(li ShopifyLineItem) (key, label string) {
	sku := strings.TrimSpace(li.SKU)
	if sku != "" {
		return "sku:" + strings.ToLower(sku), sku
	}
	title := strings.TrimSpace(li.Title)
	if title != "" {
		return "title:" + strings.ToLower(title), title
	}
	if li.VariantID != 0 {
		id := strconv.FormatInt(li.VariantID, 10)
		return "variant:" + id, "variant " + id
	}
	return "", ""
}

func lineQty(li ShopifyLineItem) int32 {
	if li.Quantity <= 0 {
		return 1
	}
	return li.Quantity
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parsePartialFulfillments(raw string) ([]partialFulfillment, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out []partialFulfillment
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}
