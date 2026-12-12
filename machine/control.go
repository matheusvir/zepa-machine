package machine

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"sync"
)

// Host control FIFO and persistent control results (F2-13).
//
// Host code submits typed requests with Submit. The CPU owner admits them one
// at a time, in FIFO order, at safe points; the admitted request is the single
// control transaction in service until a result carrying its RequestID is
// captured. Process services are registered through ControlOperation; this
// file provides the FIFO and publication infrastructure.
//
// After every instruction the CPU owner captures the result and event
// mailboxes: a record whose valid token differs from its ack is copied into a
// bounded host store and the ack is written, so a record survives PCB removal
// or reuse. Host readers then consume the store through ReadResult/AckResult
// and ReadEvent/AckEvent, which never touch guest RAM. Each ack wakes the CPU
// owner, so a record left in its mailbox by a full store is captured, and the
// FIFO resumes, even while the CPU is stopped (OSTEP ch. 30: the consumer
// signals the producer after get; xv6 piperead calls wakeup(&pi->nwrite)).
//
// The design follows io_uring: Submit is the submission queue (RequestID plays
// the role of user_data), the host store is the completion queue, and a
// reader acknowledges explicitly, like io_uring_cqe_seen. As with
// IORING_FEAT_NODROP, a full store never drops a record: admission stops
// until there is room for one operation's records, and a record that does not
// fit stays unacknowledged in its mailbox, which is the contract's kernel
// backpressure path.
//
// Lock order: m.mu, then m.control.mu. Code holding m.control.mu never takes
// m.mu, and no lock is held while waiting for the CPU, a reader, or an
// operation's off-lock work (OSTEP ch. 32, lock ordering).

const (
	// ControlQueueCapacity bounds the request FIFO. Submit rejects instead of
	// blocking, as kfifo_in does in Linux.
	ControlQueueCapacity = 8
	// One admitted operation produces at most one terminal result and two
	// events (exec-started plus one terminal event). Admission reserves room
	// for all of them. Exec records published outside the FIFO may use that
	// room first; the operation's records then wait in their mailboxes until
	// a reader acks, and none is dropped.
	controlResultsPerOperation = 1
	controlEventsPerOperation  = 2

	// ControlResultStoreCapacity and ControlEventStoreCapacity bound the
	// host store of captured records that readers have not acknowledged.
	// They hold the records of one full FIFO, as io_uring sizes its
	// completion queue from the submission queue (twice its entries by
	// default): a full FIFO completes even with no reader.
	ControlResultStoreCapacity = ControlQueueCapacity * controlResultsPerOperation
	ControlEventStoreCapacity  = ControlQueueCapacity * controlEventsPerOperation
)

var (
	// ErrControlQueueFull reports that the request FIFO is at capacity.
	ErrControlQueueFull = errors.New("machine: control request queue full")
	// ErrControlUnknownKind reports a request kind with no registered operation.
	ErrControlUnknownKind = errors.New("machine: no control operation for request kind")
	// ErrControlInvalidRequest reports nonzero v1 flags or preset protocol
	// fields (RequestID, tokens) that only the control layer may assign.
	ErrControlInvalidRequest = errors.New("machine: invalid control request")
	// ErrControlRequestIDsExhausted reports that every RequestID was used.
	// IDs are never recycled, so the session cannot accept more requests.
	ErrControlRequestIDsExhausted = errors.New("machine: control request IDs exhausted")
	// ErrControlAckMismatch reports an ack that does not name the oldest
	// unacknowledged record of that stream.
	ErrControlAckMismatch = errors.New("machine: ack does not match oldest unacknowledged record")
	// ErrControlTransactionClosed reports a continuation for a transaction
	// that is no longer in service.
	ErrControlTransactionClosed = errors.New("machine: control transaction no longer in service")
	// ErrControlContinuationPending reports a second continuation scheduled
	// before the CPU owner ran the first one.
	ErrControlContinuationPending = errors.New("machine: control continuation already pending")
	// ErrControlProtocolInactive reports a mailbox write attempted before the
	// host bootstrap is published.
	ErrControlProtocolInactive = errors.New("machine: control protocol inactive")
	// ErrControlTokenExhausted reports a slot whose token would wrap to zero.
	ErrControlTokenExhausted = errors.New("machine: publication token exhausted")
)

