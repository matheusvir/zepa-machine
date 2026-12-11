package machine

import (
	"bytes"
	"encoding/binary"
	"errors"
	"sync"
	"testing"
	"time"
)

func newConsoleMachine(t *testing.T) *Machine {
	t.Helper()
	return NewMachine(int(ConsoleFrameEnd), false)
}

func consoleWord(m *Machine, offset uint32) uint32 {
	addr := uint32(ConsoleFramePhys) + offset
	return binary.LittleEndian.Uint32(m.memory[addr : addr+4])
}

func setConsoleWord(m *Machine, offset, value uint32) {
	addr := uint32(ConsoleFramePhys) + offset
	binary.LittleEndian.PutUint32(m.memory[addr:addr+4], value)
}

// ringByteAddress is the test's own index rule (#48 §3.2), kept apart from
// consoleRingAddress so a wrong mask in the code under test cannot hide.
func ringByteAddress(buf, counter uint32) uint32 {
	return uint32(ConsoleFramePhys) + buf + counter%1024
}

func consoleRing(m *Machine, buf uint32) []byte {
	start := uint32(ConsoleFramePhys) + buf
	return append([]byte(nil), m.memory[start:start+ConsoleRingBytes]...)
}

// fillConsoleOutput plays the kernel: it writes data at CON_OUT_HEAD and then
// advances the head, as con_out_push does.
func fillConsoleOutput(m *Machine, data []byte) {
	head := consoleWord(m, CON_OUT_HEAD)
	for i, b := range data {
		m.memory[ringByteAddress(CON_OUT_BUF, head+uint32(i))] = b
	}
	setConsoleWord(m, CON_OUT_HEAD, head+uint32(len(data)))
}

// popConsoleInput plays the kernel: it copies n bytes from CON_IN_TAIL and
// then advances the tail, as con_in_pop does.
func popConsoleInput(m *Machine, n uint32) []byte {
	tail := consoleWord(m, CON_IN_TAIL)
	out := make([]byte, n)
	for i := range out {
		out[i] = m.memory[ringByteAddress(CON_IN_BUF, tail+uint32(i))]
	}
	setConsoleWord(m, CON_IN_TAIL, tail+n)
	return out
}

func patternBytes(n int, seed byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = seed + byte(i*7)
	}
	return out
}

func mustEnqueue(t *testing.T, m *Machine, data []byte) {
	t.Helper()
	n, err := m.EnqueueConsoleBytes(data)
	if err != nil || n != len(data) {
		t.Fatalf("EnqueueConsoleBytes(%d bytes) = %d, %v; want %d, nil", len(data), n, err, len(data))
	}
}

// expectEnqueueRefused checks that a refused enqueue returns want and leaves
// the counters, flags and ring bytes unchanged.
func expectEnqueueRefused(t *testing.T, m *Machine, data []byte, want error) {
	t.Helper()
	head, tail, flags := consoleWord(m, CON_IN_HEAD), consoleWord(m, CON_IN_TAIL), consoleWord(m, CON_IN_FLAGS)
	ring := consoleRing(m, CON_IN_BUF)

	n, err := m.EnqueueConsoleBytes(data)
	if n != 0 || !errors.Is(err, want) {
		t.Fatalf("EnqueueConsoleBytes(%d bytes) = %d, %v; want 0, %v", len(data), n, err, want)
	}
	if got := consoleWord(m, CON_IN_HEAD); got != head {
		t.Fatalf("CON_IN_HEAD = %#x after refusal, want %#x", got, head)
	}
	if got := consoleWord(m, CON_IN_TAIL); got != tail {
		t.Fatalf("CON_IN_TAIL = %#x after refusal, want %#x", got, tail)
	}
	if got := consoleWord(m, CON_IN_FLAGS); got != flags {
		t.Fatalf("CON_IN_FLAGS = %#x after refusal, want %#x", got, flags)
	}
	if !bytes.Equal(consoleRing(m, CON_IN_BUF), ring) {
		t.Fatal("refused enqueue changed CON_IN_BUF")
	}
}

func finishesWithin(t *testing.T, name string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not return: possible deadlock", name)
	}
}

