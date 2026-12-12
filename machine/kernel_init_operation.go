package machine

import "math"

// RegisterKernelInitOperation connects typed RequestInit submissions to the
// kernel's input_int handler. PCB allocation and bootstrap mapping remain ASM
// responsibilities.
func (m *Machine) RegisterKernelInitOperation() {
	m.RegisterControlOperation(RequestInit, kernelInitOperation{})
}

type kernelInitOperation struct{}

func (kernelInitOperation) Start(tx *ControlTransaction) {
	m := tx.m
	request := tx.Request()
	if request.Kind != RequestInit {
		publishInitIngressFailure(tx, request)
		return
	}

	base := ControlRequestOffset
	valid := m.controlWordLocked(base + RequestValidTokenOffset)
	ack := m.controlWordLocked(base + RequestAckTokenOffset)
	if valid != ack || valid == math.MaxUint32 {
		// A stale or exhausted ingress slot cannot be overwritten. Complete the
		// transaction through the independent result/event mailboxes instead.
		publishInitIngressFailure(tx, request)
		return
	}

	m.putControlWordLocked(base+RequestKindOffset, uint32(RequestInit))
	m.putControlWordLocked(base+RequestImageIDOffset, uint32(request.ImageID))
	m.putControlWordLocked(base+RequestPIDOffset, 0)
	m.putControlWordLocked(base+RequestFlagsOffset, 0)
	m.putControlWordLocked(base+RequestIDOffset, uint32(request.RequestID))
	m.putControlWordLocked(base+RequestReservedOffset, 0)
	m.putControlWordLocked(base+RequestValidTokenOffset, valid+1)

	// serviceControlFIFOLocked runs Start at a safe point with m.mu held. Raise
	// the same input exception as the legacy ingress; input_int distinguishes
	// the typed request by its mailbox token and kind.
	m.exception(inputInt)
}

func publishInitIngressFailure(tx *ControlTransaction, request ControlRequest) {
	eventErr := tx.PublishEventLocked(ControlEvent{
		Kind:    EventInitFailed,
		Reason:  ReasonInvalidLayout,
		PID:     math.MaxUint32,
		ImageID: request.ImageID,
	})
	resultErr := tx.PublishResultLocked(ControlResult{
		Kind:    ResultInitFailed,
		Reason:  ReasonInvalidLayout,
		PID:     math.MaxUint32,
		ImageID: request.ImageID,
	})
	// Admission reserves both output slots. Errors here mean the shared
	// protocol state violated the CPU owner's safe-point guarantees; there is
	// no further safe publication path from this operation.
	_ = eventErr
	_ = resultErr
}
