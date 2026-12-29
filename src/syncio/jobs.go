package syncio

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

func (e *Engine) blockSync() error {
	if e == nil || strings.TrimSpace(e.SyncDisabled) == "" {
		return nil
	}
	if e.SyncDisabled == ErrDatabaseNotConfigured.Error() {
		return ErrDatabaseNotConfigured
	}
	return errors.New(e.SyncDisabled)
}

func (e *Engine) recordJob(connectionID, kind string, dryRun bool, runErr error, blocked int32, cursor, blockedDetail string) {
	if dryRun || e == nil || e.Store == nil || connectionID == "" {
		return
	}
	if _, ok := e.Store.Get(connectionID); !ok {
		return
	}
	now := time.Now().UTC()
	cur := SyncCursor{ConnectionID: connectionID, JobKind: kind, LastStartedAt: &now}
	if prev, ok := e.Store.GetCursor(connectionID, kind); ok {
		cur.LastSuccessAt = prev.LastSuccessAt
	}
	switch {
	case runErr != nil:
		cur.Status = "error"
		cur.LastError = runErr.Error()
		if cursor != "" {
			cur.Cursor = cursor
		} else {
			cur.Cursor = "failed"
		}
	case blocked > 0:
		cur.Status = "error"
		cur.LastError = fmt.Sprintf("%d item(s) blocked", blocked)
		if strings.TrimSpace(blockedDetail) != "" {
			cur.LastError = strings.TrimSpace(blockedDetail)
		}
		cur.Cursor = "complete_with_blocks"
	default:
		cur.Status = "ok"
		cur.LastError = ""
		cur.Cursor = "complete"
		cur.LastSuccessAt = &now
	}
	if _, err := e.Store.UpsertCursor(cur); err != nil {
		log.Printf("syncio cursor save connection=%s kind=%s: %v", connectionID, kind, err)
		return
	}
	log.Printf("syncio job connection=%s kind=%s status=%s cursor=%s last_error=%s", connectionID, kind, cur.Status, cur.Cursor, cur.LastError)
}

func (e *Engine) logInventoryJob(connectionID string, dryRun bool, runErr error, res *InventoryResult) {
	if e == nil || connectionID == "" {
		return
	}
	applied, skipped, blocked, mismatch := int32(0), int32(0), int32(0), int32(0)
	source := ""
	if res != nil {
		applied = res.Applied
		skipped = res.Skipped
		blocked = res.Blocked
		mismatch = res.UnappliedMismatch
		source = res.LevelsSource
	}
	status := "ok"
	switch {
	case runErr != nil:
		status = "error"
	case blocked > 0:
		status = "error"
	}
	log.Printf("syncio job connection=%s kind=inventory status=%s applied=%d skipped=%d blocked=%d levels_source=%s unapplied_mismatch=%d dry_run=%t",
		connectionID, status, applied, skipped, blocked, source, mismatch, dryRun)
}

// ScheduledReport is one connection's pass inside RunScheduled.
type ScheduledReport struct {
	ConnectionID string
	Inventory    string
	Products     string
	Orders       string
	Fulfillments string
}

// RunScheduled runs inventory, product, order, and tracking sync for every enabled connection.
// The process ticker and POST /api/jobs/scheduled both call this. It is not an on-demand-only RPC.
func (e *Engine) RunScheduled(ctx context.Context) []ScheduledReport {
	if e == nil || e.Store == nil {
		return nil
	}
	if err := e.blockSync(); err != nil {
		log.Printf("scheduled sync skipped: %v", err)
		return nil
	}
	var out []ScheduledReport
	for _, c := range e.Store.List() {
		if !c.Enabled {
			continue
		}
		rep := ScheduledReport{ConnectionID: c.ID}
		if c.InventorySyncEnabled {
			res, err := e.SyncInventory(ctx, c.ID, false)
			rep.Inventory = summarize(res, err)
		}
		if c.ProductSyncEnabled {
			res, err := e.SyncProducts(ctx, c.ID, false)
			rep.Products = summarize(res, err)
		}
		if c.OrderForwardingEnabled {
			ores, err := e.ForwardOrders(ctx, c.ID, false)
			rep.Orders = summarize(ores, err)
			fres, err := e.SyncFulfillments(ctx, c.ID, false)
			rep.Fulfillments = summarize(fres, err)
		}
		out = append(out, rep)
	}
	return out
}

func summarize(res any, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	switch v := res.(type) {
	case *InventoryResult:
		if v == nil {
			return "ok"
		}
		return fmt.Sprintf("applied=%d blocked=%d", v.Applied, v.Blocked)
	case *ProductSyncResult:
		if v == nil {
			return "ok"
		}
		return fmt.Sprintf("applied=%d blocked=%d", v.Applied, v.Blocked)
	case *OrderForwardResult:
		if v == nil {
			return "ok"
		}
		return fmt.Sprintf("applied=%d blocked=%d", v.Applied, v.Blocked)
	case *FulfillmentSyncResult:
		if v == nil {
			return "ok"
		}
		return fmt.Sprintf("applied=%d blocked=%d", v.Applied, v.Blocked)
	default:
		return "ok"
	}
}

// HandleShopifyWebhook runs inventory sync for inventory topics and order forward for order topics.
// shopID is the govel shop id the host resolved; the payload is not trusted for identity.
func (e *Engine) HandleShopifyWebhook(ctx context.Context, topic, shopID string) (int, error) {
	if e == nil || e.Store == nil {
		return 0, fmt.Errorf("engine not configured")
	}
	if err := e.blockSync(); err != nil {
		return 0, err
	}
	topic = strings.ToLower(strings.TrimSpace(topic))
	if shopID == "" {
		return 0, fmt.Errorf("govel_shop_id required")
	}
	n := 0
	var first error
	for _, c := range e.Store.List() {
		if !c.Enabled || !shopInvolved(c, shopID) {
			continue
		}
		switch {
		case strings.Contains(topic, "inventory"):
			if !c.InventorySyncEnabled {
				continue
			}
			if _, err := e.SyncInventory(ctx, c.ID, false); err != nil && first == nil {
				first = err
			}
			n++
		case strings.Contains(topic, "order"):
			if !c.OrderForwardingEnabled {
				continue
			}
			if _, err := e.ForwardOrders(ctx, c.ID, false); err != nil && first == nil {
				first = err
			}
			n++
		default:
			return 0, fmt.Errorf("unsupported webhook topic %q", topic)
		}
	}
	return n, first
}

func shopInvolved(c Connection, shopID string) bool {
	if c.SourceShopID == shopID {
		return true
	}
	for _, d := range c.DestinationShopIDs {
		if d == shopID {
			return true
		}
	}
	return false
}
