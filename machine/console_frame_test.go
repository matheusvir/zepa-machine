package machine

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

type layoutRegion struct {
	name       string
	start, end PhysicalAddress
}

type consoleFrameSpec struct {
	phys, end     PhysicalAddress
	size          uint32
	kernelVA      VirtualAddress
	frameIndex    uint32
	bitmapWord    PhysicalAddress
	bitmapBitMask uint32
	ringBytes     uint32
	ringMask      uint32
	inHead        uint32
	inTail        uint32
	inFlags       uint32
	inBuf         uint32
	outHead       uint32
	outTail       uint32
	outFlags      uint32
	outBuf        uint32
}

var consoleHeaderOffsets = []struct {
	name   string
	offset uint32
}{
	{"CON_IN_HEAD", CON_IN_HEAD},
	{"CON_IN_TAIL", CON_IN_TAIL},
	{"CON_IN_FLAGS", CON_IN_FLAGS},
	{"CON_OUT_HEAD", CON_OUT_HEAD},
	{"CON_OUT_TAIL", CON_OUT_TAIL},
	{"CON_OUT_FLAGS", CON_OUT_FLAGS},
}

func f201KernelRegions() []layoutRegion {
	return []layoutRegion{
		{"code", KernelCodeStart, KernelCodeEnd},
		{"globals", KernelGlobalsStart, KernelGlobalsEnd},
		{"pcbs", PCBVectorStart, PCBVectorEnd},
		{"page table", KernelPageTableStart, KernelPageTableEnd},
		{"bitmap", BitmapStart, BitmapEnd},
		{"stack", KernelStackStart, KernelStackEnd},
		{"control", ControlRegionStart, ControlRegionEnd},
		{"image", ImageWindowStart, ImageWindowEnd},
		{"buffer", TransferBufferStart, TransferBufferEnd},
	}
}

func defaultConsoleFrameSpec() consoleFrameSpec {
	return consoleFrameSpec{
		phys:          ConsoleFramePhys,
		end:           ConsoleFrameEnd,
		size:          ConsoleFrameSize,
		kernelVA:      ConsoleKernelVA,
		frameIndex:    ConsoleFrameIndex,
		bitmapWord:    ConsoleBitmapWordPhys,
		bitmapBitMask: ConsoleBitmapBitMask,
		ringBytes:     ConsoleRingBytes,
		ringMask:      ConsoleRingIndexMask,
		inHead:        CON_IN_HEAD,
		inTail:        CON_IN_TAIL,
		inFlags:       CON_IN_FLAGS,
		inBuf:         CON_IN_BUF,
		outHead:       CON_OUT_HEAD,
		outTail:       CON_OUT_TAIL,
		outFlags:      CON_OUT_FLAGS,
		outBuf:        CON_OUT_BUF,
	}
}

func putPhysWord(m *Machine, addr, val uint32) {
	binary.LittleEndian.PutUint32(m.memory[addr:addr+4], val)
}