// ControlOperation services one admitted request kind. Start runs on the CPU
// owner at a safe point with m.mu held. It may finish synchronously by
// publishing the request's result, or it may start off-lock work and schedule
// the next phase with ControlTransaction.Continue. Either way the transaction
// stays in service, and no later request is admitted, until a result with its
// RequestID is captured. Start must not block.
type ControlOperation interface {
	Start(tx *ControlTransaction)
}

// ControlTransaction is the single admitted request in service.
type ControlTransaction struct {
	m       *Machine
	request ControlRequest
	// next is the pending continuation, guarded by m.control.mu.
	next func(*ControlTransaction)
}

// Request returns a copy of the admitted request, including its RequestID.
func (tx *ControlTransaction) Request() ControlRequest { return tx.request }

// Continue schedules step to run on the CPU owner, with m.mu held, at the
// next instruction boundary outside a handler. It may be called from any
// goroutine without locks, typically when off-lock work such as assembly
// finishes. This is the completion half of interrupt-driven I/O (OSTEP ch. 36;
// Linux complete()): the CPU keeps running while the work is in progress.
func (tx *ControlTransaction) Continue(step func(*ControlTransaction)) error {
	c := &tx.m.control
	c.mu.Lock()
	if c.active != tx {
		c.mu.Unlock()
		return ErrControlTransactionClosed
	}
	if tx.next != nil {
		c.mu.Unlock()
		return ErrControlContinuationPending
	}
	tx.next = step
	c.mu.Unlock()
	tx.m.wakeControl()
	return nil
}

// PublishResultLocked writes the transaction's terminal result into the result
// mailbox, storing the valid token last. Capture then records it and ends the
// transaction. Host-serviced operations (load) use it; kernel-serviced ones
// publish from ASM instead. The caller must hold m.mu (Start or a
// continuation). It returns a *BusySlotError if the previous result is still
// unacknowledged.
func (tx *ControlTransaction) PublishResultLocked(result ControlResult) error {
	m := tx.m
	if !m.controlProtocolActiveLocked() {
		return ErrControlProtocolInactive
	}
	base := ControlResultOffset
	valid := m.controlWordLocked(base + ResultValidTokenOffset)
	ack := m.controlWordLocked(base + ResultAckTokenOffset)
	if valid != ack {
		return &BusySlotError{Slot: "result", Token: PublicationToken(valid)}
	}
	if valid == math.MaxUint32 {
		return ErrControlTokenExhausted
	}
	m.putControlWordLocked(base+ResultKindOffset, uint32(result.Kind))
	m.putControlWordLocked(base+ResultReasonOffset, uint32(result.Reason))
	m.putControlWordLocked(base+ResultPIDOffset, result.PID)
	m.putControlWordLocked(base+ResultImageIDOffset, uint32(result.ImageID))
	m.putControlWordLocked(base+ResultRequestIDOffset, uint32(tx.request.RequestID))
	m.putControlWordLocked(base+ResultTerminationCodeOffset, result.TerminationCode)
	m.putControlWordLocked(base+ResultValidTokenOffset, valid+1)
	return nil
}

