package machine

import (
	"bytes"
	"testing"
)

// F1-05: the console ring primitives through the real kernel instructions on
// the F2-07 full tier. Source and destination buffers live in the image
// window, which saveFullCallState restores between cases; the console frame
// is saved and restored here.

const (
	conFrame     = uint32(ConsoleFramePhys)
	conInBuf     = conFrame + CON_IN_BUF
	conOutBuf    = conFrame + CON_OUT_BUF
	conBufPhys   = uint32(ImageWindowStart) // caller buffer for pop and push
	conBufVirt   = conBufPhys + KernelVirtualOffset
	conENOSPC    = 0xFFFFFFFD // -3, contracts.md §3.4
	conOverflow  = 1
	conRingBytes = ConsoleRingBytes
)

func conWord(m *Machine, off uint32) uint32    { return physWord(m, conFrame+off) }
func setConWord(m *Machine, off, value uint32) { putPhysWord(m, conFrame+off, value) }
func conFrameBytes(m *Machine) []byte          { return m.memory[conFrame:uint32(ConsoleFrameEnd)] }
func conRingByte(m *Machine, buf, counter uint32) byte {
	return m.memory[buf+counter&ConsoleRingIndexMask]
}

// putRing writes data into a ring starting at counter and sets head/tail so
// the bytes are pending: tail = counter, head = counter + len(data).
func putRing(m *Machine, buf, headOff, tailOff, counter uint32, data []byte) {
	for i, b := range data {
		m.memory[buf+(counter+uint32(i))&ConsoleRingIndexMask] = b
	}
	setConWord(m, tailOff, counter)
	setConWord(m, headOff, counter+uint32(len(data)))
}

// callConsole runs one primitive with W7 = addr and W6 = count and checks what every call
// must satisfy: preserved registers, no exception, and stores confined to the
// helper stack frame plus the ranges allowed returns true for.
func callConsole(t *testing.T, r *asmSetupRun, label string, addr, count uint32, allowed func(phys uint32) bool) fullCall {
	t.Helper()
	saved := setFullCallerSentinels(r)
	r.m.registers[w7], r.m.registers[w6] = addr, count
	call := callFullHelper(t, r, label)
	assertFullPreserved(t, r.m, saved)
	assertStoresWithin(t, r, call, allowed)
	return call
}

// outsideStack returns the stores a call made outside its stack frame.
func outsideStack(call fullCall) []asmAccessEvent {
	var out []asmAccessEvent
	for _, ev := range call.stores {
		if !inFullStackFrame(ev.phys) {
			out = append(out, ev)
		}
	}
	return out
}

func inRange(lo, hi uint32) func(uint32) bool {
	return func(p uint32) bool { return p >= lo && p < hi }
}

