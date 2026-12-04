package syncio

import "time"

const (
	// ConflictSourceWins copies the source available quantity onto the destination.
	ConflictSourceWins = "source_wins"
	// ConflictDestWins copies the destination available quantity onto the source.
	ConflictDestWins = "dest_wins"
	// ConflictNewest is the default. The side with the later observed change wins.
	// Equal timestamps do not overwrite. See manifest column govel_syncio_connection.conflict_policy.
	ConflictNewest        = "newest"
	DefaultConflictPolicy = ConflictNewest
)

func normalizeConflictPolicy(p string) string {
	switch p {
	case ConflictSourceWins, ConflictDestWins, ConflictNewest:
		return p
	default:
		return DefaultConflictPolicy
	}
}

type inventoryWrite struct {
	Side   string // "source" or "dest"; empty when Skip
	Qty    int32
	Reason string
	Skip   bool
}

// planInventoryWrite chooses which shop to set. Direction decides the leg.
// two_way uses ConflictPolicy. newest never overwrites when it cannot tell which side changed later.
func planInventoryWrite(direction, policy string, srcQty, destQty int32, srcAt, destAt time.Time, srcKnown, destKnown bool) inventoryWrite {
	if srcQty < 0 {
		srcQty = 0
	}
	if destQty < 0 {
		destQty = 0
	}
	switch direction {
	case "source_to_dest":
		if srcQty == destQty {
			return inventoryWrite{Skip: true, Reason: "already in sync"}
		}
		return inventoryWrite{Side: "dest", Qty: srcQty, Reason: "source_to_dest"}
	case "dest_to_source":
		if srcQty == destQty {
			return inventoryWrite{Skip: true, Reason: "already in sync"}
		}
		return inventoryWrite{Side: "source", Qty: destQty, Reason: "dest_to_source"}
	case "two_way":
		if srcQty == destQty {
			return inventoryWrite{Skip: true, Reason: "already in sync"}
		}
		switch normalizeConflictPolicy(policy) {
		case ConflictSourceWins:
			return inventoryWrite{Side: "dest", Qty: srcQty, Reason: "two_way conflict_policy source_wins"}
		case ConflictDestWins:
			return inventoryWrite{Side: "source", Qty: destQty, Reason: "two_way conflict_policy dest_wins"}
		default:
			if !srcKnown || !destKnown {
				return inventoryWrite{Skip: true, Reason: "newest: baseline stored; waiting for a later change on one side"}
			}
			if srcAt.After(destAt) {
				return inventoryWrite{Side: "dest", Qty: srcQty, Reason: "two_way conflict_policy newest: source is newer"}
			}
			if destAt.After(srcAt) {
				return inventoryWrite{Side: "source", Qty: destQty, Reason: "two_way conflict_policy newest: destination is newer"}
			}
			return inventoryWrite{Skip: true, Reason: "newest: equal timestamps, no silent overwrite"}
		}
	default:
		return inventoryWrite{Skip: true, Reason: "unknown inventory_direction " + direction}
	}
}

// observeChange reports when the current quantity was last known to change.
// Shopify updated_at wins. Otherwise a difference from the stored snapshot is "now".
// The first sight of a quantity (no snapshot, no updated_at) is unknown so newest can store a baseline.
func observeChange(current int32, last *int32, lastAt *time.Time, shopifyAt time.Time, hasShopify bool, now time.Time) (time.Time, bool) {
	if hasShopify {
		return shopifyAt, true
	}
	if last == nil || lastAt == nil {
		return time.Time{}, false
	}
	if *last != current {
		return now, true
	}
	return lastAt.UTC(), true
}
