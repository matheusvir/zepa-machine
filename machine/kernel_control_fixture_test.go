package machine

// F2-07 stage 1: explicit relocation table for the F2-01 kernel layout.
//
// Every entry names one production instruction by the label it belongs to and
// its instruction ordinal from that label, plus the literal that instruction
// must produce. The table covers the layout values that move when the physical
// or virtual layout moves: the nine globals, the PCB base and stride, the KPTR
// and bitmap constructions, the kernel stack top and the control status record.
// The values that must not move with the layout (the 3 GiB boundary, the page
// table size and the kernel page threshold) are checked by a separate table.
//
// Entries are verified by executing the real cloned kernel instructions through
// the shared asmStepper predicate runner. The image and labels come from the
// shared scanASMKernel path used by the compact fixture, so this file neither
// reimplements a handler nor reads a literal out of the source text.
//
// Only the bitmap bases built after setup are executable patches: map_page
// (sackOS/kernel.asm:2297-2306) and page_release (sackOS/kernel.asm:2535-2540).
// The F2-02 page_release helper replaced kill's inline release loop, so the
// construction formerly at orphanize_end now lives in page_release; orphanize_end
// only jumps to schedule (sackOS/kernel.asm:1901). Each patch supplies the
// relocated high half and a zero low half: a zero low half cannot be
// sign-extended by MV, so the patched address is independent of the #0x9024
// sign extension. KPTR, the stack top and the status record are verify-only.
import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	assembler "zepa-machine/cross-assembler"
)

// fixtureRelocatedBitmap is the compact, 64 KiB-aligned bitmap base used by the
// executable-patch check. Its zero low half is what makes the patched high/low
// pair immune to MV sign extension.
const fixtureRelocatedBitmap = 0x1800000

// Anchors are label-relative ordinals, so inserting or deleting an instruction
// before an anchor silently drifts it to a neighbouring instruction. To repair
// drift, recount from the label, run the focused control test, and use the
// guardian's mnemonic to confirm the anchor still names the intended
// instruction. Never adjust the expected literal to make a drifted anchor pass.
//
// relocationAnchor names one instruction: a label plus the number of
// instructions between that label and the anchored instruction.
type relocationAnchor struct {
	label   string
	ordinal int
}

func (a relocationAnchor) String() string {
	return fmt.Sprintf("%s+%d", a.label, a.ordinal)
}

var opcodeMnemonics = map[Opcode]string{
	MV: "MV", AND: "AND", OR: "OR", XOR: "XOR", SHL: "SHL", SHA: "SHA",
	ADD: "ADD", SUB: "SUB", MUL: "MUL", UDIV: "UDIV", SDIV: "SDIV",
	CMP: "CMP", JUMP: "JUMP", JMPR: "JMPR", BEQ: "BEQ", BLT: "BLT",
	BGT: "BGT", LOAD: "LOAD", STORE: "STORE", LDD: "LDD", STRD: "STRD",
	LDB: "LDB", LDSB: "LDSB", STRB: "STRB", MRET: "MRET", SYSCALL: "SYSCALL",
}

// anchorMnemonic reads the anchored instruction so a mismatch reports what the
// ordinal currently names, not only its expected and observed literals.
func (f *kernelFixture) anchorMnemonic(p layoutProbe) string {
	base, ok := f.labels[p.anchor.label]
	if !ok {
		return "<missing>"
	}
	physical := f.phys(base + uint32(p.anchor.ordinal)*4)
	op := f.m.getOpcode(binary.BigEndian.Uint32(f.m.memory[physical:]))
	if name, ok := opcodeMnemonics[op]; ok {
		return name
	}
	return fmt.Sprintf("opcode(%d)", op)
}

type probeKind uint8

const (
	probeImmediate probeKind = iota
	probeRegister
)

// bitmapPatch marks the two bitmap-base instructions that may be rewritten for
// compact RAM: the high-half MV and the low-half MV, as ordinals from the
// anchor's label, plus the ordinal of the ADD that combines the halves. result
// and boundary name the registers the patched site uses for the assembled base
// and the kernel boundary: map_page uses W0/K0, page_release uses W4/W5.
type bitmapPatch struct {
	high     int
	low      int
	virtual  int
	result   Register
	boundary Register
}

// layoutProbe is one table entry. kind selects whether the expected literal is
// the anchored instruction's immediate or the named register after execution.
type layoutProbe struct {
	name     string
	anchor   relocationAnchor
	start    int // first ordinal to execute; register probes default to 0
	want     uint32
	kind     probeKind
	register Register
	prepare  func(*Machine)
	patch    *bitmapPatch
}

func registerProbe(register Register, value uint32) func(*Machine) {
	return func(m *Machine) {
		m.registers[register] = value
	}
}

func (p layoutProbe) observe(m *Machine, inst Instruction) uint32 {
	if p.kind == probeImmediate {
		return uint32(inst.immediate)
	}
	return m.registers[p.register]
}