func validateConsoleFrameSpec(spec consoleFrameSpec, regions []layoutRegion) error {
	if spec.size != pageSize || spec.phys >= spec.end || uint32(spec.end-spec.phys) != spec.size {
		return fmt.Errorf("console frame bounds [%#x, %#x) size %#x invalid (want %#x)", spec.phys, spec.end, spec.size, pageSize)
	}
	if uint32(spec.phys)%pageSize != 0 {
		return fmt.Errorf("console frame %#x is not %#x-aligned", spec.phys, pageSize)
	}
	if wantIdx := uint32(spec.phys) >> 12; spec.frameIndex != wantIdx {
		return fmt.Errorf("console frame index %#x, want %#x", spec.frameIndex, wantIdx)
	}
	if wantVA, ok := ToKernelVirtual(spec.phys); !ok || spec.kernelVA != wantVA {
		return fmt.Errorf("console kernel VA %#x, want %#x (valid=%t)", spec.kernelVA, wantVA, ok)
	}
	if wantWord := BitmapStart + PhysicalAddress((spec.frameIndex/32)*4); spec.bitmapWord != wantWord {
		return fmt.Errorf("console bitmap word %#x, want %#x", spec.bitmapWord, wantWord)
	}
	if wantMask := uint32(1) << (spec.frameIndex % 32); spec.bitmapBitMask != wantMask {
		return fmt.Errorf("console bitmap bit mask %#x, want %#x", spec.bitmapBitMask, wantMask)
	}
	if spec.ringBytes == 0 || spec.ringBytes&(spec.ringBytes-1) != 0 || spec.ringMask != spec.ringBytes-1 {
		return fmt.Errorf("console ring bytes %#x / mask %#x must be power-of-two", spec.ringBytes, spec.ringMask)
	}

	spans := []struct {
		name  string
		start uint32
		size  uint32
		word  bool
	}{
		{"CON_IN_HEAD", spec.inHead, 4, true},
		{"CON_IN_TAIL", spec.inTail, 4, true},
		{"CON_IN_FLAGS", spec.inFlags, 4, true},
		{"CON_IN_BUF", spec.inBuf, spec.ringBytes, false},
		{"CON_OUT_HEAD", spec.outHead, 4, true},
		{"CON_OUT_TAIL", spec.outTail, 4, true},
		{"CON_OUT_FLAGS", spec.outFlags, 4, true},
		{"CON_OUT_BUF", spec.outBuf, spec.ringBytes, false},
	}
	for i, a := range spans {
		if a.word && a.start%4 != 0 {
			return fmt.Errorf("%s offset %#x is not 4-byte aligned", a.name, a.start)
		}
		end := uint64(a.start) + uint64(a.size)
		if end > uint64(spec.size) {
			return fmt.Errorf("%s [%#x, %#x) exceeds frame size %#x", a.name, a.start, end, spec.size)
		}
		for j := i + 1; j < len(spans); j++ {
			b := spans[j]
			bEnd := uint64(b.start) + uint64(b.size)
			if uint64(a.start) < bEnd && uint64(b.start) < end {
				return fmt.Errorf("%s [%#x, %#x) overlaps %s [%#x, %#x)", a.name, a.start, end, b.name, b.start, bEnd)
			}
		}
	}

	for _, r := range regions {
		if r.start >= r.end {
			return fmt.Errorf("layout region %s has invalid bounds [%#x, %#x)", r.name, r.start, r.end)
		}
		if spec.phys < r.end && r.start < spec.end {
			return fmt.Errorf("console frame [%#x, %#x) overlaps %s [%#x, %#x)", spec.phys, spec.end, r.name, r.start, r.end)
		}
	}
	return nil
}

func validateConsoleBootState(m *Machine) error {
	if m == nil || len(m.memory) < int(ConsoleFrameEnd) {
		return fmt.Errorf("machine backing too small for console frame end %#x", ConsoleFrameEnd)
	}
	if word := physWord(m, uint32(ConsoleBitmapWordPhys)); word&ConsoleBitmapBitMask == 0 {
		return fmt.Errorf("console bitmap word %#x = %#x, missing reservation bit %#x", ConsoleBitmapWordPhys, word, ConsoleBitmapBitMask)
	}
	pteAddr := asmKPTR + ConsoleFrameIndex*4
	wantPTE := isPteMappedMask | ConsoleFrameIndex
	if gotPTE := physWord(m, pteAddr); gotPTE != wantPTE {
		return fmt.Errorf("console KPTR entry at %#x = %#x, want %#x", pteAddr, gotPTE, wantPTE)
	}
	if phys, ok := m.lookupPhysical(uint32(ConsoleKernelVA), 4); !ok || phys != uint32(ConsoleFramePhys) {
		return fmt.Errorf("lookupPhysical(%#x) = (%#x, %t), want (%#x, true)", ConsoleKernelVA, phys, ok, ConsoleFramePhys)
	}
	for _, h := range consoleHeaderOffsets {
		if got := physWord(m, uint32(ConsoleFramePhys)+h.offset); got != 0 {
			return fmt.Errorf("console header %s (+%#03x) = %#x, want 0", h.name, h.offset, got)
		}
	}
	return nil
}

