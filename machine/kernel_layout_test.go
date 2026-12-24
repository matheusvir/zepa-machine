package machine

import (
	"encoding/binary"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Go-side layout: constants and address arithmetic only.

func TestKernelLayoutArithmeticAndDisjointRegions(t *testing.T) {
	regions := []struct {
		name       string
		start, end PhysicalAddress
	}{
		{"code", KernelCodeStart, KernelCodeEnd},
		{"globals", KernelGlobalsStart, KernelGlobalsEnd},
		{"pcbs", PCBVectorStart, PCBVectorEnd},
		{"page table", KernelPageTableStart, KernelPageTableEnd},
		{"bitmap", BitmapStart, BitmapEnd},
		{"console frame", ConsoleFramePhys, ConsoleFrameEnd},
		{"stack", KernelStackStart, KernelStackEnd},
		{"control", ControlRegionStart, ControlRegionEnd},
		{"image", ImageWindowStart, ImageWindowEnd},
		{"buffer", TransferBufferStart, TransferBufferEnd},
	}
	for i, region := range regions {
		if region.start >= region.end {
			t.Errorf("%s has invalid bounds [%#x,%#x)", region.name, region.start, region.end)
		}
		if i > 0 && regions[i-1].end > region.start {
			t.Errorf("%s overlaps %s", regions[i-1].name, region.name)
		}
	}
	if got := uint32(PCBVectorStart) + PCBCount*PCBStride; got != uint32(PCBVectorEnd) {
		t.Fatalf("PCB vector end = %#x", got)
	}
	if uint32(PCBVectorEnd) != 0x30009024 {
		t.Fatalf("PCB vector boundary = %#x", PCBVectorEnd)
	}
	lastPCB, ok := PCBAddress(PCBCount - 1)
	if !ok || uint32(lastPCB)+PCBStride != uint32(PCBVectorEnd) {
		t.Fatalf("last PCB does not end at vector boundary: %#x", lastPCB)
	}
	if uint32(KernelPageTableEnd)-uint32(KernelPageTableStart) != 0x100000 || uint32(BitmapEnd)-uint32(BitmapStart) != 0x20000 {
		t.Fatal("page table or bitmap span differs from contract")
	}
	if _, ok := PCBAddress(PCBCount); ok {
		t.Fatal("out-of-range PID accepted")
	}
	v, ok := ToKernelVirtual(KernelStackEnd)
	if !ok || v != 0xFFFD0000 {
		t.Fatalf("virtual stack top = %#x, valid=%t", v, ok)
	}
	if _, ok := ToKernelVirtual(PhysicalMemoryEnd); ok {
		t.Fatal("physical end must not be treated as a mapped byte")
	}
	if PhysicalMemoryBytes != 0x40000000 || RunnerMinimumBackingBytes != 0x40001000 || RunnerMaximumBackingBytes != 0x100000000 {
		t.Fatal("physical capacity or runner backing range changed")
	}
}

func TestGlobalAddressesAndPreservedPCBOffsets(t *testing.T) {
	got := []PhysicalAddress{
		GlobalAddress(GlobalMaxProcessesOffset), GlobalAddress(GlobalTimeSliceOffset),
		GlobalAddress(GlobalBufferSizeOffset), GlobalAddress(GlobalMemorySizeOffset),
		GlobalAddress(GlobalRunningPIDOffset), GlobalAddress(GlobalClockCountOffset),
		GlobalAddress(GlobalKernelStackPointerOffset), GlobalAddress(GlobalScratch0Offset),
		GlobalAddress(GlobalScratch1Offset),
	}
	want := []PhysicalAddress{0x4000, 0x4004, 0x4008, 0x400C, 0x4010, 0x4014, 0x4018, 0x401C, 0x4020}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("global %d = %#x, want %#x", i, got[i], want[i])
		}
	}
	if PCBParentOffset != 0 || PCBChildOffset != 4 || PCBPreviousSiblingOffset != 8 || PCBNextSiblingOffset != 12 || PCBStatusAddressOffset != 16 ||
		PCBW0Offset != 20 || PCBW9Offset != 56 || PCBProgramCounterOffset != 60 || PCBStackPointerOffset != 64 || PCBStatusRegisterOffset != 68 ||
		PCBFlagsOffset != 72 || PCBPagesUsedOffset != 76 || PCBPageTableOffset != 80 || PCBByteSize != 0x300050 {
		t.Fatal("PCB field contract changed")
	}
}