// Layout inventory for sackOS/kernel.asm. Each distinct construction or
// reservation literal has one representative probe; repeated uses share it.
//
//	kernelRelocations: globals 0x4000..0x4020, PCB base 0x4024 and stride
//	0x300050, KPTR 0x30009024, bitmap 0x30109024 with its 2^15-byte population
//	span, stack top 0xFFFD0000, control region 0x3FFD0000 and status
//	0x3FFD0100, the map_page/page_release bitmap patches, and the F2-10
//	image_validate/event_publish constructions (memory_size global, layout
//	end 0x40000000, control map 0xFFFD0000, image window 0x3FFE0000 /
//	0xFFFE0000 and its KPTR offset and first PTE, event slot 0xFFFD0180),
//	and the F2-14 exec prologue (running_pid, PCB base and stride, kernel
//	stack pointer) and exec-started event slot.
//	kernelNonRelocations: kernel boundary 0xC0000000, KPTR reservation
//	0x100000 bytes, page-table reservation 0x300000 bytes / 0xC0000 entries,
//	PCB page-table offset 80, PCB vector cap 256, image payload capacity
//	65,532 bytes, and map_page's first kernel frame 0xC0000 (pinned by
//	runMapPage exhaustion).
//
// Intentionally omitted because kernel.asm has no literal or construction:
// transfer buffer 0x3FFF0000 (host-owned),
// kernel-stack reservation start 0x3FFC0000 (only its top is constructed),
// page_release's 0x18000 block count (derived), executable bootstrap payload
// 0x200 (host/F2-16), and duplicated 3 MiB/PCB-size arithmetic in fork, fault,
// kill and schedule paths (covered by the representative probes).
//
// kernelRelocations is the explicit layout relocation list. Globals are checked
// at an instruction that carries the literal, so a missing or changed literal
// fails even when a later computation happens to land on the right value.
var kernelRelocations = []layoutProbe{
	// Nine global words, 0x4000 through 0x4020 in four-byte steps.
	{name: "global.max_processes", anchor: relocationAnchor{"schedule", 7}, want: 0x4000, kind: probeImmediate},
	{name: "global.time_slice", anchor: relocationAnchor{"clock_int", 8}, want: 0x4004, kind: probeImmediate},
	{name: "global.buffer_size", anchor: relocationAnchor{"input_legacy", 1}, want: 0x4008, kind: probeImmediate},
	{name: "global.memory_size", anchor: relocationAnchor{"map_page", 9}, want: 0x400C, kind: probeImmediate},
	{name: "global.running_pid", anchor: relocationAnchor{"schedule", 15}, want: 0x4010, kind: probeImmediate},
	{name: "global.clock_count", anchor: relocationAnchor{"schedule", 3}, want: 0x4014, kind: probeImmediate},
	{name: "global.kernel_stack_pointer", anchor: relocationAnchor{"fork_copy_regs_done", 16}, want: 0x4018, kind: probeImmediate},
	{name: "global.scratch0", anchor: relocationAnchor{"fork_copy_regs_done", 13}, want: 0x401C, kind: probeImmediate},
	{name: "global.scratch1", anchor: relocationAnchor{"fork_copy_regs_done", 5}, want: 0x4020, kind: probeImmediate},

	// PCB vector base and stride.
	{name: "pcb.base", anchor: relocationAnchor{"getPID", 3}, want: 0x4024, kind: probeImmediate},
	{name: "pcb.stride", anchor: relocationAnchor{"schedule", 14}, start: 10, want: 0x300050, kind: probeRegister, register: w6},

	// KPTR construction: #0x3001 << 16 plus #0x9024.
	{name: "kptr.high", anchor: relocationAnchor{"setup", 8}, want: 0x3001, kind: probeImmediate},
	{name: "kptr.low", anchor: relocationAnchor{"setup", 11}, want: 0x9024, kind: probeImmediate},
	{name: "kptr.base", anchor: relocationAnchor{"setup", 14}, start: 8, want: 0x30009024, kind: probeRegister, register: kptr},

	// Bitmap construction: #0x3011 << 16 plus #0x9024.
	{name: "bitmap.high", anchor: relocationAnchor{"setup", 41}, want: 0x3011, kind: probeImmediate},
	{name: "bitmap.low", anchor: relocationAnchor{"setup", 44}, want: 0x9024, kind: probeImmediate},
	{name: "bitmap.base", anchor: relocationAnchor{"setup", 45}, start: 41, want: 0x30109024, kind: probeRegister, register: w0},

	// Bitmap extension span: #15 shifts the one-byte step into 2^15 bytes,
	// the full 1 GiB bitmap (sackOS/kernel.asm:77-79). Verify-only; the compact
	// fixture cannot populate that span.
	{name: "bitmap.extension", anchor: relocationAnchor{"setup", 48}, want: 15, kind: probeImmediate},

	// Kernel stack top, control region base and status record.
	// F1-03's console-frame initialization is between bitmap setup and stack
	// setup, so these ordinals follow the expanded setup sequence on this base.
	{name: "stack.top", anchor: relocationAnchor{"setup", 98}, start: 96, want: 0xFFFD0000, kind: probeRegister, register: sp},
	{name: "control.region.base", anchor: relocationAnchor{"setup", 104}, start: 102, want: 0x3FFD0000, kind: probeRegister, register: w0},
	{name: "status.physical", anchor: relocationAnchor{"setup", 106}, start: 102, want: 0x3FFD0100, kind: probeRegister, register: w0},

	// Executable patches: the bitmap bases after setup. kill no longer builds
	// one: it passes the target PCB to page_release, which repeats the
	// construction before storing the address on its stack (sackOS/kernel.asm:2535).
	// The setup construction is verified above, and the KPTR, stack and status
	// constructions never change.
	{name: "bitmap.base.map_page", anchor: relocationAnchor{"map_page", 4}, start: 0, want: 0x30109024, kind: probeRegister, register: w0, patch: &bitmapPatch{high: 0, low: 3, virtual: 8, result: w0, boundary: k0}},
	{name: "bitmap.base.page_release", anchor: relocationAnchor{"page_release", 59}, start: 55, want: 0x30109024, kind: probeRegister, register: w4, patch: &bitmapPatch{high: 55, low: 58, virtual: 60, result: w4, boundary: w5}},

	// F2-10 image_validate: memory_size global, physical layout end, control
	// map, descriptor base check, KPTR word offset and expected PTE of the
	// first window page, and the window prefix address. Verify-only.
	{name: "global.memory_size.image_validate", anchor: relocationAnchor{"image_validate", 16}, want: 0x400C, kind: probeImmediate},
	{name: "layout.end.image_validate", anchor: relocationAnchor{"image_validate", 24}, start: 22, want: 0x40000000, kind: probeRegister, register: w3},
	{name: "control.virtual.image_validate", anchor: relocationAnchor{"image_validate", 29}, start: 27, want: 0xFFFD0000, kind: probeRegister, register: w0},
	{name: "window.physical.image_validate", anchor: relocationAnchor{"image_validate", 88}, start: 86, want: 0x3FFE0000, kind: probeRegister, register: w3},
	{name: "window.pte_offset.image_validate", anchor: relocationAnchor{"image_validate", 121}, start: 119, want: 0xFFF80, kind: probeRegister, register: w4},
	{name: "window.first_pte.image_validate", anchor: relocationAnchor{"image_validate", 129}, start: 123, want: 0x13FFE0, kind: probeRegister, register: w4},
	{name: "window.virtual.image_validate", anchor: relocationAnchor{"image_validate", 148}, start: 146, want: 0xFFFE0000, kind: probeRegister, register: w2},
	// F2-10 event_publish: the one legal event slot address. Verify-only.
	{name: "event.slot.event_publish", anchor: relocationAnchor{"event_publish", 4}, start: 0, want: 0xFFFD0180, kind: probeRegister, register: w9},

	// F2-14 exec prologue: running_pid, PCB base and stride, kernel stack
	// pointer. Verify-only.
	{name: "global.running_pid.exec", anchor: relocationAnchor{"exec", 3}, want: 0x4010, kind: probeImmediate},
	{name: "pcb.stride.exec", anchor: relocationAnchor{"exec", 10}, start: 6, want: 0x300050, kind: probeRegister, register: w2},
	{name: "pcb.base.exec", anchor: relocationAnchor{"exec", 12}, want: 0x4024, kind: probeImmediate},
	{name: "global.kernel_stack_pointer.exec", anchor: relocationAnchor{"exec", 18}, want: 0x4018, kind: probeImmediate},
	// F2-14 exec: the event slot passed to event_publish for exec-started.
	{name: "event.slot.exec", anchor: relocationAnchor{"exec", 69}, start: 65, want: 0xFFFD0180, kind: probeRegister, register: w7},
}

// kernelNonRelocations are values that must survive a layout move unchanged.
// The kernel-page threshold is pinned by runMapPage on user exhaustion, where
// map_page computes K0 itself; feeding K0 through a probe prepare would be
// self-fed and would not test the production shift input.
var kernelNonRelocations = []layoutProbe{
	{name: "kernel.boundary", anchor: relocationAnchor{"schedule", 2}, want: kernelBoundary, kind: probeRegister, register: w8},
	{name: "kptr.bytes", anchor: relocationAnchor{"setup", 17}, start: 15, want: 0x100000, kind: probeRegister, register: w1},
	{name: "page_table.bytes", anchor: relocationAnchor{"schedule", 12}, start: 10, want: 0x300000, kind: probeRegister, register: w6},
	{name: "page_table.entries", anchor: relocationAnchor{"fork_copy_regs_done", 28}, start: 26, want: 786432, kind: probeRegister, register: w3},
	{name: "pcb.page_table_offset", anchor: relocationAnchor{"setup", 2}, want: 80, kind: probeImmediate},
	{name: "pcb.count", anchor: relocationAnchor{"page_release", 41}, want: 256, kind: probeImmediate},
	{name: "image.capacity", anchor: relocationAnchor{"image_validate", 108}, start: 104, want: MaxImagePayloadBytes, kind: probeRegister, register: w3},
}

