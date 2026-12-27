package machine

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	assembler "zepa-machine/cross-assembler"
)

const (
	initImageID       = ImageID(0x12345678)
	initHandlerBudget = 6_000_000
)

func prepareInitBootstrap(t *testing.T, m *Machine) []byte {
	t.Helper()
	code, err := assembler.RunAssembler("../asm/samples/exec_intermediate.asm")
	if err != nil {
		t.Fatalf("assemble exec intermediate bootstrap: %v", err)
	}
	if err := ValidateExecutableBootstrapLength(uint32(len(code))); err != nil {
		t.Fatalf("exec intermediate bootstrap length %d: %v", len(code), err)
	}

	putFullBootstrap(m, ControlProtocolVersion, uint32(ControlRegionStart), uint32(ImageWindowStart), uint32(TransferBufferStart))
	putFullControl(m, BootstrapExecutableLengthOffset, uint32(len(code)))
	copy(m.memory[uint32(ControlRegionStart)+ControlExecutableBytesOffset:], code)
	setFullHostReady(m, 1)
	return code
}

func stepInitRequestToUser(t *testing.T, r *asmSetupRun, imageID ImageID) (ControlResult, ControlEvent) {
	t.Helper()
	m := r.m
	m.RegisterKernelInitOperation()
	requestID, err := m.Submit(context.Background(), ControlRequest{
		Kind:    RequestInit,
		ImageID: imageID,
	})
	if err != nil {
		t.Fatalf("Submit(RequestInit) error = %v", err)
	}
	service(m)
	if got := m.registers[pc]; got != r.esaWant {
		t.Fatalf("RequestInit PC = %#x, want exception vector %#x", got, r.esaWant)
	}

	r.s.runBudget("RequestInit ASM handler", initHandlerBudget, "init handler step budget", func(inst Instruction, _ uint32) bool {
		return inst.opcode == MRET
	})
	m.mu.Lock()
	m.captureControlLocked()
	m.mu.Unlock()

	result, err := m.ReadResult(context.Background())
	if err != nil {
		t.Fatalf("ReadResult() error = %v", err)
	}
	event, err := m.ReadEvent(context.Background())
	if err != nil {
		t.Fatalf("ReadEvent() error = %v", err)
	}
	if result.RequestID != requestID || event.RequestID != requestID {
		t.Fatalf("request ID result/event = %d/%d, want %d", result.RequestID, event.RequestID, requestID)
	}
	if err := m.AckResult(context.Background(), result.ValidToken); err != nil {
		t.Fatalf("AckResult(%d) error = %v", result.ValidToken, err)
	}
	if err := m.AckEvent(context.Background(), event.ValidToken); err != nil {
		t.Fatalf("AckEvent(%d) error = %v", event.ValidToken, err)
	}
	return result, event
}