// PublishEventLocked writes one event for this transaction, storing its valid
// token last. The caller must hold m.mu (Start or a continuation). The event
// stream is independent of the result stream.
func (tx *ControlTransaction) PublishEventLocked(event ControlEvent) error {
	m := tx.m
	if !m.controlProtocolActiveLocked() {
		return ErrControlProtocolInactive
	}
	base := ControlEventOffset
	valid := m.controlWordLocked(base + EventValidTokenOffset)
	ack := m.controlWordLocked(base + EventAckTokenOffset)
	if valid != ack {
		return &BusySlotError{Slot: "event", Token: PublicationToken(valid)}
	}
	if valid == math.MaxUint32 {
		return ErrControlTokenExhausted
	}
	m.putControlWordLocked(base+EventKindOffset, uint32(event.Kind))
	m.putControlWordLocked(base+EventReasonOffset, uint32(event.Reason))
	m.putControlWordLocked(base+EventPIDOffset, event.PID)
	m.putControlWordLocked(base+EventImageIDOffset, uint32(event.ImageID))
	m.putControlWordLocked(base+EventRequestIDOffset, uint32(tx.request.RequestID))
	m.putControlWordLocked(base+EventReservedOffset, 0)
	m.putControlWordLocked(base+EventValidTokenOffset, valid+1)
	return nil
}

// controlState is the host side of the control protocol, guarded by mu.
type controlState struct {
	mu            sync.Mutex
	operations    map[RequestKind]ControlOperation
	queue         []ControlRequest
	lastRequestID RequestID
	active        *ControlTransaction
	results       []ControlResult
	events        []ControlEvent
	// changed is closed and replaced whenever a record is stored, waking
	// every blocked reader at once.
	changed chan struct{}
}

// RegisterControlOperation installs the operation that services kind.
func (m *Machine) RegisterControlOperation(kind RequestKind, op ControlOperation) {
	c := &m.control
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.operations == nil {
		c.operations = make(map[RequestKind]ControlOperation)
	}
	c.operations[kind] = op
}

// Submit allocates the next RequestID, appends the request to the FIFO, and
// returns the ID. It never blocks: a full FIFO returns ErrControlQueueFull.
// The returned ID correlates the request with its result and events.
func (m *Machine) Submit(ctx context.Context, req ControlRequest) (RequestID, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if req.Flags != 0 || req.RequestID != 0 || req.ValidToken != 0 || req.AckToken != 0 {
		return 0, ErrControlInvalidRequest
	}

	c := &m.control
	c.mu.Lock()
	if _, ok := c.operations[req.Kind]; !ok {
		c.mu.Unlock()
		return 0, ErrControlUnknownKind
	}
	if len(c.queue) >= ControlQueueCapacity {
		c.mu.Unlock()
		return 0, ErrControlQueueFull
	}
	if c.lastRequestID == math.MaxUint32 {
		c.mu.Unlock()
		return 0, ErrControlRequestIDsExhausted
	}
	c.lastRequestID++
	req.RequestID = c.lastRequestID
	c.queue = append(c.queue, req)
	c.mu.Unlock()

	m.wakeControl()
	return req.RequestID, nil
}

// ReadResult returns the oldest captured result that has not been
// acknowledged, waiting until one is stored or ctx ends. Reading does not
// acknowledge: the same record is returned until AckResult names its token.
func (m *Machine) ReadResult(ctx context.Context) (ControlResult, error) {
	return readControlRecord(ctx, &m.control, func(c *controlState) (ControlResult, bool) {
		if len(c.results) == 0 {
			return ControlResult{}, false
		}
		return c.results[0], true
	})
}

// AckResult releases the oldest unacknowledged result. token must be its
// ValidToken; any other value returns ErrControlAckMismatch. Freeing an entry
// wakes the CPU owner, as a consumer signals the producer of a bounded buffer.
func (m *Machine) AckResult(ctx context.Context, token PublicationToken) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := &m.control
	c.mu.Lock()
	if len(c.results) == 0 || c.results[0].ValidToken != token {
		c.mu.Unlock()
		return ErrControlAckMismatch
	}
	c.results = c.results[1:]
	c.mu.Unlock()

	m.wakeControl()
	return nil
}

