package machine

import (
	"bytes"
	"testing"
)

// F1-05 subtask 4: the console-wait PCB bit, its set path (con_block_reader)
// and the wake in console_int, through the real kernel instructions on the
// compact fixture. The name keeps these tests under the issue's evidence
// filter, go test ./machine -run TestConsoleTransport.

// PCB flag bytes (offset 72): bit 0 is_mapped, bit 1 is_zombie, bit 2
// is_waiting, bits 3-4 scheduler_state (0 running, 1 ready, 2 blocked), bit 5
// console_wait.
const (
	pcbRunning       byte = 0x01 // mapped, running
	pcbReady         byte = 0x09 // mapped, ready
	pcbWaitBlocked   byte = 0x15 // mapped, is_waiting, blocked: owned by wait
	pcbConsoleReader byte = 0x31 // mapped, blocked, console_wait
	pcbConsoleZombie byte = 0x33 // a killed reader: zombie, console_wait left set
	pcbStaleUnmapped byte = 0x30 // a freed slot with stale bits

	consoleReaderSteps = 40_000 // console_int scans at most 1024 bytes
)

func (f *kernelFixture) pcbFlags(pid uint32) byte {
	return f.m.memory[f.phys(pcbAddr(pid)+PCBFlagsOffset)]
}

func (f *kernelFixture) setPCBFlags(pid uint32, flags byte) {
	f.m.memory[f.phys(pcbAddr(pid)+PCBFlagsOffset)] = flags
}

// setConsoleInput makes data pending in the relocated input ring starting at
// counter tail, then sets CON_IN_FLAGS.
func (f *kernelFixture) setConsoleInput(tail uint32, data []byte, flags uint32) {
	frame := uint32(ConsoleFramePhys)
	for i, b := range data {
		f.m.memory[f.phys(frame+CON_IN_BUF+(tail+uint32(i))&ConsoleRingIndexMask)] = b
	}
	f.put(frame+CON_IN_TAIL, tail)
	f.put(frame+CON_IN_HEAD, tail+uint32(len(data)))
	f.put(frame+CON_IN_FLAGS, flags)
}

func (f *kernelFixture) consoleFrame() []byte {
	start := f.phys(uint32(ConsoleFramePhys))
	return append([]byte(nil), f.m.memory[start:start+ConsoleFrameSize]...)
}

// newReaderFixture maps the console frame and the header page of every PCB the
// wake loop reads, and sets MAX_PROCESSES = pids.
func newReaderFixture(t *testing.T, pids uint32) *kernelFixture {
	t.Helper()
	f := newKernelFixture(t)
	f.mapKernel(uint32(ConsoleFramePhys))
	for pid := uint32(0); pid < pids; pid++ {
		f.mapKernel(pcbAddr(pid))
	}
	f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), pids)
	return f
}