func (f *kernelFixture) snapshotRegisters() map[Register]uint32 {
	snapshot := make(map[Register]uint32, len(f.m.registers))
	for register, value := range f.m.registers {
		snapshot[register] = value
	}
	return snapshot
}

func (f *kernelFixture) restoreRegisters(snapshot map[Register]uint32) {
	clear(f.m.registers)
	for register, value := range snapshot {
		f.m.registers[register] = value
	}
}

// runLayoutProbe executes the probe's instruction span, from its start ordinal
// through the anchor ordinal, and returns the value the entry observes.
// Immediate probes execute only the anchored instruction, so a literal is
// checked without preceding control flow or memory accesses. Every probe starts
// from the fixture's register snapshot.
func (f *kernelFixture) runLayoutProbe(snapshot map[Register]uint32, p layoutProbe) uint32 {
	f.t.Helper()
	f.restoreRegisters(snapshot)
	if p.prepare != nil {
		p.prepare(f.m)
	}
	start, ok := f.labels[p.anchor.label]
	if !ok {
		f.t.Fatalf("relocation %s: missing label %s", p.name, p.anchor.label)
	}
	first := p.start
	if p.kind == probeImmediate {
		first = p.anchor.ordinal
	}
	if first < 0 || first > p.anchor.ordinal {
		f.t.Fatalf("relocation %s anchor=%s: start ordinal %d outside probe", p.name, p.anchor, first)
	}
	f.phase = p.name
	f.m.registers[pc] = kernelBoundary + start + uint32(first)*4
	s := f.runner("relocation probe escaped kernel")
	steps := p.anchor.ordinal - first + 1
	var last Instruction
	executed := 0
	s.runBudget(p.name, steps, "relocation step budget", func(inst Instruction, _ uint32) bool {
		last = inst
		executed++
		return executed == steps
	})
	return p.observe(f.m, last)
}

// layoutMismatch returns the same text verifyLayoutProbe reports for got, so
// the in-process self-test can assert the diagnostic path without failing.
func (f *kernelFixture) layoutMismatch(p layoutProbe, got uint32) string {
	return fmt.Sprintf("relocation %s anchor=%s [%s]: expected %#x got %#x: %s",
		p.name, p.anchor, f.anchorMnemonic(p), p.want, got, f.diagnosticText("relocation literal mismatch"))
}

func (f *kernelFixture) verifyLayoutProbe(snapshot map[Register]uint32, p layoutProbe) {
	f.t.Helper()
	got := f.runLayoutProbe(snapshot, p)
	if got != p.want {
		f.t.Fatal(f.layoutMismatch(p, got))
	}
}

// relocationProbe finds a table entry by name, so the self-test cannot drift
// from the relocation table it exercises.
func relocationProbe(t *testing.T, name string) layoutProbe {
	t.Helper()
	for _, p := range kernelRelocations {
		if p.name == name {
			return p
		}
	}
	t.Fatalf("missing relocation %s", name)
	return layoutProbe{}
}

// adulterateImmediate rewrites one instruction's immediate field, leaving its
// opcode and register fields intact, so a probe observes a different literal.
func (f *kernelFixture) adulterateImmediate(p layoutProbe, value uint16) {
	f.t.Helper()
	base, ok := f.labels[p.anchor.label]
	if !ok {
		f.t.Fatalf("relocation %s: missing label %s", p.name, p.anchor.label)
	}
	offset := base + uint32(p.anchor.ordinal)*4
	physical := f.phys(offset)
	word := binary.BigEndian.Uint32(f.m.memory[physical:])
	word = word&^(uint32(immediateBitMask)<<5) | uint32(value)<<5
	binary.BigEndian.PutUint32(f.m.memory[physical:], word)
}

// applyBitmapPatch rewrites the high and low immediates of a bitmap-base
// construction. The low half is explicitly zero, so MV cannot sign-extend it.
func (f *kernelFixture) applyBitmapPatch(p layoutProbe, relocated uint32) {
	f.t.Helper()
	if p.patch == nil {
		f.t.Fatalf("relocation %s anchor=%s is verify-only", p.name, p.anchor)
	}
	if relocated&0xFFFF != 0 {
		f.t.Fatalf("relocated bitmap %#x is not 64 KiB aligned, low half would not be zero", relocated)
	}
	base, ok := f.labels[p.anchor.label]
	if !ok {
		f.t.Fatalf("relocation %s: missing label %s", p.name, p.anchor.label)
	}
	for _, immediate := range []struct {
		ordinal int
		value   uint16
	}{
		{p.patch.high, uint16(relocated >> 16)},
		{p.patch.low, 0},
	} {
		offset := base + uint32(immediate.ordinal)*4
		physical := f.phys(offset)
		word := binary.BigEndian.Uint32(f.m.memory[physical:])
		word = word&^(uint32(immediateBitMask)<<5) | uint32(immediate.value)<<5
		binary.BigEndian.PutUint32(f.m.memory[physical:], word)
	}
}

func TestKernelControlRelocationTable(t *testing.T) {
	for _, p := range kernelRelocations {
		f := newKernelFixture(t)
		f.verifyLayoutProbe(f.snapshotRegisters(), p)
	}
}

// TestKernelControlRelocationMismatchDiagnostic adulterates one table literal
// and asserts the same diagnostic verifyLayoutProbe would emit, without
// replacing the real instruction execution.
func TestKernelControlRelocationMismatchDiagnostic(t *testing.T) {
	cases := []struct {
		name  string
		probe string
		value uint16
	}{
		{name: "global literal", probe: "global.max_processes", value: 0x4001},
		{name: "bitmap extension literal", probe: "bitmap.extension", value: 14},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := relocationProbe(t, c.probe)
			if p.kind != probeImmediate {
				t.Fatalf("mismatch self-test %s needs an immediate probe", p.name)
			}
			f := newKernelFixture(t)
			f.adulterateImmediate(p, c.value)
			got := f.runLayoutProbe(f.snapshotRegisters(), p)
			if got != uint32(c.value) {
				t.Fatalf("%s: observed %#x, want adulterated %#x", p.name, got, c.value)
			}
			if got == p.want {
				t.Fatalf("%s: adulterated literal still matched %#x", p.name, p.want)
			}
			text := f.layoutMismatch(p, got)
			for _, want := range []string{
				"relocation " + p.name,
				"anchor=" + p.anchor.String(),
				"[" + f.anchorMnemonic(p) + "]",
				fmt.Sprintf("expected %#x", p.want),
				fmt.Sprintf("got %#x", got),
				"relocation literal mismatch",
				"phase=" + p.name,
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s diagnostic missing %q: %s", p.name, want, text)
				}
			}
		})
	}
}

func TestKernelControlNonRelocationTable(t *testing.T) {
	// Single literal oracle for the named boundary; every other test uses
	// kernelBoundary rather than repeating the C.R.U.
	if kernelBoundary != 0xC0000000 {
		t.Fatalf("kernel boundary = %#x, want #0xC0000000", kernelBoundary)
	}
	for _, p := range kernelNonRelocations {
		f := newKernelFixture(t)
		f.verifyLayoutProbe(f.snapshotRegisters(), p)
	}
}