func TestKernelConsoleRings(t *testing.T) {
	r := newFullTierRun(t)
	m := r.m
	base := saveFullCallState(m)
	frame := append([]byte(nil), conFrameBytes(m)...)
	poison := func() {
		for i := uint32(0); i < 2*conRingBytes; i++ {
			m.memory[conBufPhys+i] = 0xEE
		}
	}
	reset := func() {
		base.restore(m)
		copy(conFrameBytes(m), frame)
		poison()
	}

	t.Run("pending", func(t *testing.T) {
		for _, c := range []struct {
			name             string
			head, tail, want uint32
		}{
			{"empty", 0, 0, 0},
			{"three", 5, 2, 3},
			{"counter wrap", 2, 0xFFFFFFFE, 4},
			{"full", 1031, 7, conRingBytes},
		} {
			reset()
			setConWord(m, CON_IN_HEAD, c.head)
			setConWord(m, CON_IN_TAIL, c.tail)
			call := callConsole(t, r, "con_in_pending", 0, 0, nil)
			if call.result != c.want {
				t.Errorf("%s: W9 = %d, want %d", c.name, call.result, c.want)
			}
			if len(call.stores) != 0 {
				t.Errorf("%s: stored %+v", c.name, call.stores)
			}
		}
	})

	t.Run("flags", func(t *testing.T) {
		reset()
		setConWord(m, CON_IN_FLAGS, 5) // EOF | ATTACHED
		call := callConsole(t, r, "con_in_flags", 0, 0, nil)
		if call.result != 5 || len(call.stores) != 0 {
			t.Errorf("W9 = %d, stores %+v; want 5 and none", call.result, call.stores)
		}
	})

	popAllowed := inRange(conBufPhys, conBufPhys+2*conRingBytes)
	tailOnly := func(p uint32) bool { return p == conFrame+CON_IN_TAIL || popAllowed(p) }

	// pop runs con_in_pop and checks the copied bytes, the new tail, that head
	// is untouched, and that the tail store comes after every byte store.
	pop := func(t *testing.T, max uint32, want []byte, wantTail uint32) {
		t.Helper()
		head := conWord(m, CON_IN_HEAD)
		poison() // each pop writes from the start of the caller buffer
		call := callConsole(t, r, "con_in_pop", conBufVirt, max, tailOnly)
		t.Logf("con_in_pop(max=%d) returned %d in %d instructions", max, call.result, call.steps)
		if call.result != uint32(len(want)) {
			t.Fatalf("W9 = %d, want %d", call.result, len(want))
		}
		if got := m.memory[conBufPhys : conBufPhys+uint32(len(want))]; !bytes.Equal(got, want) {
			t.Errorf("copied %q, want %q", got, want)
		}
		if m.memory[conBufPhys+uint32(len(want))] != 0xEE {
			t.Error("con_in_pop wrote past the bytes it reports")
		}
		if got := conWord(m, CON_IN_TAIL); got != wantTail {
			t.Errorf("CON_IN_TAIL = %#x, want %#x", got, wantTail)
		}
		if got := conWord(m, CON_IN_HEAD); got != head {
			t.Errorf("CON_IN_HEAD changed to %#x", got)
		}
		if got := m.registers[w7]; got != conBufVirt+uint32(len(want)) {
			t.Errorf("W7 = %#x, want %#x", got, conBufVirt+uint32(len(want)))
		}
		out := outsideStack(call)
		if len(want) == 0 {
			if len(out) != 0 {
				t.Errorf("nothing copied but stored %+v", out)
			}
			return
		}
		if len(out) != len(want)+1 || out[len(out)-1].phys != conFrame+CON_IN_TAIL {
			t.Errorf("want %d byte stores then the tail store, got %+v", len(want), out)
		}
	}

	t.Run("pop empty", func(t *testing.T) {
		reset()
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 40, nil)
		pop(t, 16, nil, 40)
	})

	t.Run("pop max 0 consumes nothing", func(t *testing.T) {
		reset()
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 0, []byte("abc\n"))
		pop(t, 0, nil, 0)
	})

	t.Run("pop is bounded by max, then resumes", func(t *testing.T) {
		reset()
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 0, []byte("abc"))
		pop(t, 2, []byte("ab"), 2)
		pop(t, 2, []byte("c"), 3)
		pop(t, 2, nil, 3)
	})

	t.Run("pop stops after the first LF", func(t *testing.T) {
		reset()
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 0, []byte("hi\n\nyo\n"))
		pop(t, 64, []byte("hi\n"), 3)
		pop(t, 64, []byte("\n"), 4) // an empty line is one LF, never 0
		pop(t, 64, []byte("yo\n"), 7)
	})

	t.Run("pop across index wrap 0x3FF -> 0", func(t *testing.T) {
		reset()
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 0x3FD, []byte("wxyz!"))
		if conRingByte(m, conInBuf, 0x3FF) != 'y' || conRingByte(m, conInBuf, 0x400) != 'z' {
			t.Fatal("fixture did not wrap")
		}
		pop(t, 64, []byte("wxyz!"), 0x402)
	})

	t.Run("pop across 32-bit counter wrap", func(t *testing.T) {
		reset()
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 0xFFFFFFFE, []byte("ab\n"))
		pop(t, 64, []byte("ab\n"), 1)
	})

	t.Run("pop a full ring", func(t *testing.T) {
		reset()
		data := bytes.Repeat([]byte("0123456789abcdef"), int(conRingBytes/16))
		putRing(m, conInBuf, CON_IN_HEAD, CON_IN_TAIL, 0x200, data)
		pop(t, 2*conRingBytes, data, 0x200+conRingBytes)
	})

	t.Run("free", func(t *testing.T) {
		for _, c := range []struct {
			name             string
			head, tail, want uint32
		}{
			{"empty", 0, 0, conRingBytes},
			{"full", conRingBytes, 0, 0},
			{"partial", 10, 4, conRingBytes - 6},
			{"counter wrap", 3, 0xFFFFFFFF, conRingBytes - 4},
			{"tail past head reads full", 0, 5, 0},
		} {
			reset()
			setConWord(m, CON_OUT_HEAD, c.head)
			setConWord(m, CON_OUT_TAIL, c.tail)
			call := callConsole(t, r, "con_out_free", 0, 0, nil)
			if call.result != c.want {
				t.Errorf("%s: W9 = %d, want %d", c.name, call.result, c.want)
			}
			if len(call.stores) != 0 {
				t.Errorf("%s: stored %+v", c.name, call.stores)
			}
		}
	})

	pushAllowed := func(p uint32) bool {
		return p == conFrame+CON_OUT_HEAD || p == conFrame+CON_OUT_FLAGS || inRange(conOutBuf, conOutBuf+conRingBytes)(p)
	}

	// push copies data into the caller buffer, runs con_out_push and returns
	// the call. Flags are seeded with an unrelated bit to check OR semantics.
	push := func(t *testing.T, head, tail uint32, data []byte) fullCall {
		t.Helper()
		reset()
		setConWord(m, CON_OUT_HEAD, head)
		setConWord(m, CON_OUT_TAIL, tail)
		setConWord(m, CON_OUT_FLAGS, 0x80)
		copy(m.memory[conBufPhys:], data)
		call := callConsole(t, r, "con_out_push", conBufVirt, uint32(len(data)), pushAllowed)
		t.Logf("con_out_push(len=%d) returned %#x in %d instructions", len(data), call.result, call.steps)
		return call
	}

	accepted := func(t *testing.T, call fullCall, head uint32, data []byte) {
		t.Helper()
		if call.result != uint32(len(data)) {
			t.Fatalf("W9 = %#x, want %d", call.result, len(data))
		}
		for i, b := range data {
			if got := conRingByte(m, conOutBuf, head+uint32(i)); got != b {
				t.Errorf("ring[%#x] = %q, want %q", (head+uint32(i))&ConsoleRingIndexMask, got, b)
			}
		}
		if got := conWord(m, CON_OUT_HEAD); got != head+uint32(len(data)) {
			t.Errorf("CON_OUT_HEAD = %#x, want %#x", got, head+uint32(len(data)))
		}
		if got := conWord(m, CON_OUT_FLAGS); got != 0x80 {
			t.Errorf("CON_OUT_FLAGS = %#x, want 0x80 (no OVERFLOW on success)", got)
		}
		out := outsideStack(call)
		if len(data) == 0 {
			if len(out) != 0 {
				t.Errorf("length 0 stored %+v", out)
			}
			return
		}
		if len(out) != len(data)+1 || out[len(out)-1].phys != conFrame+CON_OUT_HEAD {
			t.Errorf("want %d byte stores then the head store, got %+v", len(data), out)
		}
	}

	refused := func(t *testing.T, call fullCall, head uint32, ringBefore []byte) {
		t.Helper()
		if call.result != conENOSPC {
			t.Fatalf("W9 = %#x, want -3", call.result)
		}
		if got := conWord(m, CON_OUT_HEAD); got != head {
			t.Errorf("CON_OUT_HEAD = %#x, want unchanged %#x", got, head)
		}
		if !bytes.Equal(m.memory[conOutBuf:conOutBuf+conRingBytes], ringBefore) {
			t.Error("refused push changed the output ring")
		}
		if got := conWord(m, CON_OUT_FLAGS); got != 0x80|conOverflow {
			t.Errorf("CON_OUT_FLAGS = %#x, want OVERFLOW set and bit 7 kept", got)
		}
		if out := outsideStack(call); len(out) != 1 || out[0].phys != conFrame+CON_OUT_FLAGS {
			t.Errorf("refusal should store only CON_OUT_FLAGS, got %+v", out)
		}
	}

	t.Run("push fits", func(t *testing.T) {
		accepted(t, push(t, 0, 0, []byte("hello\n")), 0, []byte("hello\n"))
	})

	t.Run("push length 0", func(t *testing.T) {
		accepted(t, push(t, 7, 7, nil), 7, nil)
	})

	t.Run("push fills the ring exactly", func(t *testing.T) {
		call := push(t, 1019, 0, []byte("abcde"))
		accepted(t, call, 1019, []byte("abcde"))
		if conWord(m, CON_OUT_HEAD)-conWord(m, CON_OUT_TAIL) != conRingBytes {
			t.Error("ring is not full after an exact fill")
		}
	})

	t.Run("push across index wrap 0x3FF -> 0", func(t *testing.T) {
		accepted(t, push(t, 0x3FD, 0x3FD, []byte("uvwxyz")), 0x3FD, []byte("uvwxyz"))
	})

	t.Run("push across 32-bit counter wrap", func(t *testing.T) {
		accepted(t, push(t, 0xFFFFFFFE, 0xFFFFFFF0, []byte("abcd")), 0xFFFFFFFE, []byte("abcd"))
	})

	t.Run("push refused when one byte short", func(t *testing.T) {
		reset()
		ring := append([]byte(nil), m.memory[conOutBuf:conOutBuf+conRingBytes]...)
		refused(t, push(t, 1021, 0, []byte("abcd")), 1021, ring)
	})

	t.Run("push refused on a full ring", func(t *testing.T) {
		reset()
		ring := append([]byte(nil), m.memory[conOutBuf:conOutBuf+conRingBytes]...)
		refused(t, push(t, conRingBytes, 0, []byte("x")), conRingBytes, ring)
	})

	t.Run("push refused when tail is past head", func(t *testing.T) {
		reset()
		ring := append([]byte(nil), m.memory[conOutBuf:conOutBuf+conRingBytes]...)
		refused(t, push(t, 0, 5, []byte("x")), 0, ring)
	})
}