// Production layout (F2-11): the real kernel.asm, with its real setup executed
// from PC 0 on the runner's minimum backing (1 GiB + 4 KiB, which the OS commits
// only as it is touched). These tests never use the compact fixture.
//
// They do not call Boot, run the host-prepared bootstrap program or drive the
// TUI. That production demonstration belongs to INT-04 (matheusvir/zesh#44).

// TestKernelLayoutContracts runs the existing size and offset checks under the
// TestKernelLayout name, so each rule stays written in one place.
func TestKernelLayoutContracts(t *testing.T) {
	t.Run("binary fits code reservation", TestKernelASMLayoutSize)
	t.Run("globals and PCB offsets", TestGlobalAddressesAndPreservedPCBOffsets)
	t.Run("control offsets", TestControlStructureTableAlignmentAndBounds)
}

type productionRegion struct {
	name       string
	start, end uint32 // physical, end exclusive
}

// productionRegions lists the kernel's physical regions in address order. The
// control region is split because its records have different writers.
func productionRegions() []productionRegion {
	control := uint32(ControlRegionStart)
	record := func(name string, offset, size uint32) productionRegion {
		return productionRegion{name, control + offset, control + offset + size}
	}
	return []productionRegion{
		{"code", uint32(KernelCodeStart), uint32(KernelCodeEnd)},
		{"globals", uint32(KernelGlobalsStart), uint32(KernelGlobalsEnd)},
		{"pcbs", uint32(PCBVectorStart), uint32(PCBVectorEnd)},
		{"page table", uint32(KernelPageTableStart), uint32(KernelPageTableEnd)},
		{"bitmap", uint32(BitmapStart), uint32(BitmapEnd)},
		{"console", uint32(ConsoleFramePhys), uint32(ConsoleFrameEnd)},
		{"stack", uint32(KernelStackStart), uint32(KernelStackEnd)},
		record("bootstrap", ControlBootstrapOffset, ControlBootstrapSize),
		record("status", ControlStatusOffset, ControlStatusSize),
		record("image descriptor", ControlImageDescriptorOffset, ControlImageDescriptorSize),
		record("request", ControlRequestOffset, ControlRequestSize),
		record("result", ControlResultOffset, ControlResultSize),
		record("event", ControlEventOffset, ControlEventSize),
		record("executable bytes", ControlExecutableBytesOffset, ControlExecutableBytesSize),
		{"image", uint32(ImageWindowStart), uint32(ImageWindowEnd)},
		{"buffer", uint32(TransferBufferStart), uint32(TransferBufferEnd)},
	}
}

// regionOf names the region holding a whole access. Frames above the kernel
// reservation belong to user processes; anything else is an unassigned gap.
func regionOf(regions []productionRegion, addr, size uint32) string {
	for _, r := range regions {
		if addr >= r.start && addr+size <= r.end {
			return r.name
		}
	}
	if addr >= uint32(PhysicalMemoryEnd) {
		return "user frames"
	}
	return "unassigned"
}

// storeRecorder keeps, for each region the kernel wrote, the first store to it.
type storeRecorder struct {
	regions []productionRegion
	first   map[string]asmAccessEvent
}

func (r *storeRecorder) record(ev asmAccessEvent) {
	if !ev.kernel {
		return
	}
	name := regionOf(r.regions, ev.phys, ev.size)
	if _, seen := r.first[name]; !seen {
		r.first[name] = ev
	}
}

// check requires exactly the wanted regions to have been written. Requiring the
// expected writes too keeps the check from passing when nothing was observed.
func (r *storeRecorder) check(t *testing.T, labels map[string]uint32, want ...string) {
	t.Helper()
	for name, ev := range r.first {
		if !slices.Contains(want, name) {
			t.Errorf("forbidden store to %s: physical %#x from %s", name, ev.phys, nearestLabel(labels, ev.pc))
		}
	}
	for _, name := range want {
		if _, seen := r.first[name]; !seen {
			t.Errorf("no store to %s was observed", name)
		}
	}
}