func TestConsoleTransportReaderWake(t *testing.T) {
	t.Run("block sets console_wait, rewinds the PC and schedules away", func(t *testing.T) {
		f := newReaderFixture(t, 2)
		f.setPCBFlags(0, pcbRunning)
		f.setPCBFlags(1, pcbWaitBlocked)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
		f.put(pcbAddr(0)+PCBProgramCounterOffset, 0x1004) // after the SYSCALL at 0x1000

		f.run("con_block_reader", "schedule", controlScheduleSteps)
		if got := f.pcbFlags(0); got != pcbConsoleReader {
			t.Fatalf("reader flags = %#x, want %#x", got, pcbConsoleReader)
		}
		if got := f.get(pcbAddr(0) + PCBProgramCounterOffset); got != 0x1000 {
			t.Fatalf("saved PC = %#x, want the SYSCALL at 0x1000", got)
		}
		if got := f.pcbFlags(1); got != pcbWaitBlocked {
			t.Fatalf("wait-blocked PCB flags = %#x, want %#x untouched", got, pcbWaitBlocked)
		}

		// Nothing else is ready: schedule must not pick the blocked reader.
		f.run("schedule", "loop", controlScheduleSteps)
		if got := f.get(uint32(GlobalAddress(GlobalRunningPIDOffset))); got != 0xFFFFFFFF {
			t.Fatalf("running_pid = %#x, want -1 (idle)", got)
		}
		if got := f.pcbFlags(0); got != pcbConsoleReader {
			t.Fatalf("schedule changed the reader to %#x", got)
		}
	})

	t.Run("block keeps an is_waiting bit it did not set", func(t *testing.T) {
		// Not a state the kernel reaches today; the set path still must not
		// clear the bit wait owns.
		f := newReaderFixture(t, 1)
		f.setPCBFlags(0, pcbRunning|0x04)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
		f.put(pcbAddr(0)+PCBProgramCounterOffset, 0x2004)
		f.run("con_block_reader", "schedule", controlScheduleSteps)
		if got := f.pcbFlags(0); got != pcbConsoleReader|0x04 {
			t.Fatalf("flags = %#x, want %#x", got, pcbConsoleReader|0x04)
		}
	})

	// PIDs 1-4 are readers; the rest must never be written.
	others := map[uint32]byte{
		0: pcbWaitBlocked,
		5: pcbReady,
		6: pcbConsoleZombie,
		7: pcbStaleUnmapped,
	}
	readers := []uint32{1, 2, 3, 4}
	lines := func(n int) []byte { return bytes.Repeat([]byte("a\n"), n) }

	for _, c := range []struct {
		name  string
		tail  uint32
		input []byte
		flags uint32
		woken int
	}{
		{"empty ring wakes nobody", 0, nil, ConsoleInData, 0},
		{"EOF on an empty ring wakes one", 0, nil, ConsoleInData | ConsoleInEOF, 1},
		{"one line wakes one", 0, []byte("hi\n"), ConsoleInData, 1},
		{"an empty line is a line", 0, []byte("\n"), ConsoleInData, 1},
		{"two lines wake two", 0, []byte("a\nb\n"), ConsoleInData, 2},
		{"a partial line wakes one", 0, []byte("abc"), ConsoleInData, 1},
		{"line, partial line and EOF wake three", 0, []byte("x\nyz"), ConsoleInData | ConsoleInEOF, 3},
		{"lines across the 0x3FF -> 0 index wrap", 0x3FE, []byte("a\nb\n"), ConsoleInData, 2},
		{"lines across the 32-bit counter wrap", 0xFFFFFFFE, []byte("a\nb\n"), ConsoleInData, 2},
		{"more lines than readers wakes every reader", 0, lines(6), ConsoleInData, 4},
		{"a full ring wakes every reader", 7, lines(int(ConsoleRingBytes) / 2), ConsoleInData, 4},
	} {
		t.Run("wake: "+c.name, func(t *testing.T) {
			f := newReaderFixture(t, 8)
			for pid, flags := range others {
				f.setPCBFlags(pid, flags)
			}
			for _, pid := range readers {
				f.setPCBFlags(pid, pcbConsoleReader)
			}
			f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0xFFFFFFFF)
			f.setConsoleInput(c.tail, c.input, c.flags)
			frame := f.consoleFrame()

			f.enterException(consoleInt, "console_int", controlExceptionSteps)
			f.run("console_int", "schedule", consoleReaderSteps)

			for i, pid := range readers {
				want := pcbConsoleReader
				if i < c.woken {
					want = pcbReady // PID order
				}
				if got := f.pcbFlags(pid); got != want {
					t.Errorf("reader PID %d flags = %#x, want %#x", pid, got, want)
				}
			}
			for pid, want := range others {
				if got := f.pcbFlags(pid); got != want {
					t.Errorf("PID %d flags = %#x, want %#x untouched", pid, got, want)
				}
			}
			if !bytes.Equal(f.consoleFrame(), frame) {
				t.Error("console_int wrote the console frame; only read consumes input")
			}
		})
	}

	t.Run("wake: counters claiming more than 1024 pending wake nobody", func(t *testing.T) {
		f := newReaderFixture(t, 2)
		f.setPCBFlags(1, pcbConsoleReader)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0xFFFFFFFF)
		frame := uint32(ConsoleFramePhys)
		f.put(frame+CON_IN_TAIL, 10)
		f.put(frame+CON_IN_HEAD, 9) // tail past head
		f.put(frame+CON_IN_FLAGS, ConsoleInData|ConsoleInEOF)

		f.enterException(consoleInt, "console_int", controlExceptionSteps)
		f.run("console_int", "schedule", controlScheduleSteps)
		if got := f.pcbFlags(1); got != pcbConsoleReader {
			t.Fatalf("reader flags = %#x, want %#x", got, pcbConsoleReader)
		}
	})

	t.Run("wake: a running process is not touched", func(t *testing.T) {
		f := newReaderFixture(t, 2)
		f.identityPCBPages(0) // exception_supervisor saves PID 0's context
		f.setPCBFlags(0, pcbRunning)
		f.setPCBFlags(1, pcbConsoleReader)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
		f.setConsoleInput(0, []byte("a\nb\n"), ConsoleInData)

		f.enterException(consoleInt, "console_int", controlExceptionSteps)
		f.run("console_int", "schedule", consoleReaderSteps)
		if got := f.pcbFlags(0); got != pcbRunning {
			t.Fatalf("running PCB flags = %#x, want %#x", got, pcbRunning)
		}
		if got := f.pcbFlags(1); got != pcbReady {
			t.Fatalf("reader flags = %#x, want %#x", got, pcbReady)
		}
	})

	t.Run("a woken reader restarts read at its SYSCALL", func(t *testing.T) {
		f := newKernelFixture(t)
		f.identityPCBPages(0, 1)
		f.mapKernel(uint32(ConsoleFramePhys))
		f.put(uint32(GlobalAddress(GlobalMaxProcessesOffset)), 2)
		f.setPCBFlags(1, pcbRunning)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 1)
		pcb := pcbAddr(1)
		f.put(pcb+PCBProgramCounterOffset, 0x1004)
		f.put(pcb+PCBStatusRegisterOffset, 56) // user mode, interrupts and MMU on
		f.put(pcb+PCBW9Offset, 6)              // read

		f.run("con_block_reader", "schedule", controlScheduleSteps)
		f.run("schedule", "loop", controlScheduleSteps)

		f.setConsoleInput(0, []byte("ok\n"), ConsoleInData)
		f.enterException(consoleInt, "console_int", controlExceptionSteps)
		f.run("console_int", "schedule", consoleReaderSteps)
		f.runToMRET("schedule", controlScheduleSteps)

		if got := f.get(uint32(GlobalAddress(GlobalRunningPIDOffset))); got != 1 {
			t.Fatalf("running_pid = %d, want the woken reader 1", got)
		}
		if got := f.m.registers[pc]; got != 0x1000 {
			t.Fatalf("PC = %#x, want the SYSCALL at 0x1000", got)
		}
		if got := f.pcbFlags(1); got != pcbRunning {
			t.Fatalf("reader flags = %#x, want running %#x", got, pcbRunning)
		}
		if f.m.isKernelMode() {
			t.Fatal("woken reader resumed in kernel mode")
		}
	})
}
