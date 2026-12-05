package machine

import (
	"fmt"
	"testing"
)

// TestSyscallDispatch covers the F1-02 dispatcher contract on the compact
// fixture: ids 0-4 keep their targets, ids 6/7 reach the named hooks, the saved
// W8 argument survives dispatch, the hooks return -1 through PCB W9, and an
// unsupported id keeps the invalid-syscall path.
func TestSyscallDispatch(t *testing.T) {
	const (
		savedW8 = 0x12345678
		savedW9 = 0xabcdef01
	)

	// Stop at the handler entry, before it executes. This proves which label
	// the dispatcher selects without triggering process side effects.
	dispatchCases := []struct {
		id    uint32
		label string
	}{
		{0, "fork"},
		{1, "wait"},
		{2, "exit"},
		{3, "getPID"},
		{4, "rele"},
		{6, "console_read_handler"},
		{7, "console_write_handler"},
	}

	for _, tc := range dispatchCases {
		tc := tc
		t.Run(fmt.Sprintf("id-%d-reaches-%s", tc.id, tc.label), func(t *testing.T) {
			f := newKernelFixture(t)
			pcb := uint32(PCBVectorStart)
			f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
			f.put(pcb+52, savedW8) // saved W8: the syscall argument
			f.put(pcb+PCBW9Offset, savedW9)
			f.m.registers[w9] = tc.id

			f.run("syscall_int", tc.label, 200)

			if got := f.m.registers[w9]; got != tc.id {
				t.Fatalf("live W9 at %s = %#x, want syscall id %d", tc.label, got, tc.id)
			}
			if got := f.get(pcb + 52); got != savedW8 {
				t.Errorf("saved W8 = %#x, want untouched %#x", got, savedW8)
			}
			if got := f.get(pcb + PCBW9Offset); got != savedW9 {
				t.Errorf("PCB W9 before handler = %#x, want untouched %#x", got, savedW9)
			}
		})
	}

	// F2-14 owns id 5. Cover it only when its exec branch is present.
	t.Run("id-5-exec-conditional", func(t *testing.T) {
		f := newKernelFixture(t)
		if _, ok := f.labels["exec"]; !ok {
			t.Skip("F2-14 not merged")
		}
		pcb := uint32(PCBVectorStart)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
		f.put(pcb+52, savedW8)
		f.put(pcb+PCBW9Offset, savedW9)
		f.m.registers[w9] = 5

		f.run("syscall_int", "exec", 200)

		if got := f.get(pcb + 52); got != savedW8 {
			t.Errorf("saved W8 = %#x, want untouched %#x", got, savedW8)
		}
	})

	returnCases := []struct {
		id    uint32
		label string
	}{
		{6, "console_read_handler"},
		{7, "console_write_handler"},
	}

	for _, tc := range returnCases {
		tc := tc
		t.Run(fmt.Sprintf("id-%d-%s-returns-minus-one", tc.id, tc.label), func(t *testing.T) {
			f := newKernelFixture(t)
			pcb := uint32(PCBVectorStart)
			f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
			f.put(pcb+52, savedW8)
			f.put(pcb+PCBW9Offset, savedW9)
			f.m.registers[w9] = tc.id

			f.run("syscall_int", "schedule", 500)

			if got := f.get(pcb + PCBW9Offset); got != ^uint32(0) {
				t.Errorf("PCB W9 after stub = %#x, want -1", got)
			}
			if got := f.get(pcb + 52); got != savedW8 {
				t.Errorf("saved W8 = %#x, want untouched %#x", got, savedW8)
			}
		})
	}

	t.Run("unsupported-id-returns-minus-one", func(t *testing.T) {
		const unsupportedID = 99
		f := newKernelFixture(t)
		pcb := uint32(PCBVectorStart)
		f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), 0)
		f.put(pcb+52, savedW8)
		f.put(pcb+PCBW9Offset, savedW9)
		f.put(pcb+PCBFlagsOffset, 9)
		f.put(pcb+PCBPagesUsedOffset, 7)
		f.m.registers[w9] = unsupportedID

		f.run("syscall_int", "schedule", 500)

		if got := f.get(pcb + PCBW9Offset); got != ^uint32(0) {
			t.Errorf("PCB W9 after unsupported id = %#x, want -1", got)
		}
		if got := f.get(pcb + 52); got != savedW8 {
			t.Errorf("saved W8 = %#x, want untouched %#x", got, savedW8)
		}
		if got := f.get(pcb + PCBFlagsOffset); got != 9 {
			t.Errorf("PCB flags = %#x, want untouched 9", got)
		}
		if got := f.get(pcb + PCBPagesUsedOffset); got != 7 {
			t.Errorf("PCB pages_used = %#x, want untouched 7", got)
		}
		if got := f.get(uint32(GlobalAddress(GlobalRunningPIDOffset))); got != 0 {
			t.Errorf("running_pid = %d, want 0", got)
		}
	})
}
