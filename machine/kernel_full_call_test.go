package machine

import (
	"encoding/binary"
	"testing"
)

// F2-10 test support: direct calls of kernel helpers on the F2-07 full tier.
//
// The full tier runs the real setup on 1 GiB + 4 KiB, so the KPTR, the
// memory-size global and the control map are the production ones. A call
// sets the caller-side state the helper ABI requires (kernel mode, MMU on,
// interrupts off, SP on the kernel stack, W8 = continuation), steps the real
// instructions from the helper label until PC reaches the continuation, and
// records every load and store. Entering exception_supervisor fails the test,
// and the stepper itself fails on any access that does not translate.

const (
	// fullCallBudget bounds one helper call. The validator walks at most 16
	// KPTR words and the publisher has no loop, so a few hundred instructions
	// suffice; the margin keeps a runaway loop from looking like a hang.
	fullCallBudget = 20_000
	// fullCallFrameWords bounds the stack frame a helper may use (design D2).
	fullCallFrameWords = 8
	// fullWindowFrame is the frame number of the first image-window page.
	fullWindowFrame = uint32(ImageWindowStart) / pageSize
	fullWindowPages = uint32(ImageWindowEnd-ImageWindowStart) / pageSize
)

// fullCall is the observed outcome of one direct helper call.
type fullCall struct {
	result uint32
	loads  []asmAccessEvent
	stores []asmAccessEvent
	steps  int
}

// fullCallState is the RAM a helper call may read or a case may change:
// the control map with the image window, the window's KPTR words, the
// memory-size global and the top kernel-stack page. Restoring it between
// table cases lets one setup run serve every case.
type fullCallState struct {
	control []byte
	ptes    []byte
	memSize uint32
	stack   []byte
}

func fullStateRanges() (control, ptes, stack [2]uint32) {
	control = [2]uint32{uint32(ControlRegionStart), uint32(ImageWindowEnd)}
	ptes = [2]uint32{asmKPTR + fullWindowFrame*4, asmKPTR + (fullWindowFrame+fullWindowPages)*4}
	stack = [2]uint32{uint32(KernelStackEnd) - pageSize, uint32(KernelStackEnd)}
	return
}

func saveFullCallState(m *Machine) fullCallState {
	c, p, s := fullStateRanges()
	return fullCallState{
		control: append([]byte(nil), m.memory[c[0]:c[1]]...),
		ptes:    append([]byte(nil), m.memory[p[0]:p[1]]...),
		memSize: physWord(m, uint32(GlobalAddress(GlobalMemorySizeOffset))),
		stack:   append([]byte(nil), m.memory[s[0]:s[1]]...),
	}
}

func (st fullCallState) restore(m *Machine) {
	c, p, s := fullStateRanges()
	copy(m.memory[c[0]:c[1]], st.control)
	copy(m.memory[p[0]:p[1]], st.ptes)
	putFullCallPhysWord(m, uint32(GlobalAddress(GlobalMemorySizeOffset)), st.memSize)
	copy(m.memory[s[0]:s[1]], st.stack)
}

func putFullCallPhysWord(m *Machine, addr, value uint32) {
	binary.LittleEndian.PutUint32(m.memory[addr:addr+4], value)
}

// setFullCallerSentinels puts distinct values in every register the helper
// ABI preserves, plus the clobberable ones, and returns the preserved set.
// ESA keeps the real exception_supervisor address so an exception raised by
// the helper lands where callFullHelper detects it.
func setFullCallerSentinels(r *asmSetupRun) map[Register]uint32 {
	regs := r.m.registers
	regs[w0], regs[w1], regs[w2], regs[w3], regs[w4] = 0x10101010, 0x21212121, 0x32323232, 0x43434343, 0x54545454
	regs[w5], regs[w6], regs[w7], regs[w9] = 0x65656565, 0x76767676, 0x87878787, 0x98989898
	regs[k0], regs[k1] = 0xC0FFEE00, 0x0BADF00D
	regs[ecr], regs[esa], regs[esr], regs[epc], regs[efa] = 3, r.esaWant, 0x28, 0x40, 0xDEADBEE0
	regs[w8] = kernelBoundary + r.k.labels["loop"]
	regs[sp] = asmKernelStackTop
	regs[sr] = 32 | 4 // kernel mode, MMU on, interrupts off, a comparison flag set
	saved := map[Register]uint32{}
	for _, reg := range preservedRegisters {
		saved[reg] = regs[reg]
	}
	return saved
}

// assertFullPreserved checks the preserved registers and the SR bits other
// than the comparison flags.
func assertFullPreserved(t *testing.T, m *Machine, saved map[Register]uint32) {
	t.Helper()
	for _, reg := range preservedRegisters {
		if got := m.registers[reg]; got != saved[reg] {
			t.Errorf("register %s = %#x, want preserved %#x", getRegisterName(reg), got, saved[reg])
		}
	}
	if got := m.registers[sr] &^ 7; got != 32 {
		t.Errorf("SR non-comparison bits = %#x, want 0x20", got)
	}
}