// ReadEvent returns the oldest captured event that has not been acknowledged,
// waiting until one is stored or ctx ends. Reading does not acknowledge.
func (m *Machine) ReadEvent(ctx context.Context) (ControlEvent, error) {
	return readControlRecord(ctx, &m.control, func(c *controlState) (ControlEvent, bool) {
		if len(c.events) == 0 {
			return ControlEvent{}, false
		}
		return c.events[0], true
	})
}

// AckEvent releases the oldest unacknowledged event. token must be its
// ValidToken; any other value returns ErrControlAckMismatch. Freeing an entry
// wakes the CPU owner, as a consumer signals the producer of a bounded buffer.
func (m *Machine) AckEvent(ctx context.Context, token PublicationToken) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c := &m.control
	c.mu.Lock()
	if len(c.events) == 0 || c.events[0].ValidToken != token {
		c.mu.Unlock()
		return ErrControlAckMismatch
	}
	c.events = c.events[1:]
	c.mu.Unlock()

	m.wakeControl()
	return nil
}

func readControlRecord[T any](ctx context.Context, c *controlState, head func(*controlState) (T, bool)) (T, error) {
	for {
		c.mu.Lock()
		record, ok := head(c)
		if ok {
			c.mu.Unlock()
			return record, nil
		}
		changed := c.changedLocked()
		c.mu.Unlock()

		select {
		case <-changed:
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
}

func (c *controlState) changedLocked() chan struct{} {
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}

func (c *controlState) notifyLocked() {
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
}

// wakeControl signals the CPU owner without blocking. State is published
// before the signal, so the wakeup cannot be lost.
func (m *Machine) wakeControl() {
	select {
	case m.controlWake <- struct{}{}:
	default:
	}
}

// captureControlLocked moves newly published result and event records into
// the host store and acknowledges them. The CPU owner calls it after every
// instruction, so each publication is stored before the next instruction can
// publish again. A record is published only once its valid token is stored,
// and the token is stored last, so a partially written record is never
// captured. A record that does not fit stays unacknowledged in its mailbox.
// Capturing the active transaction's result ends that transaction. The caller
// must hold m.mu.
func (m *Machine) captureControlLocked() {
	if !m.controlProtocolActiveLocked() {
		return
	}
	c := &m.control

	resultValid := m.controlWordLocked(ControlResultOffset + ResultValidTokenOffset)
	resultAck := m.controlWordLocked(ControlResultOffset + ResultAckTokenOffset)
	eventValid := m.controlWordLocked(ControlEventOffset + EventValidTokenOffset)
	eventAck := m.controlWordLocked(ControlEventOffset + EventAckTokenOffset)
	if resultValid == resultAck && eventValid == eventAck {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	stored := false
	if resultValid != resultAck && len(c.results) < ControlResultStoreCapacity {
		result := m.readControlResultLocked()
		c.results = append(c.results, result)
		m.putControlWordLocked(ControlResultOffset+ResultAckTokenOffset, resultValid)
		if c.active != nil && c.active.request.RequestID == result.RequestID {
			c.active = nil
			if len(c.queue) > 0 {
				// Let a stopped CPU admit the next request without a step.
				m.wakeControl()
			}
		}
		stored = true
	}
	if eventValid != eventAck && len(c.events) < ControlEventStoreCapacity {
		c.events = append(c.events, m.readControlEventLocked())
		m.putControlWordLocked(ControlEventOffset+EventAckTokenOffset, eventValid)
		stored = true
	}
	if stored {
		c.notifyLocked()
	}
}

// serviceControlFIFOLocked runs the active transaction's pending continuation,
// or admits the next queued request, and reports whether it did either. The
// caller must hold m.mu, must have checked that interrupts are enabled, and
// performs at most one control action per instruction boundary.
func (m *Machine) serviceControlFIFOLocked() bool {
	if !m.controlProtocolActiveLocked() {
		return false
	}
	c := &m.control

	c.mu.Lock()
	if tx := c.active; tx != nil {
		// A continuation belongs to the operation already in service, so it
		// skips the phase gate and needs only kernel readiness and a drained
		// result slot. Exec publishes results outside the FIFO; if one waits
		// in the slot because the host store is full, the continuation stays
		// pending until capture frees the slot, so its result can always be
		// published. Without a continuation the transaction keeps the FIFO.
		step := tx.next
		if step == nil || m.controlWordLocked(ControlStatusOffset+StatusReadyOffset) != 1 ||
			m.controlWordLocked(ControlResultOffset+ResultValidTokenOffset) !=
				m.controlWordLocked(ControlResultOffset+ResultAckTokenOffset) {
			c.mu.Unlock()
			return false
		}
		tx.next = nil
		c.mu.Unlock()
		step(tx)
		return true
	}
	c.mu.Unlock()

	// Admission gates: kernel ready, no guest operation phase, terminal
	// result acknowledged, and event backpressure drained.
	if !m.atSafePointLocked() || m.controlWordLocked(ControlEventOffset+EventValidTokenOffset) !=
		m.controlWordLocked(ControlEventOffset+EventAckTokenOffset) {
		return false
	}

	c.mu.Lock()
	if len(c.queue) == 0 || !m.controlStoreHasRoomLocked() {
		c.mu.Unlock()
		return false
	}
	req := c.queue[0]
	c.queue = c.queue[1:]
	op := c.operations[req.Kind]
	tx := &ControlTransaction{m: m, request: req}
	c.active = tx
	c.mu.Unlock()

	// Start runs without m.control.mu so it may call Continue or other
	// control methods without deadlocking.
	op.Start(tx)
	return true
}

// controlStoreHasRoomLocked reports whether the host store can take every
// record of one more operation. The caller must hold m.control.mu.
func (m *Machine) controlStoreHasRoomLocked() bool {
	c := &m.control
	return ControlResultStoreCapacity-len(c.results) >= controlResultsPerOperation &&
		ControlEventStoreCapacity-len(c.events) >= controlEventsPerOperation
}

func (m *Machine) readControlResultLocked() ControlResult {
	base := ControlResultOffset
	return ControlResult{
		Kind:            ResultKind(m.controlWordLocked(base + ResultKindOffset)),
		Reason:          DiagnosticReason(m.controlWordLocked(base + ResultReasonOffset)),
		PID:             m.controlWordLocked(base + ResultPIDOffset),
		ImageID:         ImageID(m.controlWordLocked(base + ResultImageIDOffset)),
		RequestID:       RequestID(m.controlWordLocked(base + ResultRequestIDOffset)),
		ValidToken:      PublicationToken(m.controlWordLocked(base + ResultValidTokenOffset)),
		AckToken:        PublicationToken(m.controlWordLocked(base + ResultValidTokenOffset)),
		TerminationCode: m.controlWordLocked(base + ResultTerminationCodeOffset),
	}
}

func (m *Machine) readControlEventLocked() ControlEvent {
	base := ControlEventOffset
	return ControlEvent{
		Kind:       EventKind(m.controlWordLocked(base + EventKindOffset)),
		Reason:     DiagnosticReason(m.controlWordLocked(base + EventReasonOffset)),
		PID:        m.controlWordLocked(base + EventPIDOffset),
		ImageID:    ImageID(m.controlWordLocked(base + EventImageIDOffset)),
		RequestID:  RequestID(m.controlWordLocked(base + EventRequestIDOffset)),
		ValidToken: PublicationToken(m.controlWordLocked(base + EventValidTokenOffset)),
		AckToken:   PublicationToken(m.controlWordLocked(base + EventValidTokenOffset)),
	}
}

// putControlWordLocked writes a little-endian control word. Callers must check
// controlProtocolActiveLocked first so the access is in bounds.
func (m *Machine) putControlWordLocked(offset, value uint32) {
	addr := uint32(ControlRegionStart) + offset
	binary.LittleEndian.PutUint32(m.memory[addr:addr+4], value)
}