func TestConsoleFrame(t *testing.T) {
	t.Run("ConstantsAndDisjointRegions", func(t *testing.T) {
		if ConsoleFramePhys != 0x3012A000 || ConsoleFrameEnd != 0x3012B000 || ConsoleFrameSize != 0x1000 {
			t.Fatalf("console frame bounds [%#x, %#x) size %#x", ConsoleFramePhys, ConsoleFrameEnd, ConsoleFrameSize)
		}
		if ConsoleKernelVA != 0xF012A000 {
			t.Fatalf("ConsoleKernelVA = %#x, want 0xF012A000", ConsoleKernelVA)
		}
		if va, ok := ToKernelVirtual(ConsoleFramePhys); !ok || va != ConsoleKernelVA {
			t.Fatalf("ToKernelVirtual(%#x) = (%#x, %t), want (%#x, true)", ConsoleFramePhys, va, ok, ConsoleKernelVA)
		}
		wantOffsets := []struct {
			name      string
			got, want uint32
		}{
			{"CON_IN_HEAD", CON_IN_HEAD, 0x000},
			{"CON_IN_TAIL", CON_IN_TAIL, 0x004},
			{"CON_IN_FLAGS", CON_IN_FLAGS, 0x008},
			{"CON_IN_BUF", CON_IN_BUF, 0x010},
			{"CON_OUT_HEAD", CON_OUT_HEAD, 0x410},
			{"CON_OUT_TAIL", CON_OUT_TAIL, 0x414},
			{"CON_OUT_FLAGS", CON_OUT_FLAGS, 0x418},
			{"CON_OUT_BUF", CON_OUT_BUF, 0x420},
		}
		for _, pair := range wantOffsets {
			if pair.got != pair.want {
				t.Fatalf("%s = %#x, want %#x", pair.name, pair.got, pair.want)
			}
		}
		if ConsoleRingBytes != 1024 || ConsoleRingIndexMask != 0x3FF {
			t.Fatalf("ring bytes=%d mask=%#x, want 1024 and 0x3FF", ConsoleRingBytes, ConsoleRingIndexMask)
		}
		if ConsoleFrameIndex != 0x3012A || ConsoleBitmapWordPhys != 0x3010F048 || ConsoleBitmapBitMask != 0x00000400 {
			t.Fatalf("bitmap index=%#x word=%#x mask=%#x", ConsoleFrameIndex, ConsoleBitmapWordPhys, ConsoleBitmapBitMask)
		}
		if err := validateConsoleFrameSpec(defaultConsoleFrameSpec(), f201KernelRegions()); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("BootReservationPTEAndZeroedHeaders", func(t *testing.T) {
		r := newASMSetupRun(t)
		for _, h := range consoleHeaderOffsets {
			putPhysWord(r.m, uint32(ConsoleFramePhys)+h.offset, 0xDEADBEEF)
		}
		readyAddr := asmStatusAddr + StatusReadyOffset
		readyChecked := false
		var readyErr error
		r.s.onStep = append(r.s.onStep, func(Instruction, uint32) {
			if !readyChecked && physWord(r.m, readyAddr) == 1 {
				readyChecked = true
				readyErr = validateConsoleBootState(r.m)
			}
		})

		r.runSetup()

		if !readyChecked {
			t.Fatal("setup never set status.ready")
		}
		if readyErr != nil {
			t.Fatalf("console boot state at status.ready: %v", readyErr)
		}
		if len(r.storesAfterReady) != 0 {
			t.Fatalf("setup stored after status.ready: %+v", r.storesAfterReady)
		}
		if err := validateConsoleBootState(r.m); err != nil {
			t.Fatalf("console boot state after setup: %v", err)
		}
		if word := physWord(r.m, 0x3010F048); word&0x00000400 == 0 {
			t.Fatalf("bitmap word 0x3010F048 = %#x, want bit 0x00000400 set", word)
		}
		if pte := physWord(r.m, asmKPTR+ConsoleFrameIndex*4); pte != isPteMappedMask|ConsoleFrameIndex {
			t.Fatalf("KPTR[0x3012A] = %#x, want %#x", pte, isPteMappedMask|ConsoleFrameIndex)
		}
		if phys, ok := r.m.lookupPhysical(uint32(ConsoleKernelVA), 4); !ok || phys != uint32(ConsoleFramePhys) {
			t.Fatalf("lookupPhysical(%#x) = (%#x, %t), want (%#x, true)", ConsoleKernelVA, phys, ok, ConsoleFramePhys)
		}
		for _, h := range consoleHeaderOffsets {
			if got := physWord(r.m, uint32(ConsoleFramePhys)+h.offset); got != 0 {
				t.Fatalf("%s (+%#03x) = %#x after setup, want 0", h.name, h.offset, got)
			}
		}
	})

	t.Run("MapPageNeverReturnsConsoleFrame", func(t *testing.T) {
		r := newASMSetupRun(t)
		r.runSetup()
		m, s := r.m, r.s
		mapPage := kernelBoundary + r.k.label(t, "map_page")
		loop := kernelBoundary + r.k.label(t, "loop")
		userPT := uint32(PCBVectorStart) + PCBPageTableOffset

		// Mark frames >= 0x3012B in succeeding bitmap words free while leaving [0, 0x3012A) occupied.
		for addr := uint32(ConsoleBitmapWordPhys) + 4; addr < asmBitmap+asmKernelFrames/8; addr += 4 {
			putPhysWord(m, addr, 0)
		}
		callMapPage := func(pageID uint32) {
			m.registers[uptr] = userPT
			m.registers[w9] = pageID
			m.registers[w8] = loop
			m.registers[pc] = mapPage
			s.run("map_page", asmHandlerBudget, func(Instruction, uint32) bool { return m.registers[pc] == loop })
		}

		// Negative control: clear bit 0x00000400 so 0x3012A is free and verify map_page takes it.
		putPhysWord(m, uint32(ConsoleBitmapWordPhys), ConsoleBitmapBitMask-1)
		putPhysWord(m, userPT, 0)
		callMapPage(0)
		if m.registers[w9] != 0 {
			t.Fatalf("negative control map_page returned W9=%#x, want 0", m.registers[w9])
		}
		if pte := physWord(m, userPT); pte != isPteMappedMask|ConsoleFrameIndex {
			t.Fatalf("negative control mapped PTE %#x, want %#x", pte, isPteMappedMask|ConsoleFrameIndex)
		}

		// Positive check (user page): 0x3012A reserved, 0x3012B free -> skips 0x3012A, maps 0x3012B.
		putPhysWord(m, uint32(ConsoleBitmapWordPhys), (ConsoleBitmapBitMask-1)|ConsoleBitmapBitMask)
		putPhysWord(m, userPT, 0)
		callMapPage(0)
		if m.registers[w9] != 0 {
			t.Fatalf("user map_page returned W9=%#x, want 0", m.registers[w9])
		}
		wantNextPTE := isPteMappedMask | (ConsoleFrameIndex + 1)
		if pte := physWord(m, userPT); pte != wantNextPTE {
			t.Fatalf("user map_page mapped PTE %#x, want %#x (frame 0x3012B)", pte, wantNextPTE)
		}

		// Positive check (kernel page): 0x3012A reserved, 0x3012B free -> skips 0x3012A, maps 0x3012B.
		putPhysWord(m, uint32(ConsoleBitmapWordPhys), (ConsoleBitmapBitMask-1)|ConsoleBitmapBitMask)
		callMapPage(0xC0000)
		if m.registers[w9] != 0 {
			t.Fatalf("kernel map_page returned W9=%#x, want 0", m.registers[w9])
		}
		if m.registers[w7] != wantNextPTE || physWord(m, asmKPTR) != wantNextPTE {
			t.Fatalf("kernel map_page W7=%#x KPTR[0]=%#x, want %#x (frame 0x3012B)", m.registers[w7], physWord(m, asmKPTR), wantNextPTE)
		}
	})

	t.Run("NegativeCasesAndExpectedErrors", func(t *testing.T) {
		regions := f201KernelRegions()
		specForPhys := func(phys PhysicalAddress) consoleFrameSpec {
			s := defaultConsoleFrameSpec()
			s.phys = phys
			s.end = phys + PhysicalAddress(ConsoleFrameSize)
			s.kernelVA, _ = ToKernelVirtual(phys)
			s.frameIndex = uint32(phys) >> 12
			s.bitmapWord = BitmapStart + PhysicalAddress((s.frameIndex/32)*4)
			s.bitmapBitMask = 1 << (s.frameIndex % 32)
			return s
		}

		if err := validateConsoleFrameSpec(specForPhys(0x30129000), regions); err == nil {
			t.Fatal("expected error for frame overlapping BitmapEnd")
		}
		if err := validateConsoleFrameSpec(specForPhys(KernelStackStart), regions); err == nil {
			t.Fatal("expected error for frame overlapping KernelStackStart")
		}

		draft2048 := defaultConsoleFrameSpec()
		draft2048.ringBytes = 2048
		draft2048.ringMask = 2047
		draft2048.outBuf = 0x820
		if err := validateConsoleFrameSpec(draft2048, regions); err == nil {
			t.Fatal("expected error for 2048-byte rings exceeding 4 KiB frame")
		}

		overlappingRings := defaultConsoleFrameSpec()
		overlappingRings.outBuf = CON_IN_BUF + 512
		if err := validateConsoleFrameSpec(overlappingRings, regions); err == nil {
			t.Fatal("expected error for overlapping in/out rings")
		}

		r := newASMSetupRun(t)
		r.runSetup()
		m := r.m

		origBitmap := physWord(m, uint32(ConsoleBitmapWordPhys))
		putPhysWord(m, uint32(ConsoleBitmapWordPhys), origBitmap&^ConsoleBitmapBitMask)
		if err := validateConsoleBootState(m); err == nil {
			t.Fatal("expected error when console bitmap bit is cleared")
		}
		putPhysWord(m, uint32(ConsoleBitmapWordPhys), origBitmap)

		pteAddr := asmKPTR + ConsoleFrameIndex*4
		origPTE := physWord(m, pteAddr)
		putPhysWord(m, pteAddr, 0)
		if err := validateConsoleBootState(m); err == nil {
			t.Fatal("expected error when console KPTR entry is invalidated")
		}
		putPhysWord(m, pteAddr, isPteMappedMask|(ConsoleFrameIndex+1))
		if err := validateConsoleBootState(m); err == nil {
			t.Fatal("expected error when console KPTR entry is redirected")
		}
		putPhysWord(m, pteAddr, origPTE)

		for _, h := range consoleHeaderOffsets {
			addr := uint32(ConsoleFramePhys) + h.offset
			putPhysWord(m, addr, 0xDEADBEEF)
			err := validateConsoleBootState(m)
			putPhysWord(m, addr, 0)
			if err == nil {
				t.Fatalf("expected error for dirty header %s (+%#03x)", h.name, h.offset)
			}
			wantOffset := fmt.Sprintf("%#03x", h.offset)
			if !strings.Contains(err.Error(), wantOffset) && !strings.Contains(err.Error(), h.name) {
				t.Fatalf("error %q does not identify dirty offset %s (%s)", err.Error(), h.name, wantOffset)
			}
		}
	})
}