// callFullHelper runs the helper at label with the registers already set by
// the caller and returns when PC reaches the W8 continuation.
func callFullHelper(t *testing.T, r *asmSetupRun, label string) fullCall {
	t.Helper()
	m := r.m
	cont := kernelBoundary + r.k.label(t, "loop")
	if m.registers[w8] != cont {
		t.Fatalf("W8 = %#x, want continuation loop %#x", m.registers[w8], cont)
	}
	m.registers[pc] = kernelBoundary + r.k.label(t, label)

	var call fullCall
	start := r.s.steps
	loads, stores := r.s.onLoad, r.s.onStore
	r.s.onLoad = append(append([]func(asmAccessEvent){}, loads...), func(ev asmAccessEvent) { call.loads = append(call.loads, ev) })
	r.s.onStore = append(append([]func(asmAccessEvent){}, stores...), func(ev asmAccessEvent) { call.stores = append(call.stores, ev) })
	defer func() { r.s.onLoad, r.s.onStore = loads, stores }()

	r.s.run("call "+label, fullCallBudget, func(Instruction, uint32) bool {
		if m.registers[pc] == r.esaWant {
			r.s.fail(label + " raised an exception")
		}
		return m.registers[pc] == cont
	})
	call.result = m.registers[w9]
	call.steps = r.s.steps - start
	return call
}

// inFullStackFrame reports whether a physical address lies in the bounded
// helper frame directly below the kernel stack top.
func inFullStackFrame(phys uint32) bool {
	top := uint32(KernelStackEnd)
	return phys >= top-fullCallFrameWords*4 && phys < top
}

// assertStoresWithin fails on any store outside the helper frame that allowed
// does not accept.
func assertStoresWithin(t *testing.T, r *asmSetupRun, call fullCall, allowed func(phys uint32) bool) {
	t.Helper()
	for _, ev := range call.stores {
		if inFullStackFrame(ev.phys) || (allowed != nil && allowed(ev.phys)) {
			continue
		}
		t.Errorf("store at step %d to %#x (physical %#x) from %s is outside the allowed range",
			ev.step, ev.virt, ev.phys, nearestLabel(r.k.labels, ev.pc))
	}
}

// Control-map preparation on the full tier.

func setFullHostReady(m *Machine, ready uint32) {
	putFullControl(m, ControlBootstrapOffset+BootstrapReadyOffset, ready)
}

func setFullDescriptorValid(m *Machine, valid uint32) {
	putFullControl(m, ControlImageDescriptorOffset+DescriptorValidOffset, valid)
}

// windowPTEAddr is the physical address of the KPTR word that maps window page i.
func windowPTEAddr(i uint32) uint32 { return asmKPTR + (fullWindowFrame+i)*4 }

func setWindowPTE(m *Machine, i, pte uint32) { putFullCallPhysWord(m, windowPTEAddr(i), pte) }

// prepareFullImage publishes a host bootstrap with Ready = 1, an image of the
// given payload length with recognisable bytes, and a valid descriptor.
func prepareFullImage(t *testing.T, m *Machine, imageID, length uint32) {
	t.Helper()
	putFullBootstrap(m, ControlProtocolVersion, uint32(ControlRegionStart), uint32(ImageWindowStart), uint32(TransferBufferStart))
	setFullHostReady(m, 1)
	image := make([]byte, length)
	for i := range image {
		image[i] = byte(0xA0 + i%16)
	}
	putFullImage(t, m, image)
	putFullDescriptor(m, imageID, length, uint32(ImageWindowStart), 1, 5, 4)
}

// TestKernelFullCallSelfTest checks the runner on an existing helper path:
// page_release rejects W7 = 0 before any table access, returns W9 = 5 at the
// continuation and restores every preserved register.
func TestKernelFullCallSelfTest(t *testing.T) {
	r := newFullTierRun(t)
	saved := setFullCallerSentinels(r)
	r.m.registers[w7], r.m.registers[w6] = 0, 80
	call := callFullHelper(t, r, "page_release")
	if call.result != 5 {
		t.Fatalf("page_release(W7=0) W9 = %d, want 5", call.result)
	}
	assertFullPreserved(t, r.m, saved)
	if len(call.stores) == 0 {
		t.Fatal("page_release pushed nothing; the store trace is not recording")
	}
	// page_release saves 7 registers and reserves 5 locals: 12 words, more than
	// the F2-10 frame bound, so check its own frame here.
	top := uint32(KernelStackEnd)
	for _, ev := range call.stores {
		if ev.phys < top-12*4 || ev.phys >= top {
			t.Errorf("store to %#x outside page_release's 12-word frame", ev.phys)
		}
	}
	t.Logf("page_release rejected W7=0 in %d instructions", call.steps)
}