func TestKernelInitCreationCopiesBootstrapBeforePublication(t *testing.T) {
	r := newFullTierRun(t)
	m := r.m
	prepareFullImage(t, m, uint32(initImageID), 8)
	bootstrap := prepareInitBootstrap(t, m)

	// The first free slot is PID 0 after setup. Its first PTE begins invalid.
	if got := physWord(m, uint32(PCBVectorStart)+PCBPageTableOffset); got != 0 {
		t.Fatalf("PCB 0 first PTE before init = %#x, want 0", got)
	}
	// Keep distinct source sentinels so the copy cannot accidentally pass by
	// reading the image window or the old input transfer buffer.
	imageBefore := append([]byte(nil), m.memory[uint32(ImageWindowStart):uint32(ImageWindowStart)+12]...)
	bufferBefore := append([]byte(nil), m.memory[uint32(TransferBufferStart):uint32(TransferBufferStart)+16]...)
	bootstrapBefore := append([]byte(nil), m.memory[uint32(ControlRegionStart)+ControlExecutableBytesOffset:uint32(ControlRegionStart)+ControlExecutableBytesOffset+uint32(len(bootstrap))]...)

	sawPreparedBeforePublish := false
	preparedPC := kernelBoundary + r.k.label(t, "init_bootstrap_copied")
	successEventPC := kernelBoundary + r.k.label(t, "init_success_event_return")
	sawReadyBeforeSchedule := false
	r.s.onStep = append(r.s.onStep, func(_ Instruction, _ uint32) {
		if m.registers[pc] == preparedPC && !sawPreparedBeforePublish {
			sawPreparedBeforePublish = true
			if got := physWord(m, uint32(PCBVectorStart)+PCBFlagsOffset); got != 0 {
				t.Errorf("PCB 0 flags before bootstrap publication = %#x, want not schedulable", got)
			}
			if got, ack := physWord(m, uint32(ControlRegionStart)+ControlResultOffset+ResultValidTokenOffset),
				physWord(m, uint32(ControlRegionStart)+ControlResultOffset+ResultAckTokenOffset); got != ack {
				t.Errorf("result published before bootstrap copy completed: valid/ack = %d/%d", got, ack)
			}
			if got, ack := physWord(m, uint32(ControlRegionStart)+ControlEventOffset+EventValidTokenOffset),
				physWord(m, uint32(ControlRegionStart)+ControlEventOffset+EventAckTokenOffset); got != ack {
				t.Errorf("event published before bootstrap copy completed: valid/ack = %d/%d", got, ack)
			}
			physical, ok := m.lookupPhysical(0, pageSize)
			if !ok {
				t.Error("bootstrap destination page is not mapped before publication")
				return
			}
			page := m.memory[physical : physical+pageSize]
			if !bytes.Equal(page[:len(bootstrap)], bootstrap) {
				t.Errorf("copied bootstrap = %x, want %x", page[:len(bootstrap)], bootstrap)
			}
			if !bytes.Equal(page[len(bootstrap):], make([]byte, int(pageSize)-len(bootstrap))) {
				t.Error("unused bootstrap page bytes are not zero before publication")
			}
		}
		if m.registers[pc] == successEventPC && !sawReadyBeforeSchedule {
			sawReadyBeforeSchedule = true
			if got := physWord(m, uint32(PCBVectorStart)+PCBFlagsOffset); got != 9 {
				t.Errorf("PCB 0 flags before schedule = %#x, want ready state 9", got)
			}
			if got, ack := physWord(m, uint32(ControlRegionStart)+ControlResultOffset+ResultValidTokenOffset),
				physWord(m, uint32(ControlRegionStart)+ControlResultOffset+ResultAckTokenOffset); got != ack {
				t.Errorf("terminal result published before init-created event: valid/ack = %d/%d", got, ack)
			}
		}
	})

	result, event := stepInitRequestToUser(t, r, initImageID)
	if !sawPreparedBeforePublish {
		t.Fatalf("fixture never observed the fully copied but unpublished PCB; result=%+v event=%+v",
			result, event)
	}
	if !sawReadyBeforeSchedule {
		t.Fatal("fixture never observed the ready PCB before schedule")
	}
	if result.Kind != ResultInitCreated || result.Reason != ReasonNone || result.PID != 0 || result.ImageID != initImageID {
		t.Fatalf("init result = %+v, want created PID 0 for ImageID %#x", result, initImageID)
	}
	if event.Kind != EventInitCreated || event.Reason != ReasonNone || event.PID != 0 || event.ImageID != initImageID {
		t.Fatalf("init event = %+v, want created PID 0 for ImageID %#x", event, initImageID)
	}

	pcb := uint32(PCBVectorStart)
	for _, check := range []struct {
		name   string
		offset uint32
		want   uint32
	}{
		{"parent", PCBParentOffset, ^uint32(0)},
		{"child", PCBChildOffset, ^uint32(0)},
		{"previous sibling", PCBPreviousSiblingOffset, ^uint32(0)},
		{"next sibling", PCBNextSiblingOffset, ^uint32(0)},
		{"status address", PCBStatusAddressOffset, ^uint32(0)},
		{"W8", PCBW0Offset + 8*ControlWordBytes, uint32(initImageID)},
		{"PC", PCBProgramCounterOffset, 0},
		{"SP", PCBStackPointerOffset, kernelBoundary},
		{"SR", PCBStatusRegisterOffset, 56},
		{"flags", PCBFlagsOffset, 1}, // schedule changed ready (9) to running (1)
		{"pages used", PCBPagesUsedOffset, 1},
	} {
		if got := physWord(m, pcb+check.offset); got != check.want {
			t.Errorf("PCB 0 %s = %#x, want %#x", check.name, got, check.want)
		}
	}
	for reg := uint32(0); reg < 10; reg++ {
		want := uint32(0)
		if reg == 8 {
			want = uint32(initImageID)
		}
		if got := physWord(m, pcb+PCBW0Offset+reg*ControlWordBytes); got != want {
			t.Errorf("PCB 0 W%d = %#x, want %#x", reg, got, want)
		}
	}
	if got := physWord(m, uint32(ControlRegionStart)+ControlRequestOffset+RequestAckTokenOffset); got != 1 {
		t.Errorf("request ack token = %d, want 1", got)
	}

	pte := physWord(m, pcb+PCBPageTableOffset)
	if pte&isPteMappedMask == 0 {
		t.Fatalf("PCB 0 page-zero PTE = %#x, want mapped", pte)
	}
	frame := pte & pteFrameMask
	if got := physWord(m, uint32(BitmapStart)+(frame/32)*4); got&(1<<(frame%32)) == 0 {
		t.Errorf("bootstrap frame %d is not reserved in bitmap", frame)
	}
	physical, ok := m.lookupPhysical(0, pageSize)
	if !ok {
		t.Fatal("user page zero is not mapped after init")
	}
	page := m.memory[physical : physical+pageSize]
	if !bytes.Equal(page[:len(bootstrap)], bootstrap) {
		t.Errorf("user bootstrap = %x, want %x", page[:len(bootstrap)], bootstrap)
	}
	if !bytes.Equal(page[len(bootstrap):], make([]byte, int(pageSize)-len(bootstrap))) {
		t.Error("unused user page bytes are not zero")
	}
	if !bytes.Equal(bootstrapBefore, m.memory[uint32(ControlRegionStart)+ControlExecutableBytesOffset:uint32(ControlRegionStart)+ControlExecutableBytesOffset+uint32(len(bootstrap))]) {
		t.Error("control bootstrap source changed during init")
	}
	if !bytes.Equal(imageBefore, m.memory[uint32(ImageWindowStart):uint32(ImageWindowStart)+12]) {
		t.Error("validated image window changed during init")
	}
	if !bytes.Equal(bufferBefore, m.memory[uint32(TransferBufferStart):uint32(TransferBufferStart)+16]) {
		t.Error("legacy transfer buffer changed during typed init")
	}

	// The real scheduler's MRET installed the new user context.
	if m.isKernelMode() || m.registers[pc] != 0 || m.registers[sp] != kernelBoundary ||
		m.registers[sr] != 56 || m.registers[w8] != uint32(initImageID) {
		t.Errorf("first user context: kernel=%t PC=%#x SP=%#x SR=%#x W8=%#x",
			m.isKernelMode(), m.registers[pc], m.registers[sp], m.registers[sr], m.registers[w8])
	}
}