func TestKernelControlBitmapRelocationPatch(t *testing.T) {
	patched := 0
	for _, p := range kernelRelocations {
		if p.patch == nil {
			continue
		}
		if p.name != "bitmap.base.map_page" && p.name != "bitmap.base.page_release" {
			t.Fatalf("relocation %s must be verify-only", p.name)
		}
		patched++
		f := newKernelFixture(t)
		snapshot := f.snapshotRegisters()
		f.applyBitmapPatch(p, fixtureRelocatedBitmap)
		if got := f.runLayoutProbe(snapshot, p); got != fixtureRelocatedBitmap {
			f.t.Fatalf("patched bitmap %s anchor=%s: expected %#x got %#x: %s",
				p.name, p.anchor, fixtureRelocatedBitmap, got, f.diagnosticText("bitmap patch mismatch"))
		}
		virtual := layoutProbe{
			name:     p.name + ".virtual",
			anchor:   relocationAnchor{p.anchor.label, p.patch.virtual},
			start:    p.start,
			want:     kernelBoundary + fixtureRelocatedBitmap,
			kind:     probeRegister,
			register: p.patch.result,
			prepare:  registerProbe(p.patch.boundary, kernelBoundary),
		}
		if got := f.runLayoutProbe(snapshot, virtual); got != virtual.want {
			f.t.Fatalf("patched bitmap %s anchor=%s: expected %#x got %#x: %s",
				virtual.name, virtual.anchor, virtual.want, got, f.diagnosticText("bitmap virtual patch mismatch"))
		}
	}
	if patched != 2 {
		t.Fatalf("executable bitmap patches = %d, want map_page and page_release", patched)
	}
}

// F2-07 stage 2: deterministic frame selection for the compact fixture.
//
// map_page scans the bitmap from word 0, least significant bit first, and stops
// at memory_size/4096 frames (sackOS/kernel.asm:2330-2365). A fixture can only
// force a non-contiguous allocation or an exact partial exhaustion if tests can
// edit the bitmap after initBitmap has reserved the compact prefix. These
// helpers shape the bitmap and then run the real map_page; they do not replace
// it with a Go allocator.
//
// Carry-over checklist for later F2-07 stages:
//   - Full-tier 1 GiB + 4 KiB is delivered by stage 5 in
//     machine/kernel_full_tier_test.go (newFullTier, real KPTR/bitmap).
//   - PR body: PR11 (fix/f2-09-kernel-transfer-buffer-test-25) is already
//     merged at base 5c1a7b5; this branch builds on its LoadBuffer fix, so no
//     rebase or duplicate hunk remains.

// frameSelectionUPTR is a dedicated user page-table page above the fixture's
// KPTR. The default fixtureUPTR (0x1100000) ends exactly at KPTR's end, so
// map_page's pages_used word (UPTR-4) would alias KPTR's last entry.
const frameSelectionUPTR = 0x1200000

// frameSelectionNone is the want-list marker for "map_page finds no frame".
const frameSelectionNone = ^uint32(0)

// frameBit locates a frame in the little-endian bitmap: the 32-frame word
// address and the least-significant-first bit used by map_page.
func (f *kernelFixture) frameBit(frame uint32) (word, bit uint32) {
	return uint32(BitmapStart) + (frame/32)*4, 1 << (frame % 32)
}

// frameReserved reports whether the bitmap marks frame unavailable to map_page.
func (f *kernelFixture) frameReserved(frame uint32) bool {
	word, bit := f.frameBit(frame)
	return f.get(word)&bit != 0
}

// frameFree is the inverse of frameReserved.
func (f *kernelFixture) frameFree(frame uint32) bool {
	return !f.frameReserved(frame)
}

// frameCount is the number of frames map_page scans for the fixture backing.
func (f *kernelFixture) frameCount() uint32 {
	return uint32(len(f.m.memory)) / pageSize
}

// firstFreeFrame returns the first frame map_page can select.
func (f *kernelFixture) firstFreeFrame() uint32 {
	f.t.Helper()
	for frame := uint32(0); frame < f.frameCount(); frame++ {
		if f.frameFree(frame) {
			return frame
		}
	}
	f.t.Fatal("fixture has no free frame")
	return 0
}

// freeFrameCount counts frames map_page would consider free.
func (f *kernelFixture) freeFrameCount() uint32 {
	var free uint32
	for frame := uint32(0); frame < f.frameCount(); frame++ {
		if f.frameFree(frame) {
			free++
		}
	}
	return free
}

// reserveFrames marks [from, from+count) reserved through the bitmap OR, the
// same bit update map_page performs before it returns a frame.
func (f *kernelFixture) reserveFrames(from, count uint32) {
	f.t.Helper()
	for frame := from; frame < from+count; frame++ {
		word, bit := f.frameBit(frame)
		f.put(word, f.get(word)|bit)
	}
}

// releaseFrames clears [from, from+count), creating a free hole below the
// fixture's next sequential allocation.
func (f *kernelFixture) releaseFrames(from, count uint32) {
	f.t.Helper()
	for frame := from; frame < from+count; frame++ {
		word, bit := f.frameBit(frame)
		f.put(word, f.get(word)&^bit)
	}
}

// prepareFrameSelection gives map_page a writable user page table and a zero
// pages_used word. Both pages are identity mapped so the kernel-window stores
// land in the frame the tables describe.
func (f *kernelFixture) prepareFrameSelection() {
	f.t.Helper()
	f.identityPages(frameSelectionUPTR/pageSize, frameSelectionUPTR/pageSize-1)
	f.put(frameSelectionUPTR-4, 0)
	f.m.registers[uptr] = frameSelectionUPTR
}

// kernelPageThreshold is map_page's first kernel frame id, K0 >> 12. It is
// computed by the executed map_page, not supplied through a probe prepare.
const kernelPageThreshold = kernelBoundary / pageSize

// runMapPage executes the real map_page for one user page id and stops at its
// returning JMPR. Failure must be exactly W9==1, must not dirty the bitmap,
// pages_used or target PTE, and must still expose map_page's own threshold in
// W1. Only user pages are requested, so the kernel-page failure JUMP #0
// (sackOS/kernel.asm:2422) is intentionally not covered here.
func (f *kernelFixture) runMapPage(page uint32) (frame uint32, found bool) {
	f.t.Helper()
	start, ok := f.labels["map_page"]
	if !ok {
		f.t.Fatal("missing label map_page")
	}
	table := f.m.registers[uptr]
	pagesUsedBefore := f.get(table - 4)
	pteAddr := table + page*4
	pteBefore := f.get(pteAddr)
	bitmapBytes := (f.frameCount() + 31) / 32 * 4
	bitmapBefore := f.snapshotRegion("map_page.bitmap", uint32(BitmapStart), bitmapBytes)

	const returnSentinel = ^uint32(0)
	f.phase = "map_page"
	f.m.registers[pc] = kernelBoundary + start
	f.m.registers[w9] = page
	f.m.registers[w8] = returnSentinel
	s := f.runner("map_page escaped kernel")
	s.runBudget("map_page", 1_000_000, "map_page step budget", func(inst Instruction, _ uint32) bool {
		return inst.opcode == JMPR
	})
	if got := f.m.registers[pc]; got != returnSentinel {
		f.t.Fatalf("map_page returned to %#x, want sentinel %#x", got, returnSentinel)
	}
	switch f.m.registers[w9] {
	case 0:
		frame := f.m.registers[w7] & pteFrameMask
		if got := f.get(pteAddr); got != isPteMappedMask|frame {
			f.t.Fatalf("map_page PTE %#x = %#x, want %#x", pteAddr, got, isPteMappedMask|frame)
		}
		return frame, true
	case 1:
		if got := f.m.registers[w1]; got != kernelPageThreshold {
			f.t.Fatalf("map_page threshold W1=%#x, want %#x", got, kernelPageThreshold)
		}
		if got := f.get(table - 4); got != pagesUsedBefore {
			f.t.Fatalf("map_page failure dirtied pages_used: %#x -> %#x", pagesUsedBefore, got)
		}
		if got := f.get(pteAddr); got != pteBefore {
			f.t.Fatalf("map_page failure dirtied PTE %#x: %#x -> %#x", pteAddr, pteBefore, got)
		}
		bitmapAfter := f.snapshotRegion("map_page.bitmap", uint32(BitmapStart), bitmapBytes)
		if err := f.diffRegion(bitmapBefore, bitmapAfter, nil); err != nil {
			f.t.Fatalf("map_page failure dirtied bitmap: %v", err)
		}
		return 0, false
	default:
		f.t.Fatalf("map_page W9=%d, want 0 (success) or 1 (user failure)", f.m.registers[w9])
		return 0, false
	}
}

