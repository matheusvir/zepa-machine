package machine

import (
	"bytes"
	"testing"
)

// F2-10: event_publish through the real kernel instructions on the F2-07
// full tier. Every word of the control map outside the event slot, and the
// whole image window, hold sentinels, so any stray store shows up.

const (
	eventSlotPhys    = uint32(ControlRegionStart) + ControlEventOffset
	eventSlotVirt    = eventSlotPhys + KernelVirtualOffset
	eventSlotEnd     = eventSlotPhys + ControlEventSize
	eventPublishBusy = 6
)

// publishArgs are the helper inputs; the slot tokens are prepared separately.
type publishArgs struct {
	slot, kind, pid, imageID, reason, requestID uint32
}

func execFailedArgs() publishArgs {
	return publishArgs{slot: eventSlotVirt, kind: uint32(EventExecFailed), pid: 8, imageID: 7, reason: uint32(ReasonNoFrames), requestID: 43}
}

// fillControlSentinels writes distinct sentinels in the control map outside
// the event slot and in the image window, and the slot's reserved word.
func fillControlSentinels(m *Machine) {
	for a := uint32(ControlRegionStart); a < uint32(ControlRegionStart)+ControlUsedBytes; a += 4 {
		if a < eventSlotPhys || a >= eventSlotEnd {
			putPhysWord(m, a, 0x5E000000|a&0xFFFF)
		}
	}
	for a := uint32(ImageWindowStart); a < uint32(ImageWindowEnd); a += 4 {
		putPhysWord(m, a, 0x1A000000|a&0xFFFF)
	}
	putPhysWord(m, eventSlotPhys+EventReservedOffset, 0xEEEEEEEE)
}

func eventWord(m *Machine, off uint32) uint32 { return physWord(m, eventSlotPhys+off) }

func setEventTokens(m *Machine, valid, ack uint32) {
	putPhysWord(m, eventSlotPhys+EventValidTokenOffset, valid)
	putPhysWord(m, eventSlotPhys+EventAckTokenOffset, ack)
}

// outsideSlot copies the control map and window bytes outside the event slot.
func outsideSlot(m *Machine) []byte {
	ctrl, _, _ := fullStateRanges()
	out := append([]byte(nil), m.memory[ctrl[0]:eventSlotPhys]...)
	return append(out, m.memory[eventSlotEnd:ctrl[1]]...)
}

// callPublish runs event_publish and checks what every call must satisfy:
// preserved registers, stores confined to the slot (no stack is used), the
// ack word never stored, and nothing changed outside the slot.
func callPublish(t *testing.T, r *asmSetupRun, a publishArgs) fullCall {
	t.Helper()
	m := r.m
	before := outsideSlot(m)
	saved := setFullCallerSentinels(r)
	regs := m.registers
	regs[w7], regs[w5] = a.slot, a.kind
	regs[w0], regs[w1], regs[w2], regs[w3] = a.pid, a.imageID, a.reason, a.requestID
	for _, reg := range []Register{w0, w1, w2, w3} {
		saved[reg] = regs[reg]
	}
	call := callFullHelper(t, r, "event_publish")
	t.Logf("event_publish returned %d in %d instructions", call.result, call.steps)
	assertFullPreserved(t, m, saved)
	for _, ev := range call.stores {
		if ev.phys < eventSlotPhys || ev.phys >= eventSlotEnd {
			t.Errorf("store to %#x outside the event slot", ev.phys)
		}
		if ev.phys == eventSlotPhys+EventAckTokenOffset {
			t.Error("publisher stored the ack word")
		}
	}
	if !bytes.Equal(before, outsideSlot(m)) {
		t.Error("control map or image window changed outside the event slot")
	}
	return call
}

