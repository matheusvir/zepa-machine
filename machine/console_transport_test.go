package machine

import (
	"bytes"
	"testing"
)

// F1-05 subtask 5: the host accessors and the kernel ring helpers on the same
// console frame. The other console tests check each side against the test's
// own ring rule; these check that the two sides agree with each other. The
// name keeps them under the issue's evidence filter, -run TestConsoleTransport.
func TestConsoleTransportHostKernel(t *testing.T) {
	r := newFullTierRun(t)
	m := r.m
	popAllowed := func(p uint32) bool {
		return p == conFrame+CON_IN_TAIL || inRange(conBufPhys, conBufPhys+conRingBytes)(p)
	}
	pushAllowed := func(p uint32) bool {
		return p == conFrame+CON_OUT_HEAD || inRange(conOutBuf, conOutBuf+conRingBytes)(p)
	}
	kernel := func(t *testing.T, label string, addr, count uint32, allowed func(uint32) bool) uint32 {
		t.Helper()
		return callConsole(t, r, label, addr, count, allowed).result
	}

	t.Run("host lines and EOF reach the kernel in order across the wrap", func(t *testing.T) {
		setConWord(m, CON_IN_HEAD, 0x3FC) // empty ring, next byte at index 0x3FC
		setConWord(m, CON_IN_TAIL, 0x3FC)
		setConWord(m, CON_IN_FLAGS, 0)
		for _, line := range []string{"one\n", "two\n"} {
			if n, err := m.EnqueueConsoleBytes([]byte(line)); n != len(line) || err != nil {
				t.Fatalf("enqueue %q = %d, %v", line, n, err)
			}
		}
		m.SetConsoleEOF()

		// Pending bytes come out before EOF is the only thing left.
		for _, want := range []string{"one\n", "two\n"} {
			if got := kernel(t, "con_in_flags", 0, 0, nil); got&ConsoleInEOF == 0 {
				t.Fatalf("flags = %#x before %q, want EOF already set", got, want)
			}
			n := kernel(t, "con_in_pop", conBufVirt, 64, popAllowed)
			if got := m.memory[conBufPhys : conBufPhys+n]; string(got) != want {
				t.Fatalf("kernel read %q, want %q", got, want)
			}
		}
		if got := kernel(t, "con_in_pending", 0, 0, nil); got != 0 {
			t.Fatalf("pending = %d after both lines, want 0", got)
		}
		if got := conWord(m, CON_IN_TAIL); got != 0x3FC+8 {
			t.Fatalf("CON_IN_TAIL = %#x, want %#x past the wrap", got, 0x3FC+8)
		}

		// The next enqueue clears EOF for the kernel too.
		if _, err := m.EnqueueConsoleBytes([]byte("x\n")); err != nil {
			t.Fatal(err)
		}
		if got := kernel(t, "con_in_flags", 0, 0, nil); got&ConsoleInEOF != 0 || got&ConsoleInData == 0 {
			t.Fatalf("flags = %#x after a new enqueue, want DATA without EOF", got)
		}
		if got := kernel(t, "con_in_pending", 0, 0, nil); got != 2 {
			t.Fatalf("pending = %d, want 2", got)
		}
	})

	t.Run("a ring the kernel filled is refused by the host until it drains", func(t *testing.T) {
		setConWord(m, CON_IN_HEAD, 0)
		setConWord(m, CON_IN_TAIL, 0)
		full := bytes.Repeat([]byte("z"), int(conRingBytes))
		if n, err := m.EnqueueConsoleBytes(full); n != len(full) || err != nil {
			t.Fatalf("enqueue full ring = %d, %v", n, err)
		}
		if n, err := m.EnqueueConsoleBytes([]byte("\n")); n != 0 || err != ErrConsoleInputFull {
			t.Fatalf("enqueue on full ring = %d, %v; want 0, ErrConsoleInputFull", n, err)
		}
		if got := kernel(t, "con_in_pop", conBufVirt, 1, popAllowed); got != 1 {
			t.Fatalf("kernel pop = %d, want 1", got)
		}
		if n, err := m.EnqueueConsoleBytes([]byte("\n")); n != 1 || err != nil {
			t.Fatalf("enqueue after one byte freed = %d, %v", n, err)
		}
	})

	t.Run("kernel output drains on the host in order across the wrap", func(t *testing.T) {
		setConWord(m, CON_OUT_HEAD, 0xFFFFFFFE) // index 0x3FE and counter wrap together
		setConWord(m, CON_OUT_TAIL, 0xFFFFFFFE)
		var want []byte
		for _, chunk := range []string{"hello ", "world\n"} {
			copy(m.memory[conBufPhys:], chunk)
			if got := kernel(t, "con_out_push", conBufVirt, uint32(len(chunk)), pushAllowed); got != uint32(len(chunk)) {
				t.Fatalf("push %q = %#x", chunk, got)
			}
			want = append(want, chunk...)
		}
		got := m.DrainConsoleOutput()
		if !bytes.Equal(got, want) {
			t.Fatalf("drained %q, want %q", got, want)
		}
		if free := kernel(t, "con_out_free", 0, 0, nil); free != conRingBytes {
			t.Fatalf("kernel sees %d free after drain, want %d", free, conRingBytes)
		}
		if m.DrainConsoleOutput() != nil {
			t.Fatal("second drain returned bytes")
		}
	})
}
