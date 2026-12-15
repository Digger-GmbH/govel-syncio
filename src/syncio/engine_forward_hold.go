package syncio

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "time/tzdata"
)

const defaultTransferWindowTZ = "Europe/Berlin"

func normalizeDestinations(c Connection) (Connection, error) {
	if len(c.Destinations) == 0 {
		for _, id := range c.DestinationShopIDs {
			c.Destinations = append(c.Destinations, Destination{ShopID: id})
		}
	}
	ids := make([]string, 0, len(c.Destinations))
	seen := map[string]struct{}{}
	for i, d := range c.Destinations {
		d.ShopID = strings.TrimSpace(d.ShopID)
		if d.ShopID == "" {
			return c, fmt.Errorf("destination shop_id required")
		}
		if _, ok := seen[d.ShopID]; ok {
			return c, fmt.Errorf("duplicate destination %s", d.ShopID)
		}
		seen[d.ShopID] = struct{}{}
		if d.ForwardDelayMinutes < 0 {
			return c, fmt.Errorf("forward_delay_minutes must be >= 0")
		}
		start := strings.TrimSpace(d.TransferWindowStart)
		end := strings.TrimSpace(d.TransferWindowEnd)
		if (start == "") != (end == "") {
			return c, fmt.Errorf("transfer window needs both a start and an end")
		}
		if start != "" {
			if _, err := parseClock(start); err != nil {
				return c, fmt.Errorf("transfer_window_start: %w", err)
			}
			if _, err := parseClock(end); err != nil {
				return c, fmt.Errorf("transfer_window_end: %w", err)
			}
			if start == end {
				return c, fmt.Errorf("transfer window start and end must differ")
			}
			tz := strings.TrimSpace(d.TransferWindowTZ)
			if tz == "" {
				tz = defaultTransferWindowTZ
			}
			if _, err := time.LoadLocation(tz); err != nil {
				return c, fmt.Errorf("transfer_window_tz: %w", err)
			}
			d.TransferWindowTZ = tz
		} else {
			d.TransferWindowTZ = ""
		}
		d.TransferWindowStart = start
		d.TransferWindowEnd = end
		c.Destinations[i] = d
		ids = append(ids, d.ShopID)
	}
	if len(ids) > 0 || len(c.Destinations) > 0 {
		c.DestinationShopIDs = ids
	}
	return c, nil
}

func destinationSettings(c Connection, shopID string) Destination {
	for _, d := range c.Destinations {
		if d.ShopID == shopID {
			return d
		}
	}
	return Destination{ShopID: shopID}
}

func parseClock(v string) (int, error) {
	parts := strings.Split(v, ":")
	if len(parts) != 2 {
		return 0, fmt.Errorf("want HH:MM, got %q", v)
	}
	hour, errH := strconv.Atoi(parts[0])
	minute, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, fmt.Errorf("want HH:MM, got %q", v)
	}
	return hour*60 + minute, nil
}

func clockInside(nowMin, start, end int) bool {
	if start < end {
		return nowMin >= start && nowMin <= end
	}
	return nowMin >= start || nowMin <= end
}

func orderPaidAt(o ShopifyOrder) (time.Time, bool) {
	if t, ok := parseShopifyTime(o.ProcessedAt); ok {
		return t, true
	}
	return parseShopifyTime(o.CreatedAt)
}

func orderCancelled(o ShopifyOrder) bool {
	if strings.TrimSpace(o.CancelReason) != "" || strings.TrimSpace(o.CancelledAt) != "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(o.FinancialStatus), "voided")
}

// forwardHoldReason is empty when the order may be forwarded now.
// A delay waits from the paid time. A window waits until warehouse hours even after the delay.
func forwardHoldReason(now time.Time, order ShopifyOrder, dest Destination) string {
	if orderCancelled(order) {
		return "cancelled"
	}
	if dest.ForwardDelayMinutes > 0 {
		paid, ok := orderPaidAt(order)
		if !ok {
			return "paid time unknown"
		}
		ready := paid.Add(time.Duration(dest.ForwardDelayMinutes) * time.Minute)
		if now.Before(ready) {
			return fmt.Sprintf("waiting %d minutes after paid", dest.ForwardDelayMinutes)
		}
	}
	if dest.TransferWindowStart == "" && dest.TransferWindowEnd == "" {
		return ""
	}
	tz := strings.TrimSpace(dest.TransferWindowTZ)
	if tz == "" {
		tz = defaultTransferWindowTZ
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "transfer window timezone: " + err.Error()
	}
	start, err := parseClock(dest.TransferWindowStart)
	if err != nil {
		return "transfer window start: " + err.Error()
	}
	end, err := parseClock(dest.TransferWindowEnd)
	if err != nil {
		return "transfer window end: " + err.Error()
	}
	local := now.In(loc)
	if !clockInside(local.Hour()*60+local.Minute(), start, end) {
		return fmt.Sprintf("outside transfer window %s-%s %s", dest.TransferWindowStart, dest.TransferWindowEnd, tz)
	}
	return ""
}