// TestKernelControlFrameSelection shapes the bitmap, then executes map_page and
// checks the selected frames plus the bitmap reservation it leaves behind.
func TestKernelControlFrameSelection(t *testing.T) {
	cases := []struct {
		name  string
		exact bool // exactly len(want)-1 free bits must remain before allocation
		guard bool // leave the bit at frameCount free and require it stays free
		shape func(*kernelFixture) []uint32
	}{
		{
			name: "contiguous",
			shape: func(f *kernelFixture) []uint32 {
				tail := f.firstFreeFrame()
				return []uint32{tail, tail + 1}
			},
		},
		{
			name:  "partial exhaustion",
			exact: true,
			shape: func(f *kernelFixture) []uint32 {
				tail := f.firstFreeFrame()
				f.reserveFrames(tail+2, f.frameCount()-tail-2)
				return []uint32{tail, tail + 1, frameSelectionNone}
			},
		},
		{
			name:  "last valid frame with free guard bit",
			exact: true,
			guard: true,
			shape: func(f *kernelFixture) []uint32 {
				first := f.firstFreeFrame()
				last := f.frameCount() - 1
				f.reserveFrames(first, last-first)
				return []uint32{last, frameSelectionNone}
			},
		},
		{
			name:  "backfilled hole below high-water",
			exact: true,
			shape: func(f *kernelFixture) []uint32 {
				tail := f.firstFreeFrame()
				hole := tail
				// Legitimate back-fill hole in user space: allocate two user
				// frames to move the high-water mark, then release the lower
				// one. A high-water rover reports exhaustion; only a
				// scan-from-word-0 allocator finds the hole.
				f.reserveFrames(tail, 2)
				f.releaseFrames(hole, 1)
				f.reserveFrames(tail+2, f.frameCount()-tail-2)
				for frame := uint32(0); frame < tail; frame++ {
					if !f.frameReserved(frame) {
						f.t.Fatalf("backfilled hole: reserved frame %d became free", frame)
					}
				}
				return []uint32{hole, frameSelectionNone}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newKernelFixture(t)
			f.prepareFrameSelection()
			want := c.shape(f)
			if c.guard && f.frameReserved(f.frameCount()) {
				t.Fatalf("%s: frameCount bit %d was pre-reserved", c.name, f.frameCount())
			}
			if c.exact {
				if free := f.freeFrameCount(); free != uint32(len(want)-1) {
					t.Fatalf("%s: free bits = %d, want %d", c.name, free, len(want)-1)
				}
			}
			for i, expected := range want {
				frame, found := f.runMapPage(uint32(i))
				if expected == frameSelectionNone {
					if found {
						t.Fatalf("%s: allocation %d found frame %d, want exhaustion", c.name, i, frame)
					}
					continue
				}
				if !found || frame != expected {
					t.Fatalf("%s: allocation %d = frame %d found=%v, want %d", c.name, i, frame, found, expected)
				}
				if !f.frameReserved(frame) {
					t.Fatalf("%s: allocated frame %d is still free in the bitmap", c.name, frame)
				}
			}
			if c.guard && f.frameReserved(f.frameCount()) {
				t.Fatalf("%s: map_page touched frame %d beyond frameCount", c.name, f.frameCount())
			}
		})
	}
}

// F2-07 stage 3: exception entry and the first user instruction checkpoint.
//
// enterException raises a cause through the real m.exception path and uses the
// shared runner to reach the handler, so handler entry is never faked by
// writing PC. input_int then initializes the new PCB with PC=0,
// SP=kernelBoundary and SR=56 (sackOS/kernel.asm:514-533); schedule restores
// those fields and MRET publishes them to the CPU. F2-18 (zesh#34) expects
// the same post-exec context. The compact fixture keeps KPTR in fixtureKPTR
// and maps BitmapStart
// through it, so map_page's bitmap literal resolves without a literal patch.
const (
	controlMemoryBytes    = 48 << 20
	controlExceptionSteps = 1_000
	controlInputSteps     = 100_000
	controlScheduleSteps  = 500
	// input_int computes BUFFER_START as 0 - buffer_size, so a one-page
	// buffer wraps to virtual 0xFFFFF000: the last page below the 4 GiB limit.
	controlInputBuffer = uint32(0x3ffff000)
)

// writeInputImage publishes image through the compact page input_int reads as
// BUFFER_START for a one-page buffer. The size word is at offset 0 and the
// payload at +4, matching input_int's copy loop.
func writeInputImage(f *kernelFixture, image []byte) {
	f.t.Helper()
	if len(image) == 0 || len(image) > pageSize-4 {
		f.t.Fatalf("input image is %d bytes, want 1..%d", len(image), pageSize-4)
	}
	f.mapKernel(controlInputBuffer)
	f.put(uint32(GlobalAddress(GlobalBufferSizeOffset)), pageSize)
	f.put(controlInputBuffer, uint32(len(image)))
	copy(f.m.memory[f.phys(controlInputBuffer+4):], image)
}

// enterException raises cause through m.exception and runs the shared runner to
// handler entry. ESA is set to exception_supervisor as kernel setup leaves it;
// KPTR must already hold the fixture's compact register value.
func (f *kernelFixture) enterException(cause uint32, handler string, limit int) {
	f.t.Helper()
	handlerPC, ok := f.labels[handler]
	if !ok {
		f.t.Fatalf("missing label %s", handler)
	}
	supervisor, ok := f.labels["exception_supervisor"]
	if !ok {
		f.t.Fatal("missing label exception_supervisor")
	}
	if got := f.m.registers[kptr]; got != fixtureKPTR {
		f.t.Fatalf("enterException KPTR=%#x, want fixture register %#x", got, fixtureKPTR)
	}
	f.m.registers[esa] = kernelBoundary + supervisor
	f.phase = "exception_supervisor"
	f.m.exception(cause)
	s := f.runner("exception dispatch escaped kernel")
	want := kernelBoundary + handlerPC
	s.runBudget("exception_supervisor", limit, "exception dispatch step budget", func(_ Instruction, _ uint32) bool {
		return f.m.registers[pc] == want
	})
}

