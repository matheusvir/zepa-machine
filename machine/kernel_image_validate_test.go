package machine

import (
	"bytes"
	"testing"
)

// F2-10: image_validate through the real kernel instructions on the F2-07
// full tier. One setup run serves every case; fullCallState restores the
// control map, the window, its KPTR words, memory_size and the stack page.

const (
	validateImageID = 7
	ctrlLengthWord  = ControlImageDescriptorOffset + DescriptorLengthOffset
	ctrlBaseWord    = ControlImageDescriptorOffset + DescriptorPhysicalBaseOffset
)

type validateCase struct {
	name         string
	length       uint32 // payload length published by prepareFullImage
	request      uint32 // ImageID passed in W9
	mutate       func(*Machine)
	want         uint32 // W9
	noWindowLoad bool   // the window must not be read
}

func windowLoads(call fullCall) []asmAccessEvent {
	var out []asmAccessEvent
	lo, hi := uint32(ImageWindowStart)+KernelVirtualOffset, uint32(ImageWindowEnd)+KernelVirtualOffset
	for _, ev := range call.loads {
		if ev.virt >= lo && ev.virt < hi {
			out = append(out, ev)
		}
	}
	return out
}

// runValidate prepares one case, calls image_validate and checks the
// properties every call must have: preserved registers, stores only in the
// helper frame, and an unchanged control map and image window.
func runValidate(t *testing.T, r *asmSetupRun, base fullCallState, c validateCase) fullCall {
	t.Helper()
	m := r.m
	base.restore(m)
	prepareFullImage(t, m, validateImageID, c.length)
	if c.mutate != nil {
		c.mutate(m)
	}
	ctrl, _, _ := fullStateRanges()
	before := append([]byte(nil), m.memory[ctrl[0]:ctrl[1]]...)
	saved := setFullCallerSentinels(r)
	m.registers[w9] = c.request
	call := callFullHelper(t, r, "image_validate")
	t.Logf("image_validate returned %d in %d instructions", call.result, call.steps)
	if call.result != c.want {
		t.Errorf("W9 = %d, want %d", call.result, c.want)
	}
	assertFullPreserved(t, m, saved)
	assertStoresWithin(t, r, call, nil)
	if !bytes.Equal(before, m.memory[ctrl[0]:ctrl[1]]) {
		t.Error("control map or image window changed")
	}
	if c.noWindowLoad {
		if loads := windowLoads(call); len(loads) != 0 {
			t.Errorf("window was read: %+v", loads)
		}
	}
	return call
}

