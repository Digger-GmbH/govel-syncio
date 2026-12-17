package syncio

import (
	"context"
	"fmt"
	"strings"
)

// freiWildFfheadPath is the Frei Wild destination to ffhead source order path.
// Shop ids are not hardcoded. The shop list supplies the myshopify hosts.
func freiWildFfheadPath(hosts map[string]string, sourceShopID, destShopID string) bool {
	if hosts == nil {
		return false
	}
	source := hosts[sourceShopID]
	dest := hosts[destShopID]
	return source == "ffhead.myshopify.com" && strings.HasPrefix(dest, "frei-wild-shop")
}

// orderIsOnHold is true when the destination order or one of its fulfillment
// orders is on hold. A missing holds endpoint falls back to the order field,
// so a syncio deploy does not treat every order as held.
func (e *Engine) orderIsOnHold(ctx context.Context, destShopID string, order ShopifyOrder) bool {
	field := strings.EqualFold(strings.TrimSpace(order.FulfillmentStatus), "on_hold")
	if e == nil || e.Shopify == nil || order.ID == 0 {
		return field
	}
	state, err := e.Shopify.ListOrderHolds(ctx, destShopID, order.ID)
	if err != nil {
		return field
	}
	return field || state.OnHold
}

// everyForwardableLineInStock is true only when each line's warehouse available
// quantity covers the ordered quantity. Unknown stock is short.
func everyForwardableLineInStock(levels map[int64]inventoryLevel, lines []CreateOrderLineItem) bool {
	if len(lines) == 0 {
		return false
	}
	for _, li := range lines {
		qty := li.Quantity
		if qty <= 0 {
			qty = 1
		}
		lv, ok := levels[li.VariantID]
		if !ok || lv.Available < qty {
			return false
		}
	}
	return true
}

// holdReleaseDecision says whether an on-hold order may continue into the
// forward path. Release happens only when every forwardable line has stock,
// and only on the Frei Wild to ffhead path. A dry run does not release.
// The order is forwarded only after a release that clears at least one hold.
func (e *Engine) holdReleaseDecision(ctx context.Context, conn Connection, destID string, hosts map[string]string, order ShopifyOrder, levels map[int64]inventoryLevel, lines []CreateOrderLineItem, stockErr error, dryRun bool) (proceed bool, reason string) {
	if !e.orderIsOnHold(ctx, destID, order) {
		return true, ""
	}
	if stockErr != nil || !everyForwardableLineInStock(levels, lines) {
		if stockErr != nil {
			return false, "on hold; warehouse stock unknown"
		}
		return false, "on hold; not every line has stock"
	}
	if !freiWildFfheadPath(hosts, conn.SourceShopID, destID) {
		return false, "on hold"
	}
	if dryRun {
		return false, "on hold; every line has stock; would release"
	}
	if e == nil || e.Shopify == nil {
		return false, "on hold; release failed"
	}
	released, err := e.Shopify.ReleaseOrderHold(ctx, destID, order.ID)
	if err != nil {
		return false, "on hold; release failed: " + err.Error()
	}
	if released == 0 {
		return false, "on hold; release failed"
	}
	return true, fmt.Sprintf("released %d fulfillment hold(s)", released)
}