// assertUserEntry checks the CPU and PCB context at the first user instruction
// before it executes. input_int writes the PCB fields at
// sackOS/kernel.asm:514-533 and schedule's MRET copies them to the CPU; F2-18
// (zesh#34) reuses the same PC/SP/SR contract.
func (f *kernelFixture) assertUserEntry(pid uint32) {
	f.t.Helper()
	pcb := uint32(PCBVectorStart) + pid*PCBStride
	for _, check := range []struct {
		name string
		got  uint32
		want uint32
	}{
		{"PCB.PC", f.get(pcb + PCBProgramCounterOffset), 0},
		{"PCB.SP", f.get(pcb + PCBStackPointerOffset), kernelBoundary},
		{"PCB.SR", f.get(pcb + PCBStatusRegisterOffset), 56},
		{"PC", f.m.registers[pc], 0},
		{"SP", f.m.registers[sp], kernelBoundary},
		{"SR", f.m.registers[sr], 56},
	} {
		if check.got != check.want {
			f.t.Fatalf("%s = %#x, want %#x: %s", check.name, check.got, check.want,
				f.diagnosticText("user entry context mismatch"))
		}
	}
	if f.m.isKernelMode() {
		f.t.Fatalf("user entry still in kernel mode: %s", f.diagnosticText("user entry mode mismatch"))
	}
}

// TestKernelControlInputExceptionUserEntry enters input_int through the real
// exception path, runs to schedule, reuses runToMRET, and checks the first user
// instruction context before that instruction executes.
func TestKernelControlInputExceptionUserEntry(t *testing.T) {
	sample, err := assembler.RunAssembler("../asm/samples/infinite_loop.asm")
	if err != nil {
		t.Fatal(err)
	}
	f := newKernelFixtureBytes(t, controlMemoryBytes)
	f.identityPCBPages(0) // map_page and the user PTE share PCB 0's table page
	f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), 1)
	f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), ^uint32(0))
	writeInputImage(f, sample)
	if got := f.m.registers[kptr]; got != fixtureKPTR {
		t.Fatalf("KPTR=%#x, want fixture register %#x", got, fixtureKPTR)
	}
	f.enterException(inputInt, "input_int", controlExceptionSteps)
	f.run("input_int", "schedule", controlInputSteps)
	f.runToMRET("schedule", controlScheduleSteps)
	f.assertUserEntry(0)

	// The first user instruction is mapped but has not executed yet.
	physical, ok := f.m.lookupPhysical(0, 4)
	if !ok {
		t.Fatal("first user instruction is unmapped")
	}
	if got, want := f.m.memory[physical:physical+4], sample[:4]; string(got) != string(want) {
		t.Fatalf("first user instruction %x, want %x", got, want)
	}
}

// TestKernelControlPageFaultValidRestore raises a real user page fault and
// executes through map_page, zero-fill and page_fault_restore to MRET. PID 1
// is used so the PCB-stride construction (0x300050) is load-bearing: with PID
// 0 the MUL by stride is zero and a mutated stride would still pass.
func TestKernelControlPageFaultValidRestore(t *testing.T) {
	f := newKernelFixture(t)
	f.identityPCBPages(0, 1)
	f.prepareFrameSelection()
	f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), 2)
	f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 1)
	const faultPC = uint32(0x8000)
	const faultEFA = uint32(0x5000)
	f.m.registers[pc] = faultPC
	f.m.registers[sr] = 56 // user, interrupts enabled, MMU enabled
	f.m.registers[efa] = faultEFA
	if _, ok := f.m.lookupPhysical(faultEFA, 4); ok {
		t.Fatalf("fault address %#x already mapped", faultEFA)
	}
	// Pre-dirty the frame map_page will pick so zero-fill must clear it.
	dirtyFrame := f.firstFreeFrame()
	dirtyPhys := dirtyFrame * pageSize
	for off := uint32(0); off < pageSize; off += 4 {
		binary.LittleEndian.PutUint32(f.m.memory[dirtyPhys+off:], 0xA5A5A5A5)
	}
	pcbPC := uint32(PCBVectorStart) + 1*PCBStride + uint32(PCBProgramCounterOffset)
	f.put(pcbPC, 0xDEAD0000)
	f.enterException(pageFaultExc, "page_fault_exc", controlExceptionSteps)
	s := f.runner("page fault escaped kernel")
	s.runBudget("page_fault_exc", 200_000, "page fault step budget", func(inst Instruction, _ uint32) bool {
		return inst.opcode == MRET
	})
	if got := f.get(pcbPC); got != faultPC-4 {
		t.Fatalf("PCB[1].PC = %#x, want %#x (EPC-4)", got, faultPC-4)
	}
	phys, ok := f.m.lookupPhysical(faultEFA, 4)
	if !ok {
		t.Fatalf("fault page %#x still unmapped after valid restore", faultEFA)
	}
	for off := uint32(0); off < pageSize; off += 4 {
		base := phys &^ (pageSize - 1)
		if got := binary.LittleEndian.Uint32(f.m.memory[base+off:]); got != 0 {
			t.Fatalf("zero-fill word %#x = %#x, want 0", base+off, got)
		}
	}
	if got := f.m.registers[pc]; got != faultPC-4 {
		t.Fatalf("CPU PC = %#x, want %#x", got, faultPC-4)
	}
	if got := f.m.registers[sr]; got != 56 {
		t.Fatalf("CPU SR = %#x, want %#x", got, 56)
	}
}

// TestKernelControlPageFaultKill executes the fault kill leg for a user-mode
// access to a kernel address. It pins the duplicate stride construction in
// page_fault_kill (sackOS/kernel.asm:900-904): PID 1 keeps the MUL
// load-bearing so a mutated #80 still fails.
func TestKernelControlPageFaultKill(t *testing.T) {
	f := newKernelFixture(t)
	f.identityPCBPages(0, 1)
	f.prepareFrameSelection()
	f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), 2)
	f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 1)
	const faultPC = uint32(0x8000)
	const faultEFA = uint32(0xC0001000)
	f.m.registers[pc] = faultPC
	f.m.registers[sr] = 56
	f.m.registers[efa] = faultEFA
	pcbW9 := uint32(PCBVectorStart) + 1*PCBStride + uint32(PCBW9Offset)
	f.put(pcbW9, 0)
	f.enterException(pageFaultExc, "page_fault_exc", controlExceptionSteps)
	killPC, ok := f.labels["kill"]
	if !ok {
		t.Fatal("missing label kill")
	}
	s := f.runner("page fault kill escaped kernel")
	s.runBudget("page_fault_kill", 50_000, "page fault kill step budget", func(_ Instruction, _ uint32) bool {
		return f.m.registers[pc] == kernelBoundary+killPC
	})
	if got := f.get(pcbW9); got != 3 {
		t.Fatalf("PCB[1].W9 = %#x, want 3", got)
	}
}

// F2-07 stage 4: named region/PCB snapshots and allow-list diffs.
//
// Issue #23 requires evidence that a handler changes only its documented
// target: kernel code, a neighbor's bytes/PTEs/frames (including the full 3 MiB
// page table) and the image-window source must stay byte-identical.
// snapshotRegion reads kernel-mapped bytes; snapshotPCB captures the PCB fields
// the fixture treats as observable. snapshotRegisters from stage 1 remains the
// single live-register snapshot and is reused below.

// regionSnapshot is a named copy of a kernel-mapped byte range.
type regionSnapshot struct {
	region string
	start  uint32
	data   []byte
}