// assertPublished checks a successful publication: result, token, every
// field, and the valid token as the last store.
func assertPublished(t *testing.T, r *asmSetupRun, call fullCall, a publishArgs, token, ack uint32) {
	t.Helper()
	m := r.m
	if call.result != 0 {
		t.Fatalf("W9 = %d, want 0", call.result)
	}
	if got := m.registers[w6]; got != token {
		t.Errorf("W6 = %d, want token %d", got, token)
	}
	for _, f := range []struct {
		name      string
		off, want uint32
	}{
		{"kind", EventKindOffset, a.kind},
		{"reason", EventReasonOffset, a.reason},
		{"PID", EventPIDOffset, a.pid},
		{"ImageID", EventImageIDOffset, a.imageID},
		{"RequestID", EventRequestIDOffset, a.requestID},
		{"valid", EventValidTokenOffset, token},
		{"ack", EventAckTokenOffset, ack},
		{"reserved", EventReservedOffset, 0},
	} {
		if got := eventWord(m, f.off); got != f.want {
			t.Errorf("event %s = %#x, want %#x", f.name, got, f.want)
		}
	}
	if n := len(call.stores); n == 0 || call.stores[n-1].phys != eventSlotPhys+EventValidTokenOffset {
		t.Errorf("last store is not the valid token: %+v", call.stores)
	}
	stored := map[uint32]bool{}
	for _, ev := range call.stores {
		stored[ev.phys-eventSlotPhys] = true
	}
	for _, off := range []uint32{EventKindOffset, EventReasonOffset, EventPIDOffset, EventImageIDOffset, EventRequestIDOffset, EventReservedOffset} {
		if !stored[off] {
			t.Errorf("field +%#x was not stored before the token", off)
		}
	}
}

// assertRefused checks a refusal: the given result, no store, slot unchanged.
func assertRefused(t *testing.T, call fullCall, slotBefore []byte, slot []byte, want uint32) {
	t.Helper()
	if call.result != want {
		t.Errorf("W9 = %d, want %d", call.result, want)
	}
	if len(call.stores) != 0 {
		t.Errorf("refused publication stored: %+v", call.stores)
	}
	if !bytes.Equal(slotBefore, slot) {
		t.Error("refused publication changed the event slot")
	}
}

func TestKernelEventPublish(t *testing.T) {
	r := newFullTierRun(t)
	base := saveFullCallState(r.m)
	m := r.m
	slot := func() []byte { return m.memory[eventSlotPhys:eventSlotEnd] }
	reset := func(valid, ack uint32) {
		base.restore(m)
		fillControlSentinels(m)
		setEventTokens(m, valid, ack)
	}

	t.Run("exec-failed into an empty slot", func(t *testing.T) {
		reset(0, 0)
		a := execFailedArgs()
		call := callPublish(t, r, a) // W9 holds the sentinel 0x98989898 on entry
		assertPublished(t, r, call, a, 1, 0)
	})

	t.Run("tokens advance and ack is untouched", func(t *testing.T) {
		reset(3, 3)
		a := publishArgs{slot: eventSlotVirt, kind: uint32(EventInitCreated), pid: 2, imageID: 9, reason: uint32(ReasonNone), requestID: 42}
		assertPublished(t, r, callPublish(t, r, a), a, 4, 3)
	})

	t.Run("busy slot refused, then published after ack", func(t *testing.T) {
		reset(0, 0)
		started := publishArgs{slot: eventSlotVirt, kind: uint32(EventExecStarted), pid: 8, imageID: 7, requestID: 43}
		setEventTokens(m, 2, 2)
		assertPublished(t, r, callPublish(t, r, started), started, 3, 2)

		before := append([]byte(nil), slot()...)
		failed := execFailedArgs()
		assertRefused(t, callPublish(t, r, failed), before, slot(), eventPublishBusy)

		putPhysWord(m, eventSlotPhys+EventAckTokenOffset, 3) // the reader consumes exec-started
		assertPublished(t, r, callPublish(t, r, failed), failed, 4, 3)
	})

	refusals := []struct {
		name       string
		valid, ack uint32
		edit       func(*publishArgs)
		wantResult uint32
	}{
		{"result-slot pointer", 0, 0, func(a *publishArgs) { a.slot = uint32(ControlRegionStart) + ControlResultOffset + KernelVirtualOffset }, 5},
		{"kind 0", 0, 0, func(a *publishArgs) { a.kind = 0 }, 5},
		{"kind 6", 0, 0, func(a *publishArgs) { a.kind = 6 }, 5},
		{"token exhaustion", 0xFFFFFFFF, 0xFFFFFFFF, nil, 5},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			reset(c.valid, c.ack)
			a := execFailedArgs()
			if c.edit != nil {
				c.edit(&a)
			}
			before := append([]byte(nil), slot()...)
			assertRefused(t, callPublish(t, r, a), before, slot(), c.wantResult)
		})
	}
}