func TestConsoleTransport(t *testing.T) {
	t.Run("enqueue publishes bytes, head and flags", func(t *testing.T) {
		m := newConsoleMachine(t)
		line := []byte("ls -l\n")
		mustEnqueue(t, m, line)

		if got := consoleWord(m, CON_IN_HEAD); got != uint32(len(line)) {
			t.Fatalf("CON_IN_HEAD = %d, want %d", got, len(line))
		}
		if got := consoleWord(m, CON_IN_TAIL); got != 0 {
			t.Fatalf("CON_IN_TAIL = %d, want 0", got)
		}
		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInData {
			t.Fatalf("CON_IN_FLAGS = %#x, want DATA only", got)
		}
		if got := popConsoleInput(m, uint32(len(line))); !bytes.Equal(got, line) {
			t.Fatalf("ring holds %q, want %q", got, line)
		}
	})

	t.Run("empty enqueue changes nothing", func(t *testing.T) {
		m := newConsoleMachine(t)
		m.SetConsoleEOF()
		n, err := m.EnqueueConsoleBytes(nil)
		if n != 0 || err != nil {
			t.Fatalf("EnqueueConsoleBytes(nil) = %d, %v; want 0, nil", n, err)
		}
		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInEOF {
			t.Fatalf("CON_IN_FLAGS = %#x, want EOF still set", got)
		}
		if got := consoleWord(m, CON_IN_HEAD); got != 0 {
			t.Fatalf("CON_IN_HEAD = %d, want 0", got)
		}
	})

	t.Run("enqueue fills an empty ring exactly", func(t *testing.T) {
		m := newConsoleMachine(t)
		line := append(bytes.Repeat([]byte{'a'}, int(ConsoleRingBytes)-1), '\n')
		mustEnqueue(t, m, line)
		if got := consoleWord(m, CON_IN_HEAD) - consoleWord(m, CON_IN_TAIL); got != ConsoleRingBytes {
			t.Fatalf("pending = %d, want %d", got, ConsoleRingBytes)
		}
	})

	t.Run("full ring refuses one more byte", func(t *testing.T) {
		m := newConsoleMachine(t)
		mustEnqueue(t, m, patternBytes(int(ConsoleRingBytes), 1))
		expectEnqueueRefused(t, m, []byte{'\n'}, ErrConsoleInputFull)
	})

	t.Run("line one byte too long for free space is refused whole", func(t *testing.T) {
		m := newConsoleMachine(t)
		mustEnqueue(t, m, patternBytes(1000, 1))
		expectEnqueueRefused(t, m, patternBytes(25, 9), ErrConsoleInputFull)

		// Once the kernel consumes enough, the same line fits.
		popConsoleInput(m, 1)
		mustEnqueue(t, m, patternBytes(25, 9))
	})

	t.Run("input larger than the ring is refused", func(t *testing.T) {
		m := newConsoleMachine(t)
		expectEnqueueRefused(t, m, make([]byte, ConsoleRingBytes+1), ErrConsoleInputTooLarge)
	})

	t.Run("tail past head is treated as full", func(t *testing.T) {
		m := newConsoleMachine(t)
		setConsoleWord(m, CON_IN_HEAD, 10)
		setConsoleWord(m, CON_IN_TAIL, 11)
		expectEnqueueRefused(t, m, []byte{'\n'}, ErrConsoleInputFull)
	})

	t.Run("enqueue wraps the index from 0x3FF to 0", func(t *testing.T) {
		m := newConsoleMachine(t)
		setConsoleWord(m, CON_IN_HEAD, 0x3FE)
		setConsoleWord(m, CON_IN_TAIL, 0x3FE)
		line := []byte("abcd\n")
		mustEnqueue(t, m, line)

		base := uint32(ConsoleFramePhys) + CON_IN_BUF
		if got := m.memory[base+0x3FE : base+0x400]; !bytes.Equal(got, line[:2]) {
			t.Fatalf("bytes at 0x3FE..0x3FF = %q, want %q", got, line[:2])
		}
		if got := m.memory[base : base+3]; !bytes.Equal(got, line[2:]) {
			t.Fatalf("bytes at 0x000..0x002 = %q, want %q", got, line[2:])
		}
		if got := consoleWord(m, CON_IN_HEAD); got != 0x3FE+uint32(len(line)) {
			t.Fatalf("CON_IN_HEAD = %#x, want %#x", got, 0x3FE+len(line))
		}
		if got := popConsoleInput(m, uint32(len(line))); !bytes.Equal(got, line) {
			t.Fatalf("kernel reads %q, want %q", got, line)
		}
	})

	t.Run("enqueue wraps the 32-bit counter", func(t *testing.T) {
		m := newConsoleMachine(t)
		start := uint32(0xFFFFFFFE)
		setConsoleWord(m, CON_IN_HEAD, start)
		setConsoleWord(m, CON_IN_TAIL, start)
		line := []byte("xyz\n")
		mustEnqueue(t, m, line)
		if got := consoleWord(m, CON_IN_HEAD); got != 2 {
			t.Fatalf("CON_IN_HEAD = %#x, want 2", got)
		}
		if got := popConsoleInput(m, uint32(len(line))); !bytes.Equal(got, line) {
			t.Fatalf("kernel reads %q, want %q", got, line)
		}

		// A full ring across the counter wrap still refuses.
		head := uint32(0x200)
		setConsoleWord(m, CON_IN_HEAD, head)
		setConsoleWord(m, CON_IN_TAIL, head-ConsoleRingBytes) // 0xFFFFFE00
		expectEnqueueRefused(t, m, []byte{'\n'}, ErrConsoleInputFull)
	})

	t.Run("EOF is set after pending bytes and cleared by the next enqueue", func(t *testing.T) {
		m := newConsoleMachine(t)
		mustEnqueue(t, m, []byte("last\n"))
		m.SetConsoleEOF()

		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInData|ConsoleInEOF {
			t.Fatalf("CON_IN_FLAGS = %#x, want DATA|EOF", got)
		}
		if got := consoleWord(m, CON_IN_HEAD) - consoleWord(m, CON_IN_TAIL); got != 5 {
			t.Fatalf("pending = %d after EOF, want 5: EOF must not consume bytes", got)
		}
		if got := popConsoleInput(m, 5); !bytes.Equal(got, []byte("last\n")) {
			t.Fatalf("bytes before EOF = %q, want %q", got, "last\n")
		}

		mustEnqueue(t, m, []byte("\n"))
		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInData {
			t.Fatalf("CON_IN_FLAGS = %#x after enqueue, want EOF cleared", got)
		}
	})

	t.Run("refused enqueue keeps EOF", func(t *testing.T) {
		m := newConsoleMachine(t)
		mustEnqueue(t, m, patternBytes(int(ConsoleRingBytes), 3))
		m.SetConsoleEOF()
		expectEnqueueRefused(t, m, []byte{'\n'}, ErrConsoleInputFull)
		if consoleWord(m, CON_IN_FLAGS)&ConsoleInEOF == 0 {
			t.Fatal("refused enqueue cleared EOF")
		}
	})

	t.Run("flag updates preserve ATTACHED", func(t *testing.T) {
		m := newConsoleMachine(t)
		setConsoleWord(m, CON_IN_FLAGS, ConsoleInAttached)
		m.SetConsoleEOF()
		mustEnqueue(t, m, []byte("\n"))
		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInAttached|ConsoleInData {
			t.Fatalf("CON_IN_FLAGS = %#x, want ATTACHED|DATA", got)
		}
	})

	t.Run("repeated EOF is a no-op", func(t *testing.T) {
		m := newConsoleMachine(t)
		mustEnqueue(t, m, []byte("last\n"))
		m.SetConsoleEOF()
		m.SetConsoleEOF()

		// The bit is already published, so the guest sees one EOF edge and the
		// pending bytes are neither consumed nor re-published.
		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInData|ConsoleInEOF {
			t.Fatalf("CON_IN_FLAGS = %#x after two EOFs, want DATA|EOF", got)
		}
		if got := consoleWord(m, CON_IN_HEAD) - consoleWord(m, CON_IN_TAIL); got != 5 {
			t.Fatalf("pending = %d after two EOFs, want 5", got)
		}
		// A further enqueue still reopens the stream exactly once.
		mustEnqueue(t, m, []byte("\n"))
		if got := consoleWord(m, CON_IN_FLAGS); got != ConsoleInData {
			t.Fatalf("CON_IN_FLAGS = %#x after enqueue, want DATA", got)
		}
	})

	t.Run("drain of an empty ring returns nil", func(t *testing.T) {
		m := newConsoleMachine(t)
		if got := m.DrainConsoleOutput(); got != nil {
			t.Fatalf("DrainConsoleOutput() = %q, want nil", got)
		}
		if got := consoleWord(m, CON_OUT_TAIL); got != 0 {
			t.Fatalf("CON_OUT_TAIL = %d, want 0", got)
		}
	})

	t.Run("drain returns bytes in order and advances the tail", func(t *testing.T) {
		m := newConsoleMachine(t)
		fillConsoleOutput(m, []byte("hello\n"))
		fillConsoleOutput(m, []byte("world\n"))

		if got := m.DrainConsoleOutput(); !bytes.Equal(got, []byte("hello\nworld\n")) {
			t.Fatalf("DrainConsoleOutput() = %q, want %q", got, "hello\nworld\n")
		}
		if head, tail := consoleWord(m, CON_OUT_HEAD), consoleWord(m, CON_OUT_TAIL); tail != head {
			t.Fatalf("CON_OUT_TAIL = %d, want head %d", tail, head)
		}
		if got := m.DrainConsoleOutput(); got != nil {
			t.Fatalf("second drain = %q, want nil", got)
		}
	})

	t.Run("drain preserves order across the index wrap", func(t *testing.T) {
		m := newConsoleMachine(t)
		setConsoleWord(m, CON_OUT_HEAD, 0x3F0)
		setConsoleWord(m, CON_OUT_TAIL, 0x3F0)
		want := patternBytes(40, 5)
		fillConsoleOutput(m, want)

		if got := m.DrainConsoleOutput(); !bytes.Equal(got, want) {
			t.Fatalf("DrainConsoleOutput() = %v, want %v", got, want)
		}
		if got := consoleWord(m, CON_OUT_TAIL); got != 0x3F0+40 {
			t.Fatalf("CON_OUT_TAIL = %#x, want %#x", got, 0x3F0+40)
		}
	})

	t.Run("drain of a full ring across the counter wrap", func(t *testing.T) {
		m := newConsoleMachine(t)
		start := uint32(0xFFFFFF00)
		setConsoleWord(m, CON_OUT_HEAD, start)
		setConsoleWord(m, CON_OUT_TAIL, start)
		want := patternBytes(int(ConsoleRingBytes), 11)
		fillConsoleOutput(m, want)

		if got := m.DrainConsoleOutput(); !bytes.Equal(got, want) {
			t.Fatal("full-ring drain lost order across the counter wrap")
		}
		if got := consoleWord(m, CON_OUT_TAIL); got != start+ConsoleRingBytes {
			t.Fatalf("CON_OUT_TAIL = %#x, want %#x", got, start+ConsoleRingBytes)
		}
	})

	t.Run("drain returns a copy independent of machine memory", func(t *testing.T) {
		m := newConsoleMachine(t)
		fillConsoleOutput(m, []byte("abc"))
		got := m.DrainConsoleOutput()

		// The kernel reuses the slots; the drained bytes must not change.
		setConsoleWord(m, CON_OUT_TAIL, 0)
		setConsoleWord(m, CON_OUT_HEAD, 0)
		fillConsoleOutput(m, []byte("XYZ"))
		if !bytes.Equal(got, []byte("abc")) {
			t.Fatalf("drained bytes became %q, want %q", got, "abc")
		}

		// And writing to the returned slice must not touch the ring.
		got[0] = '!'
		base := uint32(ConsoleFramePhys) + CON_OUT_BUF
		if m.memory[base] != 'X' {
			t.Fatal("returned slice aliases CON_OUT_BUF")
		}
	})

	t.Run("drain resyncs a corrupt tail instead of wedging", func(t *testing.T) {
		m := newConsoleMachine(t)
		setConsoleWord(m, CON_OUT_HEAD, 5)
		setConsoleWord(m, CON_OUT_TAIL, 6)
		if got := m.DrainConsoleOutput(); got != nil {
			t.Fatalf("DrainConsoleOutput() = %v, want nil", got)
		}
		if got := consoleWord(m, CON_OUT_TAIL); got != 5 {
			t.Fatalf("CON_OUT_TAIL = %d, want resync to head 5", got)
		}
		// The recovered ring accepts new output again.
		fillConsoleOutput(m, []byte("ok\n"))
		if got := m.DrainConsoleOutput(); !bytes.Equal(got, []byte("ok\n")) {
			t.Fatalf("DrainConsoleOutput() = %q after resync, want %q", got, "ok\n")
		}
	})

	t.Run("drain also recovers when the tail lags more than one ring", func(t *testing.T) {
		m := newConsoleMachine(t)
		setConsoleWord(m, CON_OUT_HEAD, 10)
		var head uint32 = 10
		setConsoleWord(m, CON_OUT_TAIL, head-ConsoleRingBytes-1)
		if got := m.DrainConsoleOutput(); got != nil {
			t.Fatalf("DrainConsoleOutput() = %v, want nil", got)
		}
		if got := consoleWord(m, CON_OUT_TAIL); got != 10 {
			t.Fatalf("CON_OUT_TAIL = %d, want resync to head 10", got)
		}
		if got := m.DrainConsoleOutput(); got != nil {
			t.Fatalf("DrainConsoleOutput() = %v after resync, want nil", got)
		}
	})

	t.Run("frame outside memory is reported, not touched", func(t *testing.T) {
		m := NewMachine(int(ConsoleFrameEnd)-1, false)
		if n, err := m.EnqueueConsoleBytes([]byte("\n")); n != 0 || !errors.Is(err, ErrConsoleUnavailable) {
			t.Fatalf("EnqueueConsoleBytes = %d, %v; want 0, ErrConsoleUnavailable", n, err)
		}
		finishesWithin(t, "SetConsoleEOF", m.SetConsoleEOF)
		if got := m.DrainConsoleOutput(); got != nil {
			t.Fatalf("DrainConsoleOutput() = %v, want nil", got)
		}
	})

	t.Run("accessors take m.mu and release it", func(t *testing.T) {
		m := newConsoleMachine(t)

		// Each accessor returns, so none re-locks m.mu from inside.
		finishesWithin(t, "EnqueueConsoleBytes", func() { _, _ = m.EnqueueConsoleBytes([]byte("a\n")) })
		finishesWithin(t, "SetConsoleEOF", m.SetConsoleEOF)
		finishesWithin(t, "DrainConsoleOutput", func() { _ = m.DrainConsoleOutput() })

		// Each accessor waits while the CPU owner holds m.mu, then proceeds.
		accessors := map[string]func(){
			"EnqueueConsoleBytes": func() { _, _ = m.EnqueueConsoleBytes([]byte("b\n")) },
			"SetConsoleEOF":       m.SetConsoleEOF,
			"DrainConsoleOutput":  func() { _ = m.DrainConsoleOutput() },
		}
		for name, fn := range accessors {
			m.mu.Lock()
			done := make(chan struct{})
			go func() {
				fn()
				close(done)
			}()
			select {
			case <-done:
				m.mu.Unlock()
				t.Fatalf("%s ran while m.mu was held", name)
			case <-time.After(50 * time.Millisecond):
			}
			m.mu.Unlock()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s did not proceed after m.mu was released", name)
			}
		}
	})

	t.Run("wake cause is appended after the existing causes", func(t *testing.T) {
		causes := []uint32{clockInt, inputInt, killInt, syscallExc, faultExc, pageFaultExc, consoleInt}
		for want, got := range causes {
			if got != uint32(want) {
				t.Fatalf("cause %d = %d: existing numbers must not move", want, got)
			}
		}
		if got := exceptionName(consoleInt); got != "console" {
			t.Fatalf("exceptionName(consoleInt) = %q, want console", got)
		}
	})

	t.Run("wake is raised by enqueue and EOF, not by refusals", func(t *testing.T) {
		m := newConsoleMachine(t)
		expectWake := func(what string, want bool) {
			t.Helper()
			if m.consoleFlag != want || (len(m.controlWake) == 1) != want {
				t.Fatalf("%s: consoleFlag=%v wake tokens=%d, want %v", what, m.consoleFlag, len(m.controlWake), want)
			}
			m.consoleFlag = false
			if len(m.controlWake) == 1 {
				<-m.controlWake
			}
		}

		mustEnqueue(t, m, []byte("a\n"))
		expectWake("enqueue", true)
		m.SetConsoleEOF()
		expectWake("SetConsoleEOF", true)
		_, _ = m.EnqueueConsoleBytes(nil)
		expectWake("empty enqueue", false)
		mustEnqueue(t, m, patternBytes(int(ConsoleRingBytes)-2, 1))
		expectWake("filling enqueue", true)
		_, _ = m.EnqueueConsoleBytes([]byte{'\n'})
		expectWake("refused enqueue", false)

		small := NewMachine(int(ConsoleFrameEnd)-1, false)
		small.SetConsoleEOF()
		if small.consoleFlag {
			t.Fatal("SetConsoleEOF raised a wake without a console frame")
		}
	})

	t.Run("wake is delivered only at a safe point, after kill", func(t *testing.T) {
		m := newSafePointMachine(t, false, 0) // interrupts disabled
		mustEnqueue(t, m, []byte("x\n"))

		m.serviceControlLocked()
		if !m.consoleFlag || m.registers[ecr] != 0 || m.registers[pc] != 0 {
			t.Fatal("console wake delivered with interrupts disabled")
		}

		m.registers[sr] = srInterruptEnabled
		if err := m.RequestKill(4); err != nil {
			t.Fatalf("RequestKill: %v", err)
		}
		m.serviceControlLocked()
		if m.registers[ecr] != killInt || !m.consoleFlag {
			t.Fatal("kill must be delivered first and the console wake must stay pending")
		}

		m.serviceControlLocked() // inside the kill handler: not a safe point
		if !m.consoleFlag {
			t.Fatal("console wake delivered inside a handler")
		}

		m.mret(Instruction{})
		m.serviceControlLocked()
		if m.registers[ecr] != consoleInt || m.consoleFlag || m.registers[pc] != safePointHandlerAddr {
			t.Fatalf("ecr=%d flag=%v pc=%#x, want consoleInt delivered and cleared", m.registers[ecr], m.consoleFlag, m.registers[pc])
		}
	})

	t.Run("wake reaches a stopped CPU without consuming a step", func(t *testing.T) {
		m := newSafePointMachine(t, true, srInterruptEnabled)
		go m.Boot()

		mustEnqueue(t, m, []byte("y\n"))
		waitFor(t, "console wake at the stopped safe point", func() bool {
			return m.GetRegisters()[ecr] == consoleInt
		})
		if got := m.GetInstructionsExecuted(); got != 0 {
			t.Fatalf("instructions executed = %d, want 0", got)
		}
		step(t, m) // the handler's MRET; no stray DoneChan send was left
		if got := m.GetInstructionsExecuted(); got != 1 {
			t.Fatalf("instructions executed after step = %d, want 1", got)
		}
	})

	t.Run("concurrent producer and consumer keep every byte in order", func(t *testing.T) {
		m := newConsoleMachine(t)
		const lines = 200
		var wg sync.WaitGroup
		wg.Add(2)

		// TUI side: enqueue input lines with retry, drain output.
		go func() {
			defer wg.Done()
			for i := 0; i < lines; i++ {
				line := append(patternBytes(30, byte(i)), '\n')
				for {
					if _, err := m.EnqueueConsoleBytes(line); err == nil {
						break
					}
					time.Sleep(time.Microsecond)
				}
			}
		}()

		// Kernel side under m.mu, as Boot runs instructions.
		var received []byte
		go func() {
			defer wg.Done()
			for len(received) < lines*31 {
				m.mu.Lock()
				pending := consoleWord(m, CON_IN_HEAD) - consoleWord(m, CON_IN_TAIL)
				received = append(received, popConsoleInput(m, pending)...)
				m.mu.Unlock()
				time.Sleep(time.Microsecond)
			}
		}()
		wg.Wait()

		var want []byte
		for i := 0; i < lines; i++ {
			want = append(want, append(patternBytes(30, byte(i)), '\n')...)
		}
		if !bytes.Equal(received, want) {
			t.Fatal("bytes lost or reordered between EnqueueConsoleBytes and the kernel side")
		}
	})
}
