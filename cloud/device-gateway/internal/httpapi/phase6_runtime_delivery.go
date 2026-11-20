package httpapi

import (
	"context"

	"device-gateway/internal/phase6"
)

// Normal event handling can advance ahead of an unresolved effect. This cap
// bounds replay bookkeeping; reaching it applies explicit receipt backpressure.
const phase6PendingRuntimeDeliveryLimit = 128

type phase6PendingRuntimeDelivery struct {
	turn     phase6.RuntimeTurn
	sequence uint64
	receipt  *phase6.RuntimeDeliveryReceipt
}

func flushPhase6RuntimeDeliveryPrefix(ctx context.Context, pending *[]phase6PendingRuntimeDelivery, wait bool, checkpoint func(phase6.RuntimeTurn, uint64) error) error {
	completed := 0
	var completionErr error
	for _, item := range *pending {
		ready, err := item.receipt.Result(ctx, wait)
		if err != nil {
			completionErr = err
			break
		}
		if !ready {
			break
		}
		completed++
	}
	if completed > 0 {
		last := (*pending)[completed-1]
		if err := checkpoint(last.turn, last.sequence); err != nil {
			return err
		}
		copy(*pending, (*pending)[completed:])
		clear((*pending)[len(*pending)-completed:])
		*pending = (*pending)[:len(*pending)-completed]
	}
	return completionErr
}