// snapshotRegion copies size bytes starting at the kernel offset start. It
// splits the copy at page boundaries so each page resolves through f.phys.
func (f *kernelFixture) snapshotRegion(region string, start, size uint32) regionSnapshot {
	f.t.Helper()
	if size == 0 {
		f.t.Fatalf("region %s has zero size", region)
	}
	data := make([]byte, size)
	for off := uint32(0); off < size; {
		addr := start + off
		n := pageSize - addr%pageSize
		if n > size-off {
			n = size - off
		}
		physical := f.phys(addr)
		copy(data[off:off+n], f.m.memory[physical:physical+n])
		off += n
	}
	return regionSnapshot{region: region, start: start, data: data}
}

// diffRegion reports the first changed byte outside allowed, naming the region
// and address. A nil allow-list requires the whole region to be unchanged.
func (f *kernelFixture) diffRegion(before, after regionSnapshot, allowed map[uint32]bool) error {
	f.t.Helper()
	if before.region != after.region || before.start != after.start || len(before.data) != len(after.data) {
		return fmt.Errorf("region %s shape changed: start %#x/%#x size %d/%d",
			before.region, before.start, after.start, len(before.data), len(after.data))
	}
	for i := range before.data {
		if before.data[i] == after.data[i] {
			continue
		}
		addr := before.start + uint32(i)
		if allowed[addr] {
			continue
		}
		return fmt.Errorf("region %s changed at %#x: %#x -> %#x", before.region, addr, before.data[i], after.data[i])
	}
	return nil
}

// pcbSnapshot captures family links 0/4/8/12, status address 16, saved W0-W9
// 20-56, PC/SP/SR 60/64/68, flags 72, pages_used 76 and the first PTE 80. A
// full 3 MiB table is covered by snapshotRegion.
type pcbSnapshot struct {
	pid        uint32
	parent     uint32
	child      uint32
	previous   uint32
	next       uint32
	statusAddr uint32
	flags      uint32
	pc         uint32
	sp         uint32
	sr         uint32
	pagesUsed  uint32
	pte        uint32
	registers  [10]uint32
}

func (f *kernelFixture) snapshotPCB(pid uint32) pcbSnapshot {
	f.t.Helper()
	pcb := uint32(PCBVectorStart) + pid*PCBStride
	s := pcbSnapshot{
		pid:        pid,
		parent:     f.get(pcb + PCBParentOffset),
		child:      f.get(pcb + PCBChildOffset),
		previous:   f.get(pcb + PCBPreviousSiblingOffset),
		next:       f.get(pcb + PCBNextSiblingOffset),
		statusAddr: f.get(pcb + PCBStatusAddressOffset),
		flags:      f.get(pcb + PCBFlagsOffset),
		pc:         f.get(pcb + PCBProgramCounterOffset),
		sp:         f.get(pcb + PCBStackPointerOffset),
		sr:         f.get(pcb + PCBStatusRegisterOffset),
		pagesUsed:  f.get(pcb + PCBPagesUsedOffset),
		pte:        f.get(pcb + PCBPageTableOffset),
	}
	for i := range s.registers {
		s.registers[i] = f.get(pcb + PCBW0Offset + uint32(i)*4)
	}
	return s
}

// diffPCB reports the first changed field outside allowed, named by field.
func (f *kernelFixture) diffPCB(before, after pcbSnapshot, allowed map[string]bool) error {
	f.t.Helper()
	if before.pid != after.pid {
		return fmt.Errorf("PCB pid changed: %d -> %d", before.pid, after.pid)
	}
	fields := []struct {
		name   string
		before uint32
		after  uint32
	}{
		{"parent", before.parent, after.parent},
		{"child", before.child, after.child},
		{"previous", before.previous, after.previous},
		{"next", before.next, after.next},
		{"status_addr", before.statusAddr, after.statusAddr},
		{"flags", before.flags, after.flags},
		{"pc", before.pc, after.pc},
		{"sp", before.sp, after.sp},
		{"sr", before.sr, after.sr},
		{"pages_used", before.pagesUsed, after.pagesUsed},
		{"pte", before.pte, after.pte},
	}
	for _, field := range fields {
		if field.before != field.after && !allowed[field.name] {
			return fmt.Errorf("PCB %d %s changed: %#x -> %#x", before.pid, field.name, field.before, field.after)
		}
	}
	for i := range before.registers {
		name := fmt.Sprintf("w%d", i)
		if before.registers[i] != after.registers[i] && !allowed[name] {
			return fmt.Errorf("PCB %d %s changed: %#x -> %#x", before.pid, name, before.registers[i], after.registers[i])
		}
	}
	return nil
}

// TestKernelControlSnapshotDiff checks that the allow-listed diff names the
// region and address, and accepts a listed change.
func TestKernelControlSnapshotDiff(t *testing.T) {
	f := newKernelFixture(t)
	start := uint32(KernelCodeStart)
	before := f.snapshotRegion("probe.region", start, 8)
	changed := start + 4
	f.m.memory[f.phys(changed)] ^= 0xFF
	after := f.snapshotRegion("probe.region", start, 8)
	cases := []struct {
		name    string
		allowed map[uint32]bool
		wantErr bool
	}{
		{name: "unexpected", wantErr: true},
		{name: "allow-listed", allowed: map[uint32]bool{changed: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := f.diffRegion(before, after, c.allowed)
			if (err != nil) != c.wantErr {
				t.Fatalf("diffRegion error = %v, wantErr %v", err, c.wantErr)
			}
			if err != nil && (!strings.Contains(err.Error(), "probe.region") || !strings.Contains(err.Error(), fmt.Sprintf("%#x", changed))) {
				t.Fatalf("diffRegion error %q does not name the region and address", err)
			}
		})
	}
}

// TestKernelControlSnapshotPCBDiff names every captured PCB field in the diff.
// Each case changes one word, requires the field name in the error, then
// allow-lists it and expects a clean diff.
func TestKernelControlSnapshotPCBDiff(t *testing.T) {
	cases := []struct {
		name   string
		offset uint32
	}{
		{"parent", PCBParentOffset},
		{"child", PCBChildOffset},
		{"previous", PCBPreviousSiblingOffset},
		{"next", PCBNextSiblingOffset},
		{"status_addr", PCBStatusAddressOffset},
		{"flags", PCBFlagsOffset},
		{"pc", PCBProgramCounterOffset},
		{"sp", PCBStackPointerOffset},
		{"sr", PCBStatusRegisterOffset},
		{"pages_used", PCBPagesUsedOffset},
		{"pte", PCBPageTableOffset},
		{"w0", PCBW0Offset},
		{"w1", PCBW0Offset + 1*4},
		{"w2", PCBW0Offset + 2*4},
		{"w3", PCBW0Offset + 3*4},
		{"w4", PCBW0Offset + 4*4},
		{"w5", PCBW0Offset + 5*4},
		{"w6", PCBW0Offset + 6*4},
		{"w7", PCBW0Offset + 7*4},
		{"w8", PCBW0Offset + 8*4},
		{"w9", PCBW0Offset + 9*4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newKernelFixture(t)
			pcb := uint32(PCBVectorStart) + PCBStride
			before := f.snapshotPCB(1)
			f.put(pcb+c.offset, ^f.get(pcb+c.offset))
			after := f.snapshotPCB(1)
			err := f.diffPCB(before, after, nil)
			if err == nil {
				t.Fatalf("diffPCB missed %s", c.name)
			}
			if !strings.Contains(err.Error(), c.name) {
				t.Fatalf("diffPCB error %q does not name %s", err, c.name)
			}
			if err := f.diffPCB(before, after, map[string]bool{c.name: true}); err != nil {
				t.Fatalf("allow-listed %s: %v", c.name, err)
			}
		})
	}
}

