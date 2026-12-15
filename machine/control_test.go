package machine

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

// controlOp is a test ControlOperation. Start runs onStart with m.mu held.
type controlOp struct {
	mu      sync.Mutex
	started []RequestID
	onStart func(*ControlTransaction)
}

func (o *controlOp) Start(tx *ControlTransaction) {
	o.mu.Lock()
	o.started = append(o.started, tx.Request().RequestID)
	o.mu.Unlock()
	if o.onStart != nil {
		o.onStart(tx)
	}
}

func (o *controlOp) startedIDs() []RequestID {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]RequestID(nil), o.started...)
}

// publishOnStart finishes each transaction synchronously, as a host-serviced
// operation would.
func publishOnStart(t *testing.T) func(*ControlTransaction) {
	return func(tx *ControlTransaction) {
		if err := tx.PublishResultLocked(ControlResult{Kind: ResultLoadOK, ImageID: 7}); err != nil {
			t.Errorf("PublishResultLocked: %v", err)
		}
	}
}

// newControlMachine builds a safe-point machine whose host bootstrap is
// published and whose kernel status is ready, so the control protocol is
// active.
func newControlMachine(t *testing.T, debug bool) *Machine {
	t.Helper()
	m := newSafePointMachine(t, debug, srInterruptEnabled)
	putControl(m, ControlBootstrapOffset+BootstrapMagicOffset, ControlMagic)
	putControl(m, ControlStatusOffset+StatusPhaseOffset, uint32(PhaseReady))
	putControl(m, ControlStatusOffset+StatusReadyOffset, 1)
	return m
}

func putControl(m *Machine, offset, value uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putControlWordLocked(offset, value)
}

func getControl(m *Machine, offset uint32) uint32 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.controlWordLocked(offset)
}

// service runs one control boundary without executing an instruction, as
// the CPU owner does on a control wakeup.
func service(m *Machine) {
	m.mu.Lock()
	m.serviceControlLocked()
	m.mu.Unlock()
}

// capture runs the after-instruction capture without executing one.
func capture(m *Machine) {
	m.mu.Lock()
	m.captureControlLocked()
	m.mu.Unlock()
}

// kernelPublishResult writes a result the way a kernel producer must: payload
// first, then a new valid token. It fails the test if the slot is busy.
func kernelPublishResult(t *testing.T, m *Machine, r ControlResult) PublicationToken {
	t.Helper()
	base := ControlResultOffset
	valid := getControl(m, base+ResultValidTokenOffset)
	if ack := getControl(m, base+ResultAckTokenOffset); valid != ack {
		t.Fatalf("result slot busy: valid %d, ack %d", valid, ack)
	}
	putControl(m, base+ResultKindOffset, uint32(r.Kind))
	putControl(m, base+ResultReasonOffset, uint32(r.Reason))
	putControl(m, base+ResultPIDOffset, r.PID)
	putControl(m, base+ResultImageIDOffset, uint32(r.ImageID))
	putControl(m, base+ResultRequestIDOffset, uint32(r.RequestID))
	putControl(m, base+ResultTerminationCodeOffset, r.TerminationCode)
	putControl(m, base+ResultValidTokenOffset, valid+1)
	return PublicationToken(valid + 1)
}

// kernelPublishEvent writes an event like event_publish: payload first, valid
// token last, never the ack. It reports false if the slot is busy.
func kernelPublishEvent(m *Machine, e ControlEvent) (PublicationToken, bool) {
	base := ControlEventOffset
	valid := getControl(m, base+EventValidTokenOffset)
	if valid != getControl(m, base+EventAckTokenOffset) {
		return 0, false
	}
	putControl(m, base+EventKindOffset, uint32(e.Kind))
	putControl(m, base+EventReasonOffset, uint32(e.Reason))
	putControl(m, base+EventPIDOffset, e.PID)
	putControl(m, base+EventImageIDOffset, uint32(e.ImageID))
	putControl(m, base+EventRequestIDOffset, uint32(e.RequestID))
	putControl(m, base+EventValidTokenOffset, valid+1)
	return PublicationToken(valid + 1), true
}