func TestKernelImageValidate(t *testing.T) {
	r := newFullTierRun(t)
	base := saveFullCallState(r.m)
	const maxLen = MaxImagePayloadBytes
	cases := []validateCase{
		// accepted
		{name: "accept 128", length: 128, request: validateImageID},
		{name: "accept maximum", length: maxLen, request: validateImageID},
		{name: "acked descriptor still valid", length: 128, request: validateImageID, mutate: func(m *Machine) {
			putFullControl(m, ControlImageDescriptorOffset+DescriptorAckTokenOffset, 5) // ack = valid token
		}},
		{name: "memory_size 0 encodes 4 GiB", length: 128, request: validateImageID, mutate: func(m *Machine) {
			putPhysWord(m, uint32(GlobalAddress(GlobalMemorySizeOffset)), 0)
		}},
		{name: "uncovered page unmapped", length: 128, request: validateImageID, mutate: func(m *Machine) { setWindowPTE(m, 1, 0) }},
		// reference rejections: image-unavailable
		{name: "zero ID", length: 128, request: 0, want: 2, noWindowLoad: true},
		{name: "arbitrary ID", length: 128, request: 9, want: 2, noWindowLoad: true},
		{name: "expired", length: 128, request: validateImageID, want: 2, noWindowLoad: true, mutate: func(m *Machine) { setFullDescriptorValid(m, 0) }},
		{name: "host not ready", length: 128, request: validateImageID, want: 2, noWindowLoad: true, mutate: func(m *Machine) { setFullHostReady(m, 0) }},
		{name: "kernel not ready", length: 128, request: validateImageID, want: 2, noWindowLoad: true, mutate: func(m *Machine) {
			putFullControl(m, ControlStatusOffset+StatusReadyOffset, 0)
		}},
		// content rejections: invalid-image
		{name: "empty", length: 128, request: validateImageID, want: 1, noWindowLoad: true, mutate: func(m *Machine) { putFullControl(m, ctrlLengthWord, 0) }},
		{name: "misaligned", length: 128, request: validateImageID, want: 1, noWindowLoad: true, mutate: func(m *Machine) { putFullControl(m, ctrlLengthWord, 130) }},
		{name: "oversized", length: 128, request: validateImageID, want: 1, noWindowLoad: true, mutate: func(m *Machine) { putFullControl(m, ctrlLengthWord, 65536) }},
		{name: "wrong base", length: 128, request: validateImageID, want: 1, noWindowLoad: true, mutate: func(m *Machine) {
			putFullControl(m, ctrlBaseWord, uint32(TransferBufferStart))
		}},
		{name: "prefix mismatch", length: 128, request: validateImageID, want: 1, mutate: func(m *Machine) {
			putPhysWord(m, uint32(ImageWindowStart), 132)
		}},
		// protocol and layout rejections: invalid-layout
		{name: "version 2", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) {
			putFullControl(m, ControlBootstrapOffset+BootstrapVersionOffset, 2)
		}},
		{name: "status version 2", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) {
			putFullControl(m, ControlStatusOffset+StatusVersionOffset, 2)
		}},
		{name: "magic 0", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) {
			putFullControl(m, ControlBootstrapOffset+BootstrapMagicOffset, 0)
		}},
		{name: "backing below 1 GiB", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) {
			putPhysWord(m, uint32(GlobalAddress(GlobalMemorySizeOffset)), uint32(PhysicalMemoryEnd)-pageSize)
		}},
		// source mappings are checked before the window is read
		{name: "first page unmapped", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) { setWindowPTE(m, 0, 0) }},
		{name: "sixteenth page unmapped", length: maxLen, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) { setWindowPTE(m, 15, 0) }},
		{name: "wrong frame", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) {
			setWindowPTE(m, 0, isPteMappedMask|(fullWindowFrame+1))
		}},
		// precedence
		{name: "version outranks zero ID", length: 128, request: 0, want: 5, mutate: func(m *Machine) {
			putFullControl(m, ControlBootstrapOffset+BootstrapVersionOffset, 2)
		}},
		{name: "mapping outranks prefix", length: 128, request: validateImageID, want: 5, noWindowLoad: true, mutate: func(m *Machine) {
			setWindowPTE(m, 0, 0)
			putPhysWord(m, uint32(ImageWindowStart), 132)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runValidate(t, r, base, c)
			if c.want == 0 && r.m.registers[w7] != c.length {
				t.Errorf("W7 = %d, want payload length %d", r.m.registers[w7], c.length)
			}
		})
	}

	t.Run("repeated acceptance", func(t *testing.T) {
		c := validateCase{length: 128, request: validateImageID}
		runValidate(t, r, base, c)
		ctrl, _, _ := fullStateRanges()
		first := append([]byte(nil), r.m.memory[ctrl[0]:ctrl[1]]...)
		saved := setFullCallerSentinels(r)
		r.m.registers[w9] = validateImageID
		call := callFullHelper(t, r, "image_validate")
		if call.result != 0 || r.m.registers[w7] != 128 {
			t.Fatalf("second call W9 = %d W7 = %d, want 0 and 128", call.result, r.m.registers[w7])
		}
		assertFullPreserved(t, r.m, saved)
		if !bytes.Equal(first, r.m.memory[ctrl[0]:ctrl[1]]) {
			t.Error("second validation changed the control map or window")
		}
	})
}