func TestKernelInitCreationRejectsUnavailableImage(t *testing.T) {
	r := newFullTierRun(t)
	m := r.m
	prepareFullImage(t, m, uint32(initImageID), 8)
	prepareInitBootstrap(t, m)

	result, event := stepInitRequestToUser(t, r, 0)
	if result.Kind != ResultInitFailed || result.Reason != ReasonImageUnavailable ||
		result.PID != ^uint32(0) || result.ImageID != 0 {
		t.Fatalf("invalid init result = %+v, want unavailable image without a PID", result)
	}
	if event.Kind != EventInitFailed || event.Reason != ReasonImageUnavailable ||
		event.PID != ^uint32(0) || event.ImageID != 0 {
		t.Fatalf("invalid init event = %+v, want unavailable image without a PID", event)
	}
	if got := physWord(m, uint32(PCBVectorStart)+PCBFlagsOffset); got&1 != 0 {
		t.Errorf("PCB 0 flags after rejected request = %#x, want is_mapped clear", got)
	}
	if got := physWord(m, uint32(PCBVectorStart)+PCBPageTableOffset); got != 0 {
		t.Errorf("PCB 0 page table changed after rejected request: %#x", got)
	}
	if got := binary.LittleEndian.Uint32(m.memory[uint32(ControlRegionStart)+ControlStatusOffset+StatusPhaseOffset:]); got != uint32(PhaseReady) {
		t.Errorf("status phase after rejection = %d, want ready", got)
	}
}

