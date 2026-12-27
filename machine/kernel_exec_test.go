package machine

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	assembler "zepa-machine/cross-assembler"
)

// F2-14: exec preparation through a real user SYSCALL #5 on the F2-07 full
// tier. The backing is 1 GiB + 8 pages, so setup leaves the eight user frames
// 0x40000-0x40007 free. One setup run serves every case: execTier saves the
// RAM a case may change and restores it before the next one. Each case builds
// a scene, puts the CPU where schedule leaves a running process (user mode,
// PC 0, UPTR = PCB 3's table) and steps the real kernel instructions from the
// user's SYSCALL until a named kernel label.

const (
	execCallerPID    uint32 = 3
	execNeighbourPID uint32 = 4
	execUserFrames   uint32 = 8
	execFirstFrame          = asmKernelFrames // 0x40000, the first frame setup leaves free
	execBackingBytes        = PhysicalMemoryBytes + execUserFrames*pageSize
	// execTrapBudget bounds one trap run. Measured: 3,348,527 instructions for
	// a 2-page exec, 3,247,556 for 1 page, 3,146,386 to a release refusal.
	// page_release's read-only pass over the whole 0xC0000-entry table takes
	// about 3.1 million of them, and each map_page about 98,000 (its bitmap scan
	// starts at frame 0). The budget leaves about 50% headroom.
	execTrapBudget = 5_000_000
	// execUserSR is user mode with interrupts and the MMU on, as schedule's MRET
	// leaves a process.
	execUserSR = 56
	// execUserSP is the caller's live SP at the trap. Only its saved copy matters.
	execUserSP = 0xBFFFF000
)

// execTier is the full-tier machine shared by the exec cases.
type execTier struct {
	r    *asmSetupRun
	m    *Machine
	base execBase
}

// execRegion is one saved physical byte range.
type execRegion struct {
	start uint32
	data  []byte
}

// execBase is the state a case may change: the globals, the control map with
// the image window, the top kernel-stack page, the bitmap word of the user
// frames, PCB 3 and PCB 4 (headers and full tables), the eight user frames and
// the registers.
type execBase struct {
	regions []execRegion
	regs    map[Register]uint32
}

func execPCB(pid uint32) uint32   { return uint32(PCBVectorStart) + pid*PCBStride }
func execTable(pid uint32) uint32 { return execPCB(pid) + PCBPageTableOffset }
func execFramePhys(frame uint32) uint32 {
	return frame * pageSize
}

// execBitmapWord is the physical bitmap word that holds the user frames.
func execBitmapWord() uint32 { return asmBitmap + execFirstFrame/8 }

func execSavedRanges() [][2]uint32 {
	stack := uint32(KernelStackEnd)
	return [][2]uint32{
		{uint32(KernelGlobalsStart), uint32(KernelGlobalsEnd)},
		{uint32(ControlRegionStart), uint32(ImageWindowEnd)},
		{stack - pageSize, stack},
		{execBitmapWord(), execBitmapWord() + 4},
		{execPCB(execCallerPID), execPCB(execCallerPID) + PCBStride},
		{execPCB(execNeighbourPID), execPCB(execNeighbourPID) + PCBStride},
		{execFramePhys(execFirstFrame), execFramePhys(execFirstFrame + execUserFrames)},
	}
}

func saveExecBase(m *Machine) execBase {
	var b execBase
	for _, rng := range execSavedRanges() {
		b.regions = append(b.regions, execRegion{rng[0], append([]byte(nil), m.memory[rng[0]:rng[1]]...)})
	}
	b.regs = make(map[Register]uint32, len(m.registers))
	for reg, value := range m.registers {
		b.regs[reg] = value
	}
	return b
}

func (b execBase) restore(m *Machine) {
	for _, region := range b.regions {
		copy(m.memory[region.start:], region.data)
	}
	clear(m.registers)
	for reg, value := range b.regs {
		m.registers[reg] = value
	}
}

// newExecTier runs the real setup on 1 GiB + 8 pages and checks that the
// extra pages are the free user frames 0x40000-0x40007.
func newExecTier(t *testing.T) *execTier {
	t.Helper()
	r := newFullTierRunBytes(t, execBackingBytes)
	m := r.m
	if problem := r.checkSetupStructures(); problem != "" {
		t.Fatal(problem)
	}
	if got := physWord(m, uint32(GlobalAddress(GlobalMemorySizeOffset))); got != execBackingBytes {
		t.Fatalf("memory_size = %#x, want the backing %#x", got, execBackingBytes)
	}
	if got := physWord(m, execBitmapWord()); got != 0 {
		t.Fatalf("bitmap word for frames %#x.. = %#x, want every user frame free", execFirstFrame, got)
	}
	if got := physWord(m, execBitmapWord()-4); got != ^uint32(0) {
		t.Fatalf("bitmap word for frames %#x.. = %#x, want reserved", execFirstFrame-32, got)
	}
	return &execTier{r: r, m: m, base: saveExecBase(m)}
}

// execScene describes one case's processes and frames.
type execScene struct {
	// pages are the caller's old pages. The frame of page 0 starts with the
	// assembled SYSCALL #5; every other word of every old frame holds a sentinel.
	pages []userPage
	// pagesUsed, when set, replaces the caller's consistent pages_used.
	pagesUsed *uint32
	// neighbour lists PID 4's pages; none means PID 4 stays unmapped.
	neighbour []userPage
	// reserved user frames are only marked used in the bitmap.
	reserved []uint32
}