func TestKernelLayoutProductionSetup(t *testing.T) {
	regions := productionRegions()
	r := newASMSetupRun(t)
	stores := &storeRecorder{regions: regions, first: map[string]asmAccessEvent{}}
	r.s.onStore = append(r.s.onStore, stores.record)
	r.runSetup()
	if problem := r.checkSetupStructures(); problem != "" {
		t.Fatal(problem)
	}
	t.Logf("kernel uses %d of %d code bytes, %d free", len(r.k.image), KernelCodeEnd, int(KernelCodeEnd)-len(r.k.image))

	t.Run("regions are disjoint", func(t *testing.T) {
		for i, region := range regions {
			if region.start >= region.end || region.end > uint32(PhysicalMemoryEnd) {
				t.Errorf("%s has invalid bounds [%#x,%#x)", region.name, region.start, region.end)
			}
			if i > 0 && regions[i-1].end > region.start {
				t.Errorf("%s overlaps %s", regions[i-1].name, region.name)
			}
		}
	})

	// Setup reserves all of [0, 0x40000000) in one loop, so this is a regression
	// guard for a setup that reserves less. Reservation is per frame: the control
	// records share one frame and are kept apart only by their byte ranges.
	t.Run("region frames are reserved", func(t *testing.T) {
		for _, region := range regions {
			first, last := region.start/pageSize, (region.end-1)/pageSize
			for frame := first; frame <= last; frame++ {
				if !frameUsedAt(r.m.memory, frame) {
					t.Errorf("%s: frame %#x is free in the bitmap", region.name, frame)
					break
				}
			}
			t.Logf("%-16s physical [%#x,%#x) virtual %#x frames %#x-%#x", region.name,
				region.start, region.end, region.start+KernelVirtualOffset, first, last)
		}
		if frame := uint32(PhysicalMemoryEnd) / pageSize; frameUsedAt(r.m.memory, frame) {
			t.Errorf("first user frame %#x is reserved", frame)
		}
	})

	t.Run("sign-extended bases", func(t *testing.T) {
		r.s.t = t // report stepper failures on this subtest
		checkSignExtendedBases(t, r)
	})

	t.Run("setup stores", func(t *testing.T) {
		stores.check(t, r.k.labels, "globals", "pcbs", "page table", "bitmap", "console", "status")
	})

	// On this base input_int creates the process from the transfer buffer. It may
	// read that buffer, but must leave the image and control records untouched.
	t.Run("process creation stores", func(t *testing.T) {
		r.s.t = t
		creation := &storeRecorder{regions: regions, first: map[string]asmAccessEvent{}}
		r.s.onStore = append(r.s.onStore, creation.record)
		r.m.writeTransferBufferLocked(asmLayoutSample(t))
		r.m.exception(inputInt)
		r.s.run("input_int", asmHandlerBudget, func(Instruction, uint32) bool { return !r.m.isKernelMode() })
		creation.check(t, r.k.labels, "globals", "pcbs", "bitmap", "stack", "user frames")
	})
}

// checkSignExtendedBases executes every construction of an address ending in
// 0x9024. MV sign-extends that half to 0xFFFF9024, so the upper half must be one
// higher than it looks, like the RISC-V lui/addi pair. The sites are found in the
// assembled binary, so inserting instructions elsewhere does not break the test.
func checkSignExtendedBases(t *testing.T, r *asmSetupRun) {
	m := r.m
	saved := maps.Clone(m.registers)
	defer func() { m.registers = saved }()

	want := []struct {
		routine string
		base    PhysicalAddress
	}{
		{"setup", KernelPageTableStart},
		{"setup_end_kernel_mapping", BitmapStart},
		{"map_page", BitmapStart},
		{"page_release", BitmapStart},
	}
	// The low half is the fourth of five: MV high, MV 16, SHL, MV low, ADD.
	shape := []Opcode{MV, MV, SHL, MV, ADD}
	const lowHalf = 3 * 4

	found := 0
	for off := uint32(0); off < uint32(len(r.k.image)); off += 4 {
		inst := m.decodeITypeInst(binary.BigEndian.Uint32(r.k.image[off:]))
		if inst.opcode != MV || inst.immediate != 0x9024 {
			continue
		}
		site := nearestLabel(r.k.labels, off)
		if found == len(want) {
			t.Fatalf("unexpected 0x9024 construction at %s: add its expected base here", site)
		}
		expected := want[found]
		found++
		if routine, _, _ := strings.Cut(site, "+"); routine != expected.routine {
			t.Fatalf("0x9024 construction %d is at %s, want it in %s", found, site, expected.routine)
		}
		m.registers[pc] = kernelBoundary + off - lowHalf
		var last Instruction
		for _, opcode := range shape {
			last, _ = r.s.step()
			if last.opcode != opcode {
				t.Fatalf("%s: executed opcode %d, want %d", site, last.opcode, opcode)
			}
		}
		if got := m.registers[last.rd]; got != uint32(expected.base) {
			t.Errorf("%s builds %#x, want %#x", site, got, expected.base)
		}
	}
	if found != len(want) {
		t.Fatalf("found %d constructions of 0x9024, want %d", found, len(want))
	}
}