func TestKernelInitCreationRejectsNoPCBAndNoFrames(t *testing.T) {
	r := newFullTierRun(t)
	m := r.m
	prepareFullImage(t, m, uint32(initImageID), 8)
	prepareInitBootstrap(t, m)

	// Leave one valid runnable process in the only configured slot. The last
	// frame above the 1 GiB kernel reservation backs its page zero.
	const occupiedFrame = uint32(PhysicalMemoryEnd) / pageSize
	pcb0 := uint32(PCBVectorStart)
	putPhysWord(m, uint32(GlobalAddress(GlobalMaxProcessesOffset)), 1)
	putPhysWord(m, pcb0+PCBPageTableOffset, isPteMappedMask|occupiedFrame)
	putPhysWord(m, pcb0+PCBPagesUsedOffset, 1)
	putPhysWord(m, pcb0+PCBFlagsOffset, 9)
	putPhysWord(m, pcb0+PCBProgramCounterOffset, 0)
	putPhysWord(m, pcb0+PCBStackPointerOffset, kernelBoundary)
	putPhysWord(m, pcb0+PCBStatusRegisterOffset, 56)
	bitmapWord := uint32(BitmapStart) + occupiedFrame/32*ControlWordBytes
	putPhysWord(m, bitmapWord, physWord(m, bitmapWord)|(1<<(occupiedFrame%32)))

	result, event := stepInitRequestToUser(t, r, initImageID)
	if result.Kind != ResultInitFailed || result.Reason != ReasonNoPCB || result.PID != ^uint32(0) {
		t.Fatalf("no-PCB result = %+v, want init-failed/no-pcb without a PID", result)
	}
	if event.Kind != EventInitFailed || event.Reason != ReasonNoPCB || event.PID != ^uint32(0) {
		t.Fatalf("no-PCB event = %+v, want init-failed/no-pcb without a PID", event)
	}
	if got := physWord(m, pcb0+PCBFlagsOffset); got&1 == 0 {
		t.Errorf("occupied PCB 0 lost its mapped bit: flags=%#x", got)
	}
	if got := physWord(m, uint32(PCBVectorStart)+PCBStride+PCBFlagsOffset); got&1 != 0 {
		t.Errorf("PCB 1 became schedulable after no-PCB rejection: flags=%#x", got)
	}

	// Expose a second free PCB but no free physical frames. map_page must fail
	// without publishing PID 1 or leaving its page table/counter partially set.
	putPhysWord(m, uint32(GlobalAddress(GlobalMaxProcessesOffset)), 2)
	result, event = stepInitRequestToUser(t, r, initImageID)
	if result.Kind != ResultInitFailed || result.Reason != ReasonNoFrames || result.PID != ^uint32(0) {
		t.Fatalf("no-frames result = %+v, want init-failed/no-frames without a PID", result)
	}
	if event.Kind != EventInitFailed || event.Reason != ReasonNoFrames || event.PID != ^uint32(0) {
		t.Fatalf("no-frames event = %+v, want init-failed/no-frames without a PID", event)
	}
	pcb1 := uint32(PCBVectorStart) + PCBStride
	if got := physWord(m, pcb1+PCBFlagsOffset); got&1 != 0 {
		t.Errorf("PCB 1 became schedulable after allocation failure: flags=%#x", got)
	}
	if got := physWord(m, pcb1+PCBPagesUsedOffset); got != 0 {
		t.Errorf("PCB 1 pages_used after allocation failure = %d, want 0", got)
	}
	if got := physWord(m, pcb1+PCBPageTableOffset); got != 0 {
		t.Errorf("PCB 1 page table after allocation failure = %#x, want 0", got)
	}
}
