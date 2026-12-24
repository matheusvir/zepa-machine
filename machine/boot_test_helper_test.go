package machine

import "testing"

// bootForTest starts the CPU owner in debug mode. Boot never returns, so the
// cleanup parks the stopped owner and swaps the 1 GiB backing for an empty
// slice once the test ends, letting the backing be collected before later
// tests allocate their own. With interrupts disabled, a stray control wakeup
// is not a safe point, so no pending request touches the empty backing.
// Tests must not step the machine after they return.
//
// This is a test-side workaround. The real fix is a stop path in Boot, like
// Linux kthread_should_stop()/kthread_stop(): the owner loop checks a stop
// request and returns, so tests and the runner can shut the CPU down.
func bootForTest(t *testing.T, m *Machine) {
	t.Helper()
	go m.Boot()
	t.Cleanup(func() {
		m.mu.Lock()
		m.registers[sr] = 0
		m.memory = []byte{}
		m.mu.Unlock()
	})
}