func execSentinel(frame, off uint32) uint32 { return 0xA5000000 | (frame&0xFF)<<16 | off }
func execGarbage(frame, off uint32) uint32  { return 0xDB000000 | (frame&0xFF)<<16 | off | 1 }

// execSyscall5 is the assembled user instruction SYSCALL #5.
func execSyscall5(t *testing.T) []byte {
	t.Helper()
	parsed, err := assembler.LoadAssemblyFromReader(strings.NewReader("SYSCALL #5\n"))
	if err != nil {
		t.Fatal(err)
	}
	image, err := assembler.ConvertInstructionsToBinary(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if len(image) != 4 {
		t.Fatalf("SYSCALL #5 assembled to %d bytes", len(image))
	}
	return image
}

func (x *execTier) setFrameUsed(frame uint32) {
	word := execBitmapWord() + (frame-execFirstFrame)/32*4
	putPhysWord(x.m, word, physWord(x.m, word)|1<<(frame%32))
}

func (x *execTier) frameUsed(frame uint32) bool {
	word := execBitmapWord() + (frame-execFirstFrame)/32*4
	return physWord(x.m, word)>>(frame%32)&1 == 1
}

func (x *execTier) fillFrame(frame uint32, word func(frame, off uint32) uint32) {
	base := execFramePhys(frame)
	for off := uint32(0); off < pageSize; off += 4 {
		putPhysWord(x.m, base+off, word(frame, off))
	}
}

func (x *execTier) setFamily(pid, parent, child, prev, next, flags uint32) {
	p := execPCB(pid)
	for i, v := range []uint32{parent, child, prev, next} {
		putPhysWord(x.m, p+uint32(i)*4, v)
	}
	putPhysWord(x.m, p+PCBFlagsOffset, flags)
}

func (x *execTier) mapOld(pid uint32, p userPage) {
	putPhysWord(x.m, execTable(pid)+p.index*4, isPteMappedMask|p.frame)
	x.setFrameUsed(p.frame)
	used := execPCB(pid) + PCBPagesUsedOffset
	putPhysWord(x.m, used, physWord(x.m, used)+1)
}

// build restores the base state and installs the scene. PID 3 runs with
// parent 1, child 5 and siblings 2 and 4; PID 4, when mapped, is ready with
// its own pages and distinct saved registers. Free user frames hold garbage.
func (x *execTier) build(t *testing.T, sc execScene) {
	t.Helper()
	x.base.restore(x.m)
	m := x.m
	used := map[uint32]bool{}
	x.setFamily(execCallerPID, 1, 5, 2, execNeighbourPID, 1) // mapped, running
	putPhysWord(m, execPCB(execCallerPID)+PCBStatusAddressOffset, 0x2000)
	for _, p := range sc.pages {
		x.fillFrame(p.frame, execSentinel)
		x.mapOld(execCallerPID, p)
		used[p.frame] = true
		if p.index == 0 {
			copy(m.memory[execFramePhys(p.frame):], execSyscall5(t))
		}
	}
	if sc.pagesUsed != nil {
		putPhysWord(m, execPCB(execCallerPID)+PCBPagesUsedOffset, *sc.pagesUsed)
	}
	if len(sc.neighbour) > 0 {
		x.setFamily(execNeighbourPID, 1, none, execCallerPID, none, 9) // mapped, ready
		n := execPCB(execNeighbourPID)
		for i := uint32(0); i < 13; i++ {
			putPhysWord(m, n+PCBW0Offset+i*4, 0x44000000|i)
		}
		for _, p := range sc.neighbour {
			x.fillFrame(p.frame, execSentinel)
			x.mapOld(execNeighbourPID, p)
			used[p.frame] = true
		}
	}
	for _, frame := range sc.reserved {
		x.setFrameUsed(frame)
		used[frame] = true
	}
	for frame := execFirstFrame; frame < execFirstFrame+execUserFrames; frame++ {
		if !used[frame] {
			x.fillFrame(frame, execGarbage)
		}
	}
}

// execStore is one store with the UPTR it was made under.
type execStore struct {
	asmAccessEvent
	uptr uint32
}

// execRun is the observed outcome of one trap run.
type execRun struct {
	stop       string           // label the run stopped at ("" for an until stop)
	steps      int              // instructions executed from the user SYSCALL on
	start      int              // stepper step number of the user SYSCALL
	labelSteps map[string]int   // stepper step at which each watched label was first reached
	header     []byte           // PCB 3's 80-byte header when PC first reached exec
	liveW8     uint32           // live W8 when PC first reached exec
	stores     []execStore      // every store, with its UPTR
	loads      []asmAccessEvent // loads, except those from PCB 3's page table
	tableLoads int              // loads from PCB 3's page table (page_release's scans)
	regs       map[Register]uint32
}

// execTrapOptions select the stop condition and guards of one trap run.
type execTrapOptions struct {
	imageID uint32 // live W8 at the SYSCALL
	// guard fails the run when PC reaches kill or schedule.
	guard bool
	// stops are labels whose kernel VA ends the run when PC reaches it.
	stops []string
	// until, when set, also ends the run after an executed instruction.
	until  func(inst Instruction, pcBefore uint32) bool
	budget int
}

// execWatched are the labels whose first arrival a run records.
var execWatched = []string{"exception_supervisor", "syscall_int", "exec", "image_validate", "event_publish",
	"page_release", "map_page", "kill", "schedule", "exec_pages_prepared", "exec_fail"}

// trap puts the CPU where schedule leaves running PID 3 and steps from its
// SYSCALL #5 at VA 0. It fails on a second exception_supervisor entry, on
// budget exhaustion and, with guard, when PC reaches kill or schedule.
func (x *execTier) trap(t *testing.T, o execTrapOptions) execRun {
	t.Helper()
	r, m := x.r, x.m
	regs := m.registers
	for i := w0; i <= w7; i++ {
		regs[i] = 0x70000000 | uint32(i)*0x111
	}
	regs[w8], regs[w9] = o.imageID, 0x99999999
	regs[k0], regs[k1] = 0x0C0C0C0C, 0x1C1C1C1C
	regs[sp] = execUserSP
	regs[uptr] = execTable(execCallerPID)
	regs[pc] = 0
	regs[sr] = execUserSR
	putPhysWord(m, uint32(GlobalAddress(GlobalRunningPIDOffset)), execCallerPID)
	if regs[esa] != r.esaWant {
		t.Fatalf("ESA = %#x, want exception_supervisor %#x", regs[esa], r.esaWant)
	}

	run := execRun{start: r.s.steps, labelSteps: map[string]int{}}
	watch := map[uint32]string{}
	for _, name := range execWatched {
		if off, ok := r.k.labels[name]; ok {
			watch[kernelBoundary+off] = name
		}
	}
	stopPC := map[uint32]string{}
	for _, name := range o.stops {
		stopPC[kernelBoundary+r.k.label(t, name)] = name
	}
	tableLo := execTable(execCallerPID) + kernelBoundary
	tableHi := tableLo + PCBStride - PCBPageTableOffset

	loads, stores := r.s.onLoad, r.s.onStore
	r.s.onLoad = append(append([]func(asmAccessEvent){}, loads...), func(ev asmAccessEvent) {
		if ev.virt >= tableLo && ev.virt < tableHi {
			run.tableLoads++
			return
		}
		run.loads = append(run.loads, ev)
	})
	r.s.onStore = append(append([]func(asmAccessEvent){}, stores...), func(ev asmAccessEvent) {
		run.stores = append(run.stores, execStore{ev, m.registers[uptr]})
	})
	defer func() { r.s.onLoad, r.s.onStore = loads, stores }()

	budget := o.budget
	if budget == 0 {
		budget = execTrapBudget
	}
	entries := 0
	r.s.runBudget("exec trap", budget, "exec trap budget", func(inst Instruction, pcBefore uint32) bool {
		now := m.registers[pc]
		if name, ok := watch[now]; ok {
			if _, seen := run.labelSteps[name]; !seen {
				run.labelSteps[name] = r.s.steps
			}
			switch name {
			case "exception_supervisor":
				if entries++; entries > 1 {
					r.s.fail("second exception_supervisor entry")
				}
			case "exec":
				if run.header == nil {
					p := execPCB(execCallerPID)
					run.header = append([]byte(nil), m.memory[p:p+PCBPageTableOffset]...)
					run.liveW8 = m.registers[w8]
				}
			case "kill", "schedule":
				if o.guard {
					r.s.fail("exec reached " + name)
				}
			}
		}
		if name, ok := stopPC[now]; ok {
			run.stop = name
			return true
		}
		return o.until != nil && o.until(inst, pcBefore)
	})
	run.steps = r.s.steps - run.start
	run.regs = make(map[Register]uint32, len(m.registers))
	for reg, value := range m.registers {
		run.regs[reg] = value
	}
	return run
}

// savedWord reads a word of PCB 3.
func (x *execTier) savedWord(off uint32) uint32 { return physWord(x.m, execPCB(execCallerPID)+off) }

// execFrame is the physical base of exec's 8-word kernel-stack frame; its
// kernel virtual address is 0xFFFCFFE0.
const execFrame = uint32(KernelStackEnd) - 32

// frameWord reads a word of exec's frame.
func (x *execTier) frameWord(off uint32) uint32 { return physWord(x.m, execFrame+off) }

// TestKernelExecTrapSelfTest checks the trap runner end to end: a user
// SYSCALL #5 with live W8 = 0x00012345 enters exec through the exception
// supervisor and syscall_int, and exec builds its frame from the saved
// context, not from the live W8 the supervisor reused.
func TestKernelExecTrapSelfTest(t *testing.T) {
	const imageID = 0x00012345
	x := newExecTier(t)
	x.build(t, execScene{pages: []userPage{{0, execFirstFrame + 5}}})
	run := x.trap(t, execTrapOptions{imageID: imageID, guard: true,
		stops: []string{"exec_pages_prepared", "exec_fail"}, budget: 10_000})
	for _, name := range []string{"exception_supervisor", "syscall_int", "exec"} {
		if _, ok := run.labelSteps[name]; !ok {
			t.Fatalf("%s was not reached", name)
		}
	}
	if run.liveW8 == imageID {
		t.Fatalf("live W8 at exec = %#x: the run does not show recovery from the saved W8", run.liveW8)
	}
	if got := x.savedWord(PCBW0Offset + 8*4); got != imageID {
		t.Fatalf("saved W8 = %#x, want %#x", got, imageID)
	}
	if got := x.savedWord(PCBProgramCounterOffset); got != 4 {
		t.Fatalf("saved PC = %#x, want 4 (after the SYSCALL)", got)
	}
	if got := run.regs[sp]; got != asmKernelStackTop-32 {
		t.Fatalf("SP = %#x, want frame base %#x", got, asmKernelStackTop-32)
	}
	for _, f := range []struct {
		name      string
		off, want uint32
	}{
		{"PID", 0x00, execCallerPID},
		{"ImageID", 0x04, imageID},
		{"PCB VA", 0x08, execPCB(execCallerPID) + kernelBoundary},
	} {
		if got := x.frameWord(f.off); got != f.want {
			t.Errorf("frame %s = %#x, want %#x", f.name, got, f.want)
		}
	}
	for _, ev := range run.stores {
		if ev.uptr != execTable(execCallerPID) {
			t.Errorf("store at step %d under UPTR %#x", ev.step, ev.uptr)
		}
	}
	t.Logf("SYSCALL #5 reached %s in %d instructions", run.stop, run.steps)
}

// TestKernelDispatchSyscallIDs runs syscall_int on the compact fixture: IDs
// 0-4 keep their handlers, 5 reaches exec, 6 and 7 reach the console handlers
// (F1-05), and 8 takes the invalid-syscall path (saved W9 = -1, then
// schedule).
func TestKernelDispatchSyscallIDs(t *testing.T) {
	for id, handler := range []string{"fork", "wait", "exit", "getPID", "rele", "exec", "console_read_handler", "console_write_handler"} {
		t.Run(handler, func(t *testing.T) {
			f := newKernelFixture(t)
			f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
			f.m.registers[w9] = uint32(id)
			f.run("syscall_int", handler, 40)
		})
	}
	t.Run("invalid 8", func(t *testing.T) {
		f := newKernelFixture(t)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
		f.put(uint32(PCBVectorStart)+PCBW9Offset, 8)
		f.m.registers[w9] = 8
		f.run("syscall_int", "schedule", 60)
		if got := f.get(uint32(PCBVectorStart) + PCBW9Offset); got != ^uint32(0) {
			t.Fatalf("saved W9 = %#x, want -1", got)
		}
	})
}

// Exec cases on the full tier.

const (
	execStageValidation = 1
	execStageStart      = 2
	execStageRelease    = 3
	execStageAllocation = 4
	execValidID         = validateImageID // the descriptor's ImageID, 7
	// execHoldSteps are executed after a continuation is reached to check the
	// CPU stays at the label without storing.
	execHoldSteps = 16
)

// execSnapshot is the caller-visible state the cases compare against.
type execSnapshot struct {
	pcb3, pcb4, frames, slot []byte
	bitmap                   uint32
}

func (x *execTier) snapshot() execSnapshot {
	m := x.m
	grab := func(start, end uint32) []byte { return append([]byte(nil), m.memory[start:end]...) }
	return execSnapshot{
		pcb3:   grab(execPCB(execCallerPID), execPCB(execCallerPID)+PCBStride),
		pcb4:   grab(execPCB(execNeighbourPID), execPCB(execNeighbourPID)+PCBStride),
		frames: grab(execFramePhys(execFirstFrame), execFramePhys(execFirstFrame+execUserFrames)),
		slot:   grab(eventSlotPhys, eventSlotEnd),
		bitmap: physWord(m, execBitmapWord()),
	}
}

// firstDiff names the first word that differs between two byte ranges that
// start at physical base, or returns "".
func firstDiff(name string, base uint32, before, after []byte) string {
	for i := 0; i+4 <= len(before); i += 4 {
		b, a := binary.LittleEndian.Uint32(before[i:]), binary.LittleEndian.Uint32(after[i:])
		if a != b {
			return fmt.Sprintf("%s word %#x changed: %#x -> %#x", name, base+uint32(i), b, a)
		}
	}
	return ""
}

// assertCallerIntact checks that PCB 3 (header against its value at the
// trap, page table against the scene), the bitmap word, the user frames and,
// unless slotChanged, the event slot are unchanged.
func (x *execTier) assertCallerIntact(t *testing.T, run execRun, before execSnapshot, slotChanged bool) {
	t.Helper()
	after := x.snapshot()
	p := execPCB(execCallerPID)
	for _, d := range []string{
		firstDiff("PCB 3 header", p, run.header, after.pcb3[:PCBPageTableOffset]),
		firstDiff("PCB 3 page table", p+PCBPageTableOffset, before.pcb3[PCBPageTableOffset:], after.pcb3[PCBPageTableOffset:]),
		firstDiff("user frames", execFramePhys(execFirstFrame), before.frames, after.frames),
		firstDiff("PCB 4", execPCB(execNeighbourPID), before.pcb4, after.pcb4),
	} {
		if d != "" {
			t.Error(d)
		}
	}
	if after.bitmap != before.bitmap {
		t.Errorf("user-frame bitmap word %#x -> %#x", before.bitmap, after.bitmap)
	}
	if !slotChanged {
		if d := firstDiff("event slot", eventSlotPhys, before.slot, after.slot); d != "" {
			t.Error(d)
		}
	}
}

// assertTrapContext checks that the exception supervisor saved the caller's
// live user registers, so "unchanged since the trap" means "as the user left
// them": W0-W7 and W8 = ImageID as set by trap, W9 = 5, PC 4, SP and SR.
func (x *execTier) assertTrapContext(t *testing.T, run execRun, imageID uint32) {
	t.Helper()
	word := func(off uint32) uint32 { return binary.LittleEndian.Uint32(run.header[off:]) }
	for i := uint32(0); i < 8; i++ {
		if got, want := word(PCBW0Offset+i*4), 0x70000000|i*0x111; got != want {
			t.Errorf("saved W%d = %#x, want %#x", i, got, want)
		}
	}
	for _, f := range []struct {
		name      string
		off, want uint32
	}{
		{"W8", PCBW0Offset + 32, imageID}, {"W9", PCBW9Offset, 5}, {"PC", PCBProgramCounterOffset, 4},
		{"SP", PCBStackPointerOffset, execUserSP}, {"SR", PCBStatusRegisterOffset, execUserSR},
	} {
		if got := word(f.off); got != f.want {
			t.Errorf("saved %s = %#x, want %#x", f.name, got, f.want)
		}
	}
}

// execFrameWant is the expected frame and continuation state.
type execFrameWant struct {
	imageID, length, needed, prepared, stage, reason uint32
}

// assertFail checks the exec_fail registers (D4) and frame (D2).
func (x *execTier) assertFail(t *testing.T, run execRun, w execFrameWant, uptrWant uint32) {
	t.Helper()
	if run.stop != "exec_fail" {
		t.Fatalf("stopped at %q, want exec_fail", run.stop)
	}
	x.assertRegs(t, run, map[Register]uint32{w0: execCallerPID, w1: w.imageID, w2: w.reason, w3: w.stage, w4: w.prepared}, uptrWant)
	x.assertFrame(t, w)
}

func (x *execTier) assertRegs(t *testing.T, run execRun, want map[Register]uint32, uptrWant uint32) {
	t.Helper()
	want[sp] = asmKernelStackTop - 32
	want[k0] = kernelBoundary
	want[uptr] = uptrWant
	for reg, value := range want {
		if got := run.regs[reg]; got != value {
			t.Errorf("%s at %s = %#x, want %#x", getRegisterName(reg), run.stop, got, value)
		}
	}
	if run.regs[sr]&(8|16) != 0 {
		t.Errorf("SR = %#x at %s, want kernel mode with interrupts off", run.regs[sr], run.stop)
	}
}

func (x *execTier) assertFrame(t *testing.T, w execFrameWant) {
	t.Helper()
	for _, f := range []struct {
		name      string
		off, want uint32
	}{
		{"PID", 0x00, execCallerPID}, {"ImageID", 0x04, w.imageID},
		{"PCB VA", 0x08, execPCB(execCallerPID) + kernelBoundary}, {"length", 0x0C, w.length},
		{"pages needed", 0x10, w.needed}, {"pages prepared", 0x14, w.prepared},
		{"stage", 0x18, w.stage}, {"reason", 0x1C, w.reason},
	} {
		if got := x.frameWord(f.off); got != f.want {
			t.Errorf("frame %s = %#x, want %#x", f.name, got, f.want)
		}
	}
}

// assertHeld executes execHoldSteps more instructions and checks that the PC
// stays at the continuation label, interrupts stay off and nothing is stored.
func (x *execTier) assertHeld(t *testing.T, label string) {
	t.Helper()
	s := x.r.s
	want := kernelBoundary + x.r.k.label(t, label)
	stored := 0
	stores := s.onStore
	s.onStore = append(append([]func(asmAccessEvent){}, stores...), func(asmAccessEvent) { stored++ })
	defer func() { s.onStore = stores }()
	for i := 0; i < execHoldSteps; i++ {
		s.step()
		if got := x.m.registers[pc]; got != want {
			t.Fatalf("hold step %d: PC = %#x, want %s %#x", i, got, label, want)
		}
	}
	if stored != 0 || x.m.registers[sr]&16 != 0 {
		t.Fatalf("held at %s: %d stores, SR = %#x", label, stored, x.m.registers[sr])
	}
}

// userStores returns the stores to user virtual addresses.
func userStores(run execRun) []execStore {
	var out []execStore
	for _, ev := range run.stores {
		if ev.virt < kernelBoundary {
			out = append(out, ev)
		}
	}
	return out
}

// execOldPages is the caller's two-page old image: the SYSCALL page and one
// data page, in frames above the ones the allocator hands out first.
var execOldPages = []userPage{{0, execFirstFrame + 5}, {1, execFirstFrame + 6}}

// execNeighbourPages gives PID 4 one page in the first user frame.
var execNeighbourPages = []userPage{{0, execFirstFrame}}

func execStops() []string { return []string{"exec_pages_prepared", "exec_fail"} }

// TestKernelExecRejections: every refusal before the destructive phase reaches
// exec_fail with the caller, its memory and page accounting untouched.
func TestKernelExecRejections(t *testing.T) {
	x := newExecTier(t)
	cases := []struct {
		name    string
		request uint32
		mutate  func(*Machine)
		want    execFrameWant
	}{
		{name: "mismatched ImageID", request: 9,
			want: execFrameWant{stage: execStageValidation, reason: uint32(ReasonImageUnavailable)}},
		// The production state since F2-16: the host bootstrap is published and
		// ready, but nothing publishes an image descriptor yet.
		{name: "no image published", request: execValidID, mutate: func(m *Machine) { setFullDescriptorValid(m, 0) },
			want: execFrameWant{stage: execStageValidation, reason: uint32(ReasonImageUnavailable)}},
		{name: "host not ready", request: execValidID, mutate: func(m *Machine) { setFullHostReady(m, 0) },
			want: execFrameWant{stage: execStageValidation, reason: uint32(ReasonImageUnavailable)}},
		{name: "misaligned length", request: execValidID, mutate: func(m *Machine) { putFullControl(m, ctrlLengthWord, 130) },
			want: execFrameWant{stage: execStageValidation, reason: uint32(ReasonInvalidImage)}},
		{name: "busy event slot", request: execValidID, mutate: func(m *Machine) { setEventTokens(m, 2, 1) },
			want: execFrameWant{stage: execStageStart, reason: eventPublishBusy, length: 128, needed: 1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x.build(t, execScene{pages: execOldPages, neighbour: execNeighbourPages})
			prepareFullImage(t, x.m, execValidID, 128)
			if c.mutate != nil {
				c.mutate(x.m)
			}
			before := x.snapshot()
			run := x.trap(t, execTrapOptions{imageID: c.request, guard: true, stops: execStops()})
			c.want.imageID = c.request
			x.assertFail(t, run, c.want, execTable(execCallerPID))
			x.assertTrapContext(t, run, c.request)
			x.assertCallerIntact(t, run, before, false)
			if s := userStores(run); len(s) != 0 {
				t.Errorf("stores to user addresses: %+v", s)
			}
			x.assertHeld(t, "exec_fail")
			t.Logf("%s: exec_fail in %d instructions", c.name, run.steps)
		})
	}
}

// assertStartedEvent checks that the event slot holds exec-started for the
// caller with a fresh valid token.
func (x *execTier) assertStartedEvent(t *testing.T, imageID, token uint32) {
	t.Helper()
	for _, f := range []struct {
		name      string
		off, want uint32
	}{
		{"kind", EventKindOffset, uint32(EventExecStarted)}, {"reason", EventReasonOffset, 0},
		{"PID", EventPIDOffset, execCallerPID}, {"ImageID", EventImageIDOffset, imageID},
		{"RequestID", EventRequestIDOffset, 0}, {"valid", EventValidTokenOffset, token},
		{"reserved", EventReservedOffset, 0},
	} {
		if got := eventWord(x.m, f.off); got != f.want {
			t.Errorf("event %s = %#x, want %#x", f.name, got, f.want)
		}
	}
}

// pageReleaseReturn stops a run at the first instruction after page_release
// returns to its caller (its JMPR W8).
func (x *execTier) pageReleaseReturn(t *testing.T) func(Instruction, uint32) bool {
	lo := kernelBoundary + x.r.k.label(t, "page_release")
	hi := kernelBoundary + x.r.k.label(t, "image_validate")
	return func(inst Instruction, pcBefore uint32) bool {
		return inst.opcode == JMPR && inst.rs1 == w8 && pcBefore >= lo && pcBefore < hi
	}
}

// TestKernelExecRelease: after exec-started, page_release runs on the caller's
// own table, without kill or schedule (the trap guard is on in every run).
func TestKernelExecRelease(t *testing.T) {
	x := newExecTier(t)

	t.Run("inconsistent pages_used", func(t *testing.T) {
		three := uint32(3)
		x.build(t, execScene{pages: execOldPages, pagesUsed: &three, neighbour: execNeighbourPages})
		prepareFullImage(t, x.m, execValidID, 128)
		before := x.snapshot()
		run := x.trap(t, execTrapOptions{imageID: execValidID, guard: true, stops: execStops()})
		x.assertFail(t, run, execFrameWant{imageID: execValidID, length: 128, needed: 1,
			stage: execStageRelease, reason: uint32(ReasonInvalidLayout)}, execTable(execCallerPID))
		x.assertTrapContext(t, run, execValidID)
		x.assertCallerIntact(t, run, before, true)
		x.assertStartedEvent(t, execValidID, 1)
		if s := userStores(run); len(s) != 0 {
			t.Errorf("stores to user addresses: %+v", s)
		}
		x.assertHeld(t, "exec_fail")
		t.Logf("release refusal: exec_fail in %d instructions", run.steps)
	})

	t.Run("release returns 0", func(t *testing.T) {
		x.build(t, execScene{pages: execOldPages, neighbour: execNeighbourPages})
		prepareFullImage(t, x.m, execValidID, 128)
		before := x.snapshot()
		run := x.trap(t, execTrapOptions{imageID: execValidID, guard: true, stops: execStops(), until: x.pageReleaseReturn(t)})
		if run.stop != "" || run.regs[w9] != 0 {
			t.Fatalf("stopped at %q with W9 = %d, want page_release's return with 0", run.stop, run.regs[w9])
		}
		if got := run.regs[uptr]; got != execTable(execCallerPID) {
			t.Errorf("UPTR = %#x, want PCB 3's table %#x", got, execTable(execCallerPID))
		}
		after := x.snapshot()
		for i := 0; i+4 <= len(after.pcb3)-int(PCBPageTableOffset); i += 4 {
			if pte := binary.LittleEndian.Uint32(after.pcb3[int(PCBPageTableOffset)+i:]); pte&isPteMappedMask != 0 {
				t.Fatalf("PTE %#x = %#x still valid", i/4, pte)
			}
		}
		if got := x.savedWord(PCBPagesUsedOffset); got != 0 {
			t.Errorf("pages_used = %d, want 0", got)
		}
		for _, p := range execOldPages {
			if x.frameUsed(p.frame) {
				t.Errorf("old frame %#x still used", p.frame)
			}
		}
		if !x.frameUsed(execNeighbourPages[0].frame) {
			t.Error("PID 4's frame was freed")
		}
		// Only pages_used may change in PCB 3's header: family, status
		// address, saved context and flags stay as the trap left them.
		header := after.pcb3[:PCBPageTableOffset]
		used := PCBPagesUsedOffset
		if d := firstDiff("PCB 3 header", execPCB(execCallerPID), append(append([]byte(nil), run.header[:used]...), run.header[used+4:]...),
			append(append([]byte(nil), header[:used]...), header[used+4:]...)); d != "" {
			t.Error(d)
		}
		x.assertTrapContext(t, run, execValidID)
		if d := firstDiff("PCB 4", execPCB(execNeighbourPID), before.pcb4, after.pcb4); d != "" {
			t.Error(d)
		}
		x.assertStartedEvent(t, execValidID, 1)
		t.Logf("page_release returned 0 after %d instructions (%d loads from the caller's table)", run.steps, run.tableLoads)
	})
}

// assertTable checks that PCB 3's valid PTEs are exactly want (page -> frame)
// and that pages_used matches.
func (x *execTier) assertTable(t *testing.T, want map[uint32]uint32) {
	t.Helper()
	table := x.m.memory[execTable(execCallerPID) : execPCB(execCallerPID)+PCBStride]
	valid := 0
	for i := 0; i+4 <= len(table); i += 4 {
		pte := binary.LittleEndian.Uint32(table[i:])
		if pte&isPteMappedMask == 0 {
			continue
		}
		valid++
		page := uint32(i / 4)
		frame, ok := want[page]
		if !ok || pte != isPteMappedMask|frame {
			t.Errorf("PTE %#x = %#x, want %v", page, pte, want)
		}
	}
	if valid != len(want) {
		t.Errorf("%d valid PTEs, want %d", valid, len(want))
	}
	if got := x.savedWord(PCBPagesUsedOffset); got != uint32(len(want)) {
		t.Errorf("pages_used = %d, want %d", got, len(want))
	}
}

// assertBitmap checks the user-frame bitmap bits: exactly the frames in used.
func (x *execTier) assertBitmap(t *testing.T, used ...uint32) {
	t.Helper()
	var want uint32
	for _, frame := range used {
		want |= 1 << (frame - execFirstFrame)
	}
	if got := physWord(x.m, execBitmapWord()); got != want {
		t.Errorf("user-frame bitmap word = %#x, want %#x", got, want)
	}
}

// assertZeroPages checks every word of the given user pages through the
// caller's mapping.
func (x *execTier) assertZeroPages(t *testing.T, pages ...uint32) {
	t.Helper()
	m := x.m
	saved := m.registers[uptr]
	m.registers[uptr] = execTable(execCallerPID)
	defer func() { m.registers[uptr] = saved }()
	for _, page := range pages {
		for off := uint32(0); off < pageSize; off += 4 {
			phys, ok := m.lookupPhysical(page*pageSize+off, 4)
			if !ok {
				t.Fatalf("user page %#x is not mapped", page)
			}
			if got := physWord(m, phys); got != 0 {
				t.Fatalf("user page %#x word %#x = %#x, want 0", page, off, got)
			}
		}
	}
}

// assertNoWindowPayloadLoad checks that nothing read the image window past
// its length prefix.
func assertNoWindowPayloadLoad(t *testing.T, run execRun) {
	t.Helper()
	lo := uint32(ImageWindowStart) + ImageLengthPrefixBytes + kernelBoundary
	hi := uint32(ImageWindowEnd) + kernelBoundary
	for _, ev := range run.loads {
		if ev.virt >= lo && ev.virt < hi {
			t.Errorf("load from the image window at %#x, step %d", ev.virt, ev.step)
		}
	}
}

// assertPublishBeforeDestruction checks that the exec-started token store
// precedes the first store to PCB 3's table, its pages_used or the bitmap.
func assertPublishBeforeDestruction(t *testing.T, run execRun) {
	t.Helper()
	token, first := -1, -1
	tableLo, tableHi := execPCB(execCallerPID)+PCBPagesUsedOffset, execPCB(execCallerPID)+PCBStride
	for _, ev := range run.stores {
		switch {
		case ev.phys == eventSlotPhys+EventValidTokenOffset && token < 0:
			token = ev.step
		case (ev.phys >= tableLo && ev.phys < tableHi) || (ev.phys >= asmBitmap && ev.phys < uint32(BitmapEnd)):
			if first < 0 {
				first = ev.step
			}
		}
	}
	if token < 0 || first < 0 || token > first {
		t.Errorf("exec-started token store at step %d, first PTE/bitmap store at step %d", token, first)
	}
}

// assertUserStoresUnderCaller checks that every store to a user address was
// made with UPTR = PCB 3's table, and returns how many there were.
func assertUserStoresUnderCaller(t *testing.T, run execRun) int {
	t.Helper()
	stores := userStores(run)
	for _, ev := range stores {
		if ev.uptr != execTable(execCallerPID) {
			t.Fatalf("user store to %#x at step %d under UPTR %#x", ev.virt, ev.step, ev.uptr)
		}
	}
	return len(stores)
}

// assertHeaderKept checks PCB 3's header against its value at the trap,
// except pages_used.
func (x *execTier) assertHeaderKept(t *testing.T, run execRun) {
	t.Helper()
	p := execPCB(execCallerPID)
	now := x.m.memory[p : p+PCBPageTableOffset]
	used := PCBPagesUsedOffset
	strip := func(b []byte) []byte { return append(append([]byte(nil), b[:used]...), b[used+4:]...) }
	if d := firstDiff("PCB 3 header (without pages_used)", p, strip(run.header), strip(now)); d != "" {
		t.Error(d)
	}
}

// TestKernelExecPreparation runs exec through allocation: the success paths
// stop at exec_pages_prepared, a frame shortage stops at exec_fail stage 4.
func TestKernelExecPreparation(t *testing.T) {
	x := newExecTier(t)
	f := func(i uint32) uint32 { return execFirstFrame + i }

	success := []struct {
		name   string
		length uint32
		table  map[uint32]uint32 // new page -> frame
	}{
		// PID 4 owns frame 0, so map_page hands out frames 1 and 2, which
		// hold garbage; the old frames 5 and 6 end up free.
		{"5000-byte image", 5000, map[uint32]uint32{0: f(1), 1: f(2)}},
		{"4096-byte image", 4096, map[uint32]uint32{0: f(1)}},
	}
	for _, c := range success {
		t.Run(c.name, func(t *testing.T) {
			x.build(t, execScene{pages: execOldPages, neighbour: execNeighbourPages})
			prepareFullImage(t, x.m, execValidID, c.length)
			before := x.snapshot()
			run := x.trap(t, execTrapOptions{imageID: execValidID, guard: true, stops: execStops()})
			if run.stop != "exec_pages_prepared" {
				t.Fatalf("stopped at %q (W2 = %d, W3 = %d), want exec_pages_prepared", run.stop, run.regs[w2], run.regs[w3])
			}
			pages := uint32(len(c.table))
			x.assertRegs(t, run, map[Register]uint32{w0: execCallerPID, w1: execValidID, w2: c.length, w3: pages,
				w4: execPCB(execCallerPID) + kernelBoundary}, execTable(execCallerPID))
			x.assertFrame(t, execFrameWant{imageID: execValidID, length: c.length, needed: pages, prepared: pages})
			x.assertTable(t, c.table)
			used := []uint32{execNeighbourPages[0].frame}
			var newPages []uint32
			for page, frame := range c.table {
				used = append(used, frame)
				newPages = append(newPages, page)
			}
			x.assertBitmap(t, used...)
			x.assertZeroPages(t, newPages...)
			x.assertHeaderKept(t, run)
			x.assertTrapContext(t, run, execValidID)
			after := x.snapshot()
			if d := firstDiff("PCB 4", execPCB(execNeighbourPID), before.pcb4, after.pcb4); d != "" {
				t.Error(d)
			}
			n := execFramePhys(execNeighbourPages[0].frame) - execFramePhys(execFirstFrame)
			if d := firstDiff("PID 4 frame", execFramePhys(execNeighbourPages[0].frame), before.frames[n:n+pageSize], after.frames[n:n+pageSize]); d != "" {
				t.Error(d)
			}
			x.assertStartedEvent(t, execValidID, 1)
			assertPublishBeforeDestruction(t, run)
			if got, want := assertUserStoresUnderCaller(t, run), int(pages*pageSize/4); got != want {
				t.Errorf("%d user stores, want %d (one per zeroed word)", got, want)
			}
			assertNoWindowPayloadLoad(t, run)
			x.assertHeld(t, "exec_pages_prepared")
			t.Logf("%s: exec_pages_prepared in %d instructions (map_page first at +%d, exec_pages_prepared at +%d)",
				c.name, run.steps, run.labelSteps["map_page"]-run.start, run.labelSteps["exec_pages_prepared"]-run.start)
		})
	}

	t.Run("frame shortage after the first page", func(t *testing.T) {
		// The caller's single old page is the only user frame not in use.
		old := userPage{0, f(3)}
		var reserved []uint32
		for i := uint32(0); i < execUserFrames; i++ {
			if f(i) != old.frame {
				reserved = append(reserved, f(i))
			}
		}
		x.build(t, execScene{pages: []userPage{old}, reserved: reserved})
		prepareFullImage(t, x.m, execValidID, 5000)
		run := x.trap(t, execTrapOptions{imageID: execValidID, guard: true, stops: execStops()})
		x.assertFail(t, run, execFrameWant{imageID: execValidID, length: 5000, needed: 2, prepared: 1,
			stage: execStageAllocation, reason: uint32(ReasonNoFrames)}, execTable(execCallerPID))
		x.assertTable(t, map[uint32]uint32{0: old.frame})
		x.assertBitmap(t, append(reserved, old.frame)...)
		x.assertZeroPages(t, 0)
		x.assertHeaderKept(t, run)
		x.assertStartedEvent(t, execValidID, 1)
		assertPublishBeforeDestruction(t, run)
		assertUserStoresUnderCaller(t, run)
		assertNoWindowPayloadLoad(t, run)
		x.assertHeld(t, "exec_fail")
		t.Logf("shortage: exec_fail in %d instructions", run.steps)
	})
}