func readResultWithin(t *testing.T, m *Machine) ControlResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), safePointTimeout)
	defer cancel()
	r, err := m.ReadResult(ctx)
	if err != nil {
		t.Fatalf("ReadResult: %v", err)
	}
	return r
}

func readEventWithin(t *testing.T, m *Machine) ControlEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), safePointTimeout)
	defer cancel()
	e, err := m.ReadEvent(ctx)
	if err != nil {
		t.Fatalf("ReadEvent: %v", err)
	}
	return e
}

func activeRequestID(m *Machine) RequestID {
	m.control.mu.Lock()
	defer m.control.mu.Unlock()
	if m.control.active == nil {
		return 0
	}
	return m.control.active.request.RequestID
}

func equalIDs(a, b []RequestID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestControlSubmitAssignsIDsAndServesInFIFOOrder(t *testing.T) {
	m := newControlMachine(t, false)
	op := &controlOp{onStart: publishOnStart(t)}
	m.RegisterControlOperation(RequestLoad, op)

	ctx := context.Background()
	for want := RequestID(1); want <= 3; want++ {
		id, err := m.Submit(ctx, ControlRequest{Kind: RequestLoad})
		if err != nil || id != want {
			t.Fatalf("Submit = %d, %v; want %d, nil", id, err, want)
		}
	}

	for i := 0; i < 3; i++ {
		service(m)
	}

	if got := op.startedIDs(); !equalIDs(got, []RequestID{1, 2, 3}) {
		t.Fatalf("started = %v, want [1 2 3]", got)
	}
	for want := RequestID(1); want <= 3; want++ {
		r := readResultWithin(t, m)
		if r.RequestID != want || r.Kind != ResultLoadOK || r.ImageID != 7 {
			t.Fatalf("result = %+v, want load-ok for request %d", r, want)
		}
		if err := m.AckResult(ctx, r.ValidToken); err != nil {
			t.Fatalf("AckResult: %v", err)
		}
	}
}

func TestControlSubmitIsBoundedAndNonBlocking(t *testing.T) {
	m := newControlMachine(t, false)
	m.RegisterControlOperation(RequestLoad, &controlOp{})
	ctx := context.Background()

	for i := 0; i < ControlQueueCapacity; i++ {
		if _, err := m.Submit(ctx, ControlRequest{Kind: RequestLoad}); err != nil {
			t.Fatalf("Submit %d: %v", i, err)
		}
	}
	if _, err := m.Submit(ctx, ControlRequest{Kind: RequestLoad}); !errors.Is(err, ErrControlQueueFull) {
		t.Fatalf("Submit on full FIFO = %v, want ErrControlQueueFull", err)
	}

	invalid := []ControlRequest{
		{Kind: RequestLoad, Flags: 1},
		{Kind: RequestLoad, RequestID: 5},
		{Kind: RequestLoad, ValidToken: 1},
		{Kind: RequestLoad, AckToken: 1},
	}
	for _, req := range invalid {
		if _, err := m.Submit(ctx, req); !errors.Is(err, ErrControlInvalidRequest) {
			t.Fatalf("Submit(%+v) = %v, want ErrControlInvalidRequest", req, err)
		}
	}
	if _, err := m.Submit(ctx, ControlRequest{Kind: RequestExec}); !errors.Is(err, ErrControlUnknownKind) {
		t.Fatalf("Submit unregistered kind = %v, want ErrControlUnknownKind", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Submit(canceled, ControlRequest{Kind: RequestLoad}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Submit with canceled ctx = %v, want context.Canceled", err)
	}

	m.control.mu.Lock()
	queued := len(m.control.queue)
	m.control.mu.Unlock()
	if queued != ControlQueueCapacity {
		t.Fatalf("queue length = %d after rejections, want %d", queued, ControlQueueCapacity)
	}
}

func TestControlRequestIDsAreNeverRecycled(t *testing.T) {
	m := newControlMachine(t, false)
	m.RegisterControlOperation(RequestLoad, &controlOp{})
	m.control.lastRequestID = math.MaxUint32 - 1
	ctx := context.Background()

	id, err := m.Submit(ctx, ControlRequest{Kind: RequestLoad})
	if err != nil || id != math.MaxUint32 {
		t.Fatalf("Submit = %d, %v; want MaxUint32, nil", id, err)
	}
	if _, err := m.Submit(ctx, ControlRequest{Kind: RequestLoad}); !errors.Is(err, ErrControlRequestIDsExhausted) {
		t.Fatalf("Submit after last ID = %v, want ErrControlRequestIDsExhausted", err)
	}
}

func TestControlHoldsTransactionUntilItsResultIsCaptured(t *testing.T) {
	m := newControlMachine(t, false)
	op := &controlOp{} // kernel-serviced: Start publishes nothing
	m.RegisterControlOperation(RequestInit, op)
	ctx := context.Background()
	first, _ := m.Submit(ctx, ControlRequest{Kind: RequestInit, ImageID: 7})
	second, _ := m.Submit(ctx, ControlRequest{Kind: RequestInit, ImageID: 7})

	for i := 0; i < 5; i++ {
		service(m)
	}
	if got := op.startedIDs(); !equalIDs(got, []RequestID{first}) {
		t.Fatalf("started = %v while first is in service, want [%d]", got, first)
	}

	// A result for another request is stored but does not end the transaction.
	kernelPublishResult(t, m, ControlResult{Kind: ResultExecFailed, RequestID: 99})
	capture(m)
	service(m)
	if active := activeRequestID(m); active != first {
		t.Fatalf("active = %d after unrelated result, want %d", active, first)
	}

	kernelPublishResult(t, m, ControlResult{Kind: ResultInitCreated, PID: 8, ImageID: 7, RequestID: first})
	capture(m)
	if active := activeRequestID(m); active != 0 {
		t.Fatalf("active = %d after its result was captured, want none", active)
	}
	service(m)
	if got := op.startedIDs(); !equalIDs(got, []RequestID{first, second}) {
		t.Fatalf("started = %v, want [%d %d]", got, first, second)
	}
}

func TestControlAdmissionRespectsBootstrapReadinessPhaseAndHandlers(t *testing.T) {
	m := newSafePointMachine(t, false, srInterruptEnabled)
	op := &controlOp{}
	m.RegisterControlOperation(RequestInit, op)
	if _, err := m.Submit(context.Background(), ControlRequest{Kind: RequestInit}); err != nil {
		t.Fatalf("Submit: %v", err)
	}

	admitted := func() bool { service(m); return len(op.startedIDs()) > 0 }

	if admitted() {
		t.Fatal("admitted before the host bootstrap was published")
	}
	putControl(m, ControlBootstrapOffset+BootstrapMagicOffset, ControlMagic)
	if admitted() {
		t.Fatal("admitted before kernel status.ready")
	}
	putControl(m, ControlStatusOffset+StatusReadyOffset, 1)
	putControl(m, ControlStatusOffset+StatusPhaseOffset, uint32(PhaseExecuting))
	if admitted() {
		t.Fatal("admitted while a guest operation is executing")
	}
	putControl(m, ControlStatusOffset+StatusPhaseOffset, uint32(PhaseReady))
	putControl(m, ControlEventOffset+EventValidTokenOffset, 3)
	putControl(m, ControlEventOffset+EventAckTokenOffset, 2)
	if admitted() {
		t.Fatal("admitted while the event slot has not drained")
	}
	putControl(m, ControlEventOffset+EventAckTokenOffset, 3)

	m.mu.Lock()
	m.registers[sr] = 0 // inside a handler: interrupts disabled until MRET
	m.mu.Unlock()
	if admitted() {
		t.Fatal("admitted inside a handler")
	}
	m.mu.Lock()
	m.registers[sr] = srInterruptEnabled
	m.mu.Unlock()
	if !admitted() {
		t.Fatal("not admitted at a ready safe point")
	}
}

// TestControlContinuationRunsAfterOffLockWork models a load: Start begins
// work outside the mutex, the CPU keeps executing, the FIFO stays held, and
// the continuation publishes the result at a later boundary.
func TestControlContinuationRunsAfterOffLockWork(t *testing.T) {
	m := newControlMachine(t, true)
	release := make(chan struct{})
	workDone := make(chan error, 1)
	load := &controlOp{}
	load.onStart = func(tx *ControlTransaction) {
		go func() {
			<-release // off-lock work, such as assembly
			workDone <- tx.Continue(func(tx *ControlTransaction) {
				if err := tx.PublishResultLocked(ControlResult{Kind: ResultLoadOK, ImageID: 9}); err != nil {
					t.Errorf("PublishResultLocked: %v", err)
				}
			})
		}()
	}
	other := &controlOp{}
	m.RegisterControlOperation(RequestLoad, load)
	m.RegisterControlOperation(RequestInit, other)
	bootForTest(t, m)

	ctx := context.Background()
	loadID, _ := m.Submit(ctx, ControlRequest{Kind: RequestLoad})
	m.Submit(ctx, ControlRequest{Kind: RequestInit, ImageID: 9})
	waitFor(t, "load admission at a stopped CPU", func() bool { return len(load.startedIDs()) == 1 })

	// While the work runs, the CPU executes and observers never block.
	before := m.GetInstructionsExecuted()
	for i := 0; i < 10; i++ {
		step(t, m)
	}
	if got := m.GetInstructionsExecuted() - before; got != 10 {
		t.Fatalf("executed %d instructions during off-lock work, want 10", got)
	}
	if len(other.startedIDs()) != 0 {
		t.Fatal("second request admitted while the load transaction is held")
	}

	close(release)
	if err := <-workDone; err != nil {
		t.Fatalf("Continue: %v", err)
	}
	r := readResultWithin(t, m)
	if r.RequestID != loadID || r.Kind != ResultLoadOK || r.ImageID != 9 {
		t.Fatalf("result = %+v, want load-ok for request %d", r, loadID)
	}
	waitFor(t, "next admission without a step", func() bool { return len(other.startedIDs()) == 1 })

	// The transaction ended: a late continuation is refused.
	if err := (&ControlTransaction{m: m}).Continue(func(*ControlTransaction) {}); !errors.Is(err, ErrControlTransactionClosed) {
		t.Fatalf("Continue on closed transaction = %v, want ErrControlTransactionClosed", err)
	}
}

func TestControlContinuationWaitsForHandlerExit(t *testing.T) {
	m := newControlMachine(t, false)
	var tx *ControlTransaction
	m.RegisterControlOperation(RequestLoad, &controlOp{onStart: func(got *ControlTransaction) { tx = got }})
	m.Submit(context.Background(), ControlRequest{Kind: RequestLoad})
	service(m)

	ran := false
	if err := tx.Continue(func(*ControlTransaction) { ran = true }); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if err := tx.Continue(func(*ControlTransaction) {}); !errors.Is(err, ErrControlContinuationPending) {
		t.Fatalf("second Continue = %v, want ErrControlContinuationPending", err)
	}

	m.mu.Lock()
	m.registers[sr] = 0
	m.mu.Unlock()
	service(m)
	if ran {
		t.Fatal("continuation ran inside a handler")
	}
	m.mu.Lock()
	m.registers[sr] = srInterruptEnabled
	m.mu.Unlock()
	service(m)
	if !ran {
		t.Fatal("continuation did not run after the handler returned")
	}
}

// TestControlCaptureIgnoresPartialPublicationAndAcksBeforeNextInstruction
// publishes an event one word per instruction, as event_publish does.
func TestControlCaptureIgnoresPartialPublicationAndAcksBeforeNextInstruction(t *testing.T) {
	m := newControlMachine(t, true)
	bootForTest(t, m)

	fields := []struct{ offset, value uint32 }{
		{EventKindOffset, uint32(EventExecStarted)},
		{EventPIDOffset, 8},
		{EventImageIDOffset, 7},
		{EventRequestIDOffset, 43},
	}
	for _, f := range fields {
		putControl(m, ControlEventOffset+f.offset, f.value)
		step(t, m)
		if got := getControl(m, ControlEventOffset+EventAckTokenOffset); got != 0 {
			t.Fatalf("ack = %d before the valid token was stored", got)
		}
	}

	putControl(m, ControlEventOffset+EventValidTokenOffset, 1)
	step(t, m)
	if got := getControl(m, ControlEventOffset+EventAckTokenOffset); got != 1 {
		t.Fatalf("ack = %d after the publishing instruction, want 1", got)
	}
	e := readEventWithin(t, m)
	want := ControlEvent{Kind: EventExecStarted, PID: 8, ImageID: 7, RequestID: 43, ValidToken: 1, AckToken: 1}
	if e != want {
		t.Fatalf("event = %+v, want %+v", e, want)
	}
}

func TestControlSuccessiveEventsAreNotLostOrMisattributed(t *testing.T) {
	m := newControlMachine(t, true)
	bootForTest(t, m)
	ctx := context.Background()

	published := []ControlEvent{
		{Kind: EventInitCreated, PID: 8, ImageID: 7, RequestID: 42},
		{Kind: EventExecStarted, PID: 8, ImageID: 7, RequestID: 43},
		{Kind: EventExecFailed, Reason: ReasonNoFrames, PID: 8, ImageID: 7, RequestID: 43},
	}
	for _, e := range published {
		if _, ok := kernelPublishEvent(m, e); !ok {
			t.Fatalf("event slot busy before publishing %+v: previous event was not captured", e)
		}
		step(t, m)
	}

	for i, want := range published {
		got := readEventWithin(t, m)
		want.ValidToken = PublicationToken(i + 1)
		want.AckToken = want.ValidToken
		if got != want {
			t.Fatalf("event %d = %+v, want %+v", i, got, want)
		}
		if err := m.AckEvent(ctx, got.ValidToken+1); !errors.Is(err, ErrControlAckMismatch) {
			t.Fatalf("AckEvent with wrong token = %v, want ErrControlAckMismatch", err)
		}
		if err := m.AckEvent(ctx, got.ValidToken); err != nil {
			t.Fatalf("AckEvent: %v", err)
		}
	}
}

// TestControlSlowConsumerBackpressure fills the event store. The next event
// stays unacknowledged in its mailbox, admission stops, and nothing is lost.
func TestControlSlowConsumerBackpressure(t *testing.T) {
	m := newControlMachine(t, false)
	op := &controlOp{}
	m.RegisterControlOperation(RequestInit, op)
	ctx := context.Background()

	total := ControlEventStoreCapacity + 1
	for i := 1; i <= ControlEventStoreCapacity; i++ {
		kernelPublishEvent(m, ControlEvent{Kind: EventExecStarted, PID: uint32(i)})
		capture(m)
	}
	kernelPublishEvent(m, ControlEvent{Kind: EventExecStarted, PID: uint32(total)})
	capture(m)
	if valid, ack := getControl(m, ControlEventOffset+EventValidTokenOffset), getControl(m, ControlEventOffset+EventAckTokenOffset); valid == ack {
		t.Fatal("event acknowledged although the host store was full")
	}

	m.Submit(ctx, ControlRequest{Kind: RequestInit})
	service(m)
	if len(op.startedIDs()) != 0 {
		t.Fatal("admitted without room for the operation's events")
	}

	for want := 1; want <= total; want++ {
		e := readEventWithin(t, m)
		if e.PID != uint32(want) || e.ValidToken != PublicationToken(want) {
			t.Fatalf("event = %+v, want PID and token %d", e, want)
		}
		if err := m.AckEvent(ctx, e.ValidToken); err != nil {
			t.Fatalf("AckEvent: %v", err)
		}
		capture(m) // the next instruction boundary drains the waiting mailbox
	}
	service(m)
	if len(op.startedIDs()) != 1 {
		t.Fatal("not admitted after the consumer caught up")
	}
}

// TestControlAdmissionReservesStoreRoomForOneOperation leaves one free event
// entry with every mailbox drained. An exec needs two events, so admission
// waits until the consumer frees one more entry.
// TestControlAckWakesStoppedOwnerForEventBackpressure checks that, with the
// CPU stopped and no step, a reader ack wakes the owner to capture the event
// that a full store left in its slot, and that admission then proceeds. No
// request is queued while the reader drains, so the acks are the only wakeups.
func TestControlAckWakesStoppedOwnerForEventBackpressure(t *testing.T) {
	m := newControlMachine(t, true)
	op := &controlOp{}
	m.RegisterControlOperation(RequestInit, op)
	ctx := context.Background()

	total := ControlEventStoreCapacity + 1
	for i := 1; i <= ControlEventStoreCapacity; i++ {
		kernelPublishEvent(m, ControlEvent{Kind: EventExecStarted, PID: uint32(i)})
		capture(m)
	}
	kernelPublishEvent(m, ControlEvent{Kind: EventExecStarted, PID: uint32(total)})
	bootForTest(t, m)

	for want := 1; want <= total; want++ {
		e := readEventWithin(t, m)
		if e.PID != uint32(want) || e.ValidToken != PublicationToken(want) {
			t.Fatalf("event = %+v, want PID and token %d", e, want)
		}
		if err := m.AckEvent(ctx, e.ValidToken); err != nil {
			t.Fatalf("AckEvent: %v", err)
		}
	}
	id, err := m.Submit(ctx, ControlRequest{Kind: RequestInit})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitFor(t, "admission after the reader caught up", func() bool {
		return equalIDs(op.startedIDs(), []RequestID{id})
	})
	if got := m.GetInstructionsExecuted(); got != 0 {
		t.Fatalf("executed %d instructions, want 0: progress must not need a step", got)
	}
}

// TestControlAckWakesStoppedOwnerForResultBackpressure is the result-stream
// counterpart: exec results fill the store, one waits in the slot, and acks
// alone drain it and let the next request in.
func TestControlAckWakesStoppedOwnerForResultBackpressure(t *testing.T) {
	m := newControlMachine(t, true)
	op := &controlOp{}
	m.RegisterControlOperation(RequestInit, op)
	ctx := context.Background()

	total := ControlResultStoreCapacity + 1
	for i := 1; i <= ControlResultStoreCapacity; i++ {
		kernelPublishResult(t, m, ControlResult{Kind: ResultExecFailed, PID: uint32(i)})
		capture(m)
	}
	kernelPublishResult(t, m, ControlResult{Kind: ResultExecFailed, PID: uint32(total)})
	bootForTest(t, m)

	for want := 1; want <= total; want++ {
		r := readResultWithin(t, m)
		if r.PID != uint32(want) || r.ValidToken != PublicationToken(want) {
			t.Fatalf("result = %+v, want PID and token %d", r, want)
		}
		if err := m.AckResult(ctx, r.ValidToken); err != nil {
			t.Fatalf("AckResult: %v", err)
		}
	}
	id, err := m.Submit(ctx, ControlRequest{Kind: RequestInit})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitFor(t, "admission after the reader caught up", func() bool {
		return equalIDs(op.startedIDs(), []RequestID{id})
	})
	if got := m.GetInstructionsExecuted(); got != 0 {
		t.Fatalf("executed %d instructions, want 0: progress must not need a step", got)
	}
}

// TestControlContinuationWaitsForResultSlot checks that a continuation does
// not run while an exec result waits in the result slot. Run there, its
// PublishResultLocked would fail and the transaction would hold the FIFO
// forever; instead it runs once capture drains the slot.
func TestControlContinuationWaitsForResultSlot(t *testing.T) {
	m := newControlMachine(t, false)
	ran := false
	load := &controlOp{}
	load.onStart = func(tx *ControlTransaction) {
		// The off-lock work (assembly) finishes at once.
		if err := tx.Continue(func(tx *ControlTransaction) {
			ran = true
			if err := tx.PublishResultLocked(ControlResult{Kind: ResultLoadOK, ImageID: 9}); err != nil {
				t.Errorf("PublishResultLocked: %v", err)
			}
		}); err != nil {
			t.Errorf("Continue: %v", err)
		}
	}
	m.RegisterControlOperation(RequestLoad, load)
	ctx := context.Background()
	loadID, _ := m.Submit(ctx, ControlRequest{Kind: RequestLoad})
	service(m)
	if len(load.startedIDs()) != 1 {
		t.Fatal("load not admitted")
	}

	// Meanwhile the guest's exec results fill the store and one more waits
	// in the slot, as with a reader that has fallen behind.
	execResults := ControlResultStoreCapacity + 1
	for i := 1; i <= execResults; i++ {
		kernelPublishResult(t, m, ControlResult{Kind: ResultExecFailed, PID: uint32(i)})
		capture(m)
	}
	service(m)
	if ran {
		t.Fatal("continuation ran while an exec result occupied the result slot")
	}

	for want := 1; want <= execResults; want++ {
		r := readResultWithin(t, m)
		if r.Kind != ResultExecFailed || r.PID != uint32(want) {
			t.Fatalf("result = %+v, want exec-failed for PID %d", r, want)
		}
		if err := m.AckResult(ctx, r.ValidToken); err != nil {
			t.Fatalf("AckResult: %v", err)
		}
		capture(m)
	}
	service(m)
	r := readResultWithin(t, m)
	if r.RequestID != loadID || r.Kind != ResultLoadOK || r.ImageID != 9 {
		t.Fatalf("result = %+v, want load-ok for request %d", r, loadID)
	}
	if id := activeRequestID(m); id != 0 {
		t.Fatalf("transaction %d still in service after its result was captured", id)
	}
}

func TestControlAdmissionReservesStoreRoomForOneOperation(t *testing.T) {
	m := newControlMachine(t, false)
	op := &controlOp{}
	m.RegisterControlOperation(RequestInit, op)
	ctx := context.Background()

	for i := 1; i < ControlEventStoreCapacity; i++ {
		kernelPublishEvent(m, ControlEvent{Kind: EventExecStarted, PID: uint32(i)})
		capture(m)
	}
	m.Submit(ctx, ControlRequest{Kind: RequestInit})
	service(m)
	if len(op.startedIDs()) != 0 {
		t.Fatalf("admitted with %d free event entries, want at least %d", 1, controlEventsPerOperation)
	}

	e := readEventWithin(t, m)
	if err := m.AckEvent(ctx, e.ValidToken); err != nil {
		t.Fatalf("AckEvent: %v", err)
	}
	service(m)
	if len(op.startedIDs()) != 1 {
		t.Fatal("not admitted once the store had room for one operation")
	}
}

// TestControlResultSurvivesPCBRemovalAndReuse checks that a captured result
// is a host copy, unlike xv6, where the exit status lives in struct proc.
func TestControlResultSurvivesPCBRemovalAndReuse(t *testing.T) {
	m := newControlMachine(t, false)
	ctx := context.Background()
	failed := ControlResult{Kind: ResultExecFailed, Reason: ReasonNoFrames, PID: 8, ImageID: 7, RequestID: 43, TerminationCode: TerminationCodeInsufficientFrames}
	kernelPublishResult(t, m, failed)
	capture(m)

	pcb, _ := PCBAddress(8)
	m.mu.Lock()
	clear(m.memory[pcb : uint32(pcb)+PCBStride]) // cleanup removes PID 8
	binary.LittleEndian.PutUint32(m.memory[pcb:pcb+4], 1)
	m.mu.Unlock()
	created := ControlResult{Kind: ResultInitCreated, PID: 8, ImageID: 7, RequestID: 44}
	kernelPublishResult(t, m, created) // PID 8 reused by a new process
	capture(m)

	got := readResultWithin(t, m)
	failed.ValidToken, failed.AckToken = 1, 1
	if got != failed {
		t.Fatalf("first result = %+v, want %+v", got, failed)
	}
	m.AckResult(ctx, got.ValidToken)
	got = readResultWithin(t, m)
	created.ValidToken, created.AckToken = 2, 2
	if got != created {
		t.Fatalf("second result = %+v, want %+v", got, created)
	}
}

func TestControlReadWaitsForCaptureAndHonorsContext(t *testing.T) {
	m := newControlMachine(t, false)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := m.ReadResult(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ReadResult on empty store = %v, want DeadlineExceeded", err)
	}
	if err := m.AckResult(context.Background(), 1); !errors.Is(err, ErrControlAckMismatch) {
		t.Fatalf("AckResult on empty store = %v, want ErrControlAckMismatch", err)
	}

	got := make(chan ControlResult, 2)
	for i := 0; i < 2; i++ { // two waiting readers are both woken
		go func() {
			r, err := m.ReadResult(context.Background())
			if err != nil {
				t.Errorf("ReadResult: %v", err)
			}
			got <- r
		}()
	}
	time.Sleep(10 * time.Millisecond)
	kernelPublishResult(t, m, ControlResult{Kind: ResultLoadOK, RequestID: 1})
	capture(m)
	for i := 0; i < 2; i++ {
		select {
		case r := <-got:
			if r.RequestID != 1 {
				t.Fatalf("reader got %+v, want request 1", r)
			}
		case <-time.After(safePointTimeout):
			t.Fatal("reader not woken by capture")
		}
	}
}

// TestControlConcurrentSubmitStepAndConsume runs the CPU owner, a submitter,
// a consumer, and a stepper at once and checks ordering without deadlock.
func TestControlConcurrentSubmitStepAndConsume(t *testing.T) {
	m := newControlMachine(t, true)
	m.RegisterControlOperation(RequestLoad, &controlOp{onStart: publishOnStart(t)})
	bootForTest(t, m)

	const requests = 40
	ctx, cancel := context.WithTimeout(context.Background(), 5*safePointTimeout)
	defer cancel()
	stop := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		for submitted := 0; submitted < requests; {
			if _, err := m.Submit(ctx, ControlRequest{Kind: RequestLoad}); err == nil {
				submitted++
			} else if !errors.Is(err, ErrControlQueueFull) {
				t.Errorf("Submit: %v", err)
				return
			}
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case m.StepChan <- struct{}{}:
				<-m.DoneChan
			}
		}
	}()

	for want := RequestID(1); want <= requests; want++ {
		r, err := m.ReadResult(ctx)
		if err != nil {
			t.Fatalf("ReadResult for request %d: %v", want, err)
		}
		if r.RequestID != want {
			t.Fatalf("result for request %d, want %d", r.RequestID, want)
		}
		if err := m.AckResult(ctx, r.ValidToken); err != nil {
			t.Fatalf("AckResult: %v", err)
		}
	}
	close(stop)
	wg.Wait()
}

// BenchmarkControlInstructionCycle measures the host cost that the
// after-instruction capture adds to one instruction. It executes no extra
// guest instruction: capture is host code between instructions.
func BenchmarkControlInstructionCycle(b *testing.B) {
	cases := []struct {
		name  string
		setup func(*Machine)
	}{
		{"legacy-no-bootstrap", func(*Machine) {}},
		{"protocol-idle", func(m *Machine) {
			m.putControlWordLocked(ControlBootstrapOffset+BootstrapMagicOffset, ControlMagic)
		}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			m := NewMachine(int(RunnerMinimumBackingBytes), false)
			binary.BigEndian.PutUint32(m.memory[0:4], jumpSelfWord)
			c.setup(m)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.executeInstructionLocked()
				m.captureControlLocked()
			}
		})
	}
	b.Run("without-capture", func(b *testing.B) {
		m := NewMachine(int(RunnerMinimumBackingBytes), false)
		binary.BigEndian.PutUint32(m.memory[0:4], jumpSelfWord)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			m.executeInstructionLocked()
		}
	})
}