// TestKernelControlSnapshotStability runs the real input_int exception flow and
// proves that kernel code, a neighbor's header/frame/bitmap and full 3 MiB page
// table, and the image-window source stay unchanged. The live register snapshot
// also shows that KPTR, ESA and EFA are not disturbed.
func TestKernelControlSnapshotStability(t *testing.T) {
	sample, err := assembler.RunAssembler("../asm/samples/infinite_loop.asm")
	if err != nil {
		t.Fatal(err)
	}
	f := newKernelFixtureBytes(t, controlMemoryBytes)
	f.identityPCBPages(0, 1)
	for off := uint32(KernelCodeStart); off < uint32(KernelCodeEnd); off += pageSize {
		f.mapKernel(off) // cover the full code reservation, not only the image pages
	}

	neighborPCB := uint32(PCBVectorStart) + PCBStride
	neighborTable := neighborPCB + PCBPageTableOffset
	neighborTableBytes := uint32(PCBStride - PCBPageTableOffset)
	if neighborTableBytes != 0x300000 {
		t.Fatalf("neighbor page table = %#x bytes, want 3 MiB", neighborTableBytes)
	}
	// A reserved frame below the fixture tail: the allocator never reaches it,
	// and its bitmap word is away from the target's first free frame.
	neighborFrame := uint32(fixtureFrames) / pageSize / 2 * pageSize
	f.identityPages(neighborFrame / pageSize)
	for i := uint32(0); i < pageSize; i++ {
		f.m.memory[neighborFrame+i] = byte(i*37 + 11)
	}
	f.put(neighborPCB+PCBParentOffset, 0)
	f.put(neighborPCB+PCBChildOffset, 2)
	f.put(neighborPCB+PCBPreviousSiblingOffset, 3)
	f.put(neighborPCB+PCBNextSiblingOffset, 4)
	// Mapped but not ready: the scheduler may scan this slot but must not write it.
	f.put(neighborPCB+PCBFlagsOffset, 1)
	f.put(neighborPCB+PCBPagesUsedOffset, 1)
	f.put(neighborPCB+PCBPageTableOffset, isPteMappedMask|neighborFrame/pageSize)
	for i := uint32(0); i < 10; i++ {
		f.put(neighborPCB+PCBW0Offset+i*4, 0xA5000000+i)
	}
	for _, entry := range []uint32{1, 16, 0x40000, neighborTableBytes/4 - 1} {
		f.put(neighborTable+entry*4, 0xC0DE0000|entry)
	}
	neighborWord := uint32(BitmapStart) + neighborFrame/pageSize/32*4

	// Populate the image window so a stray exec source read or write is visible.
	imageBytes := uint32(ImageWindowEnd - ImageWindowStart)
	for off := uint32(0); off < imageBytes; off += pageSize {
		f.mapKernel(uint32(ImageWindowStart) + off)
	}
	for off := uint32(0); off < imageBytes; off++ {
		f.m.memory[f.phys(uint32(ImageWindowStart)+off)] = byte(off*13 + 7)
	}

	f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), 2)
	f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), ^uint32(0))
	writeInputImage(f, sample)
	f.enterException(inputInt, "input_int", controlExceptionSteps)

	probes := []struct {
		name string
		grab func(*kernelFixture) regionSnapshot
	}{
		{"kernel.code", func(f *kernelFixture) regionSnapshot {
			return f.snapshotRegion("kernel.code", uint32(KernelCodeStart), uint32(KernelCodeEnd-KernelCodeStart))
		}},
		{"image.window", func(f *kernelFixture) regionSnapshot {
			return f.snapshotRegion("image.window", uint32(ImageWindowStart), imageBytes)
		}},
		{"neighbor.header", func(f *kernelFixture) regionSnapshot {
			return f.snapshotRegion("neighbor.header", neighborPCB, PCBPageTableOffset)
		}},
		{"neighbor.frame", func(f *kernelFixture) regionSnapshot {
			return f.snapshotRegion("neighbor.frame", neighborFrame, pageSize)
		}},
		{"neighbor.ptes", func(f *kernelFixture) regionSnapshot {
			return f.snapshotRegion("neighbor.ptes", neighborTable, neighborTableBytes)
		}},
		{"neighbor.bitmap", func(f *kernelFixture) regionSnapshot {
			return f.snapshotRegion("neighbor.bitmap", neighborWord, 4)
		}},
	}
	before := make([]regionSnapshot, len(probes))
	for i, probe := range probes {
		before[i] = probe.grab(f)
	}
	beforePCB := f.snapshotPCB(1)
	beforeRegs := f.snapshotRegisters()

	f.run("input_int", "schedule", controlInputSteps)
	f.runToMRET("schedule", controlScheduleSteps)

	// Positive control: the flow really selected PID 0 and installed its PTE.
	if got := f.get(uint32(GlobalAddress(GlobalRunningPIDOffset))); got != 0 {
		t.Fatalf("running_pid = %d after MRET, want 0", got)
	}
	if got := f.get(uint32(PCBVectorStart) + PCBFlagsOffset); got&1 == 0 {
		t.Fatalf("PCB 0 flags = %#x after MRET, want mapped", got)
	}
	if got := f.get(uint32(PCBVectorStart) + PCBPageTableOffset); got&isPteMappedMask == 0 {
		t.Fatalf("PCB 0 PTE = %#x after MRET, want valid", got)
	}

	for i, probe := range probes {
		if err := f.diffRegion(before[i], probe.grab(f), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.diffPCB(beforePCB, f.snapshotPCB(1), nil); err != nil {
		t.Fatal(err)
	}
	afterRegs := f.snapshotRegisters()
	for _, reg := range []Register{kptr, esa, efa} {
		if afterRegs[reg] != beforeRegs[reg] {
			t.Fatalf("register %d changed: %#x -> %#x", reg, beforeRegs[reg], afterRegs[reg])
		}
	}
}

// TestKernelConsoleIntDispatch raises cause 6 from the idle loop
// (running_pid = -1) and checks that exception_supervisor reaches console_int
// through console_dispatch instead of the invalid-cause panic, and that the
// handler continues into schedule, which returns to the idle loop when no
// process is ready. The console frame is mapped and empty, so the reader wake
// (TestConsoleTransportReaderWake) finds nothing to wake.
func TestKernelConsoleIntDispatch(t *testing.T) {
	f := newKernelFixture(t)
	f.identityPCBPages(0, 1)
	f.mapKernel(uint32(ConsoleFramePhys))
	f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), 2)
	f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0xFFFFFFFF)
	f.enterException(consoleInt, "console_int", controlExceptionSteps)

	s := f.runner("console_int escaped kernel")
	toSchedule := kernelBoundary + f.labels["schedule"]
	s.runBudget("console_int", controlScheduleSteps, "console_int step budget", func(_ Instruction, _ uint32) bool {
		return f.m.registers[pc] == toSchedule
	})

	idle := kernelBoundary + f.labels["loop"]
	s.runBudget("schedule", controlScheduleSteps, "schedule step budget", func(_ Instruction, _ uint32) bool {
		return f.m.registers[pc] == idle
	})
	if got := f.get(uint32(GlobalAddress(GlobalRunningPIDOffset))); got != 0xFFFFFFFF {
		t.Fatalf("running_pid = %#x, want -1 with no ready process", got)
	}
	if !f.m.isInterruptEnabled() {
		t.Fatal("idle loop entered with interrupts disabled: the next console wake could not arrive")
	}
}
