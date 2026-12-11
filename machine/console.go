package machine

import (
	"encoding/binary"
	"errors"
)

// Host side of the console rings (INT-06 #48 §3.2-3.3). The TUI produces the
// input ring and consumes the output ring; the kernel does the opposite.
// Every public accessor takes m.mu exactly once and delegates to a ...Locked
// helper. A public accessor never calls another public accessor: m.mu is not
// reentrant, so the nested Lock would deadlock the caller.

// CON_IN_FLAGS bits. The word is TUI-owned; the kernel only reads it.
const (
	ConsoleInEOF      uint32 = 1 << 0
	ConsoleInData     uint32 = 1 << 1
	ConsoleInAttached uint32 = 1 << 2
)

var (
	// ErrConsoleUnavailable reports a machine whose memory does not reach the
	// end of the console frame.
	ErrConsoleUnavailable = errors.New("machine: console frame is outside machine memory")
	// ErrConsoleInputTooLarge reports bytes that cannot fit even an empty
	// input ring.
	ErrConsoleInputTooLarge = errors.New("machine: console input exceeds the ring capacity")
	// ErrConsoleInputFull reports that the input ring has no room for all of
	// the bytes. Nothing was enqueued; the caller may retry after the guest
	// reads.
	ErrConsoleInputFull = errors.New("machine: console input buffer full")
)

// EnqueueConsoleBytes appends data to the input ring as one unit: either all
// bytes are published or none are. On success it sets DATA, clears EOF,
// raises the console wake and returns len(data). An empty data changes nothing
// and returns 0.
func (m *Machine) EnqueueConsoleBytes(data []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enqueueConsoleBytesLocked(data)
}

// SetConsoleEOF sets CON_IN_FLAGS.EOF. Bytes already in the ring stay pending
// and are read before EOF is observed; the next successful enqueue clears it.
<<<<<<< HEAD
// A second call while EOF is already set is a no-op, so a caller that cannot
// tell whether it has closed the stream yet cannot make the reader observe EOF
// twice. It raises the console wake so a blocked reader can observe EOF.
=======
<<<<<<< HEAD
// It raises the console wake so a blocked reader can observe EOF.
>>>>>>> origin/feat/f1-05-console-wake-57
// It does nothing when the frame is outside machine memory.
=======
// A second call while EOF is already set is a no-op, so a caller that cannot
// tell whether it has closed the stream yet cannot make the reader observe EOF
// twice. It does nothing when the frame is outside machine memory.
>>>>>>> origin/feat/f1-05-console-accessors-57
func (m *Machine) SetConsoleEOF() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setConsoleEOFLocked()
}

// DrainConsoleOutput removes every pending byte from the output ring and
// returns a copy in ring order. It returns nil when the ring is empty, when
// the frame is outside memory, or when the counters are too far apart to be
// trusted; in that last case it resyncs the ring to empty instead of leaving
// the console wedged (see drainConsoleOutputLocked).
func (m *Machine) DrainConsoleOutput() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drainConsoleOutputLocked()
}

func (m *Machine) enqueueConsoleBytesLocked(data []byte) (int, error) {
	if !m.consoleFrameMappedLocked() {
		return 0, ErrConsoleUnavailable
	}
	if uint64(len(data)) > uint64(ConsoleRingBytes) {
		return 0, ErrConsoleInputTooLarge
	}
	if len(data) == 0 {
		return 0, nil
	}

	head := m.consoleWordLocked(CON_IN_HEAD)
	tail := m.consoleWordLocked(CON_IN_TAIL)
	used := head - tail
	// A tail past head (used > capacity) can only come from a bug; treating it
	// as full keeps the host from overwriting bytes the kernel has not read.
	if used > ConsoleRingBytes || ConsoleRingBytes-used < uint32(len(data)) {
		return 0, ErrConsoleInputFull
	}

	m.copyToConsoleRingLocked(CON_IN_BUF, head, data)
	// Publish the bytes before the counter, then the flags.
	m.setConsoleWordLocked(CON_IN_HEAD, head+uint32(len(data)))
	flags := m.consoleWordLocked(CON_IN_FLAGS)
	m.setConsoleWordLocked(CON_IN_FLAGS, (flags|ConsoleInData)&^ConsoleInEOF)
	m.wakeConsoleLocked()
	return len(data), nil
}

func (m *Machine) setConsoleEOFLocked() {
	if !m.consoleFrameMappedLocked() {
		return
	}
	flags := m.consoleWordLocked(CON_IN_FLAGS)
	// Idempotent on purpose: the guest counts each EOF edge it observes, so a
	// repeated close must not re-publish the bit and wake an extra reader.
	if flags&ConsoleInEOF != 0 {
		return
	}
	m.setConsoleWordLocked(CON_IN_FLAGS, flags|ConsoleInEOF)
	m.wakeConsoleLocked()
}

// wakeConsoleLocked marks a console wake for serviceControlLocked and wakes a
// stopped CPU owner. Wakes coalesce: the handler re-reads the ring, so one
// pending wake covers any number of updates.
func (m *Machine) wakeConsoleLocked() {
	m.consoleFlag = true
	select {
	case m.controlWake <- struct{}{}:
	default:
	}
}

func (m *Machine) drainConsoleOutputLocked() []byte {
	if !m.consoleFrameMappedLocked() {
		return nil
	}

	head := m.consoleWordLocked(CON_OUT_HEAD)
	tail := m.consoleWordLocked(CON_OUT_TAIL)
	pending := head - tail
	if pending == 0 {
		return nil
	}
	// Policy: more than one ring of pending bytes cannot come from a healthy
	// producer, and with no OVERFLOW bit on this frame there is nothing to
	// report it to. Rather than stay wedged (every push refused, every drain
	// empty), the drain treats the frame as corrupt, resyncs tail to head so
	// the ring reads empty, and lets the guest push again. The bytes in that
	// span are unusable: no slot can be attributed to them without a valid
	// tail, so they are dropped rather than returned out of order.
	if pending > ConsoleRingBytes {
		m.setConsoleWordLocked(CON_OUT_TAIL, head)
		return nil
	}

	out := make([]byte, pending)
	for i := uint32(0); i < pending; i++ {
		out[i] = m.memory[consoleRingAddress(CON_OUT_BUF, tail+i)]
	}
	// The bytes are copied before the tail releases their slots.
	m.setConsoleWordLocked(CON_OUT_TAIL, head)
	return out
}

func (m *Machine) copyToConsoleRingLocked(buf uint32, counter uint32, data []byte) {
	for i, b := range data {
		m.memory[consoleRingAddress(buf, counter+uint32(i))] = b
	}
}

func (m *Machine) consoleFrameMappedLocked() bool {
	return uint64(len(m.memory)) >= uint64(ConsoleFrameEnd)
}

func (m *Machine) consoleWordLocked(offset uint32) uint32 {
	addr := uint32(ConsoleFramePhys) + offset
	return binary.LittleEndian.Uint32(m.memory[addr : addr+4])
}

func (m *Machine) setConsoleWordLocked(offset uint32, value uint32) {
	addr := uint32(ConsoleFramePhys) + offset
	binary.LittleEndian.PutUint32(m.memory[addr:addr+4], value)
}

// consoleRingAddress maps a monotonic ring counter to its physical byte.
func consoleRingAddress(buf uint32, counter uint32) uint32 {
	return uint32(ConsoleFramePhys) + buf + counter&ConsoleRingIndexMask
}
