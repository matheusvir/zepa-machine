//go:build kernel

package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"zepa-machine/machine"
)

func TestInitializeKernelGlobalsUsesSharedLayout(t *testing.T) {
	const memorySize = 0x400C
	memory := make([]byte, memorySize)
	canary := memory[:0x4000]
	for i := range canary {
		canary[i] = byte(i*31 + 7)
	}
	canaryBefore := bytes.Clone(canary)

	const timeSlice = uint32(0x12345678)
	if err := initializeKernelGlobals(memory, timeSlice); err != nil {
		t.Fatalf("initializeKernelGlobals() error = %v", err)
	}

	if !bytes.Equal(canary, canaryBefore) {
		t.Fatal("kernel code region [0x0000,0x4000) changed")
	}

	globals := []struct {
		name    string
		offset  uint32
		address int
		want    []byte
	}{
		{
			name:    "MAX_PROCESSES",
			offset:  machine.GlobalMaxProcessesOffset,
			address: 0x4000,
			want:    []byte{0x00, 0x01, 0x00, 0x00},
		},
		{
			name:    "TIME_SLICE",
			offset:  machine.GlobalTimeSliceOffset,
			address: 0x4004,
			want:    []byte{0x78, 0x56, 0x34, 0x12},
		},
		{
			name:    "BUFFER_SIZE",
			offset:  machine.GlobalBufferSizeOffset,
			address: 0x4008,
			want:    []byte{0x00, 0x00, 0x01, 0x00},
		},
	}
	for _, global := range globals {
		t.Run(global.name, func(t *testing.T) {
			address := machine.GlobalAddress(global.offset)
			if int(address) != global.address {
				t.Fatalf("GlobalAddress(%#x) = %#x, want %#x", global.offset, address, global.address)
			}
			got := memory[global.address : global.address+4]
			if !bytes.Equal(got, global.want) {
				t.Fatalf("bytes at %#x = % x, want little-endian % x", global.address, got, global.want)
			}
		})
	}
}

func TestInitializeKernelGlobalsRejectsTruncatedBackingWithoutWrites(t *testing.T) {
	tests := []struct {
		name string
		size int
	}{
		{name: "before MAX_PROCESSES", size: 0x4000},
		{name: "before TIME_SLICE", size: 0x4004},
		{name: "before BUFFER_SIZE", size: 0x4008},
		{name: "partial BUFFER_SIZE", size: 0x400B},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			memory := make([]byte, tt.size)
			for i := range memory {
				memory[i] = byte(i%255 + 1)
			}
			before := bytes.Clone(memory)

			if err := initializeKernelGlobals(memory, 0x12345678); err == nil {
				t.Fatal("initializeKernelGlobals() error = nil, want error")
			}
			if !bytes.Equal(memory, before) {
				t.Fatal("initializeKernelGlobals() modified truncated backing")
			}
		})
	}
}

func TestValidateKernelBinaryReservation(t *testing.T) {
	maxBytes := int(machine.KernelCodeEnd - machine.KernelCodeStart)
	for _, test := range []struct {
		name string
		size int
		want bool
	}{
		{name: "empty", size: 0, want: true},
		{name: "below limit", size: maxBytes - 4},
		{name: "at limit", size: maxBytes},
		{name: "over limit", size: maxBytes + 1, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateKernelBinary(make([]byte, test.size))
			if (err != nil) != test.want {
				t.Fatalf("validateKernelBinary(%d bytes) error = %v, want error %t", test.size, err, test.want)
			}
		})
	}
}

func TestAssembleHostBootstrap(t *testing.T) {
	code, err := assembleHostBootstrap()
	if err != nil {
		t.Fatal(err)
	}
	if err := validateHostBootstrap(code); err != nil {
		t.Fatalf("assembled F2-04 bootstrap is invalid: %v", err)
	}
}

func TestAssembleBootstrapRejectsInvalidAssembly(t *testing.T) {
	source := filepath.Join(t.TempDir(), "invalid.asm")
	if err := os.WriteFile(source, []byte("NOT_AN_OPCODE #0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := assembleBootstrap(source); err == nil {
		t.Fatal("invalid bootstrap assembly was accepted")
	}
}

func TestValidateHostBootstrapLength(t *testing.T) {
	for _, test := range []struct {
		name string
		size int
		want bool
	}{
		{name: "empty", size: 0, want: true},
		{name: "one instruction", size: int(machine.ZEPAInstructionBytes)},
		{name: "maximum", size: int(machine.ControlExecutableBytesSize)},
		{name: "misaligned", size: 6, want: true},
		{name: "too large", size: int(machine.ControlExecutableBytesSize) + 1, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateHostBootstrap(make([]byte, test.size))
			if (err != nil) != test.want {
				t.Fatalf("validateHostBootstrap(%d bytes) error = %v, want error %t", test.size, err, test.want)
			}
		})
	}
}

func TestHostControlRegionBounds(t *testing.T) {
	start := uint64(machine.ControlRegionStart)
	end := start + uint64(machine.ControlUsedBytes)
	gotStart, gotEnd, err := hostControlRegionBounds(end)
	if err != nil {
		t.Fatal(err)
	}
	if gotStart != start || gotEnd != end {
		t.Fatalf("control bounds = [%#x,%#x), want [%#x,%#x)", gotStart, gotEnd, start, end)
	}
	if _, _, err := hostControlRegionBounds(end - 1); err == nil {
		t.Fatal("accepted backing shorter than the control range")
	}
	if _, err := hostControlRegion(nil); err == nil {
		t.Fatal("accepted a backing with no control region")
	}
}

func TestPublishHostBootstrap(t *testing.T) {
	bootstrap, err := assembleHostBootstrap()
	if err != nil {
		t.Fatal(err)
	}
	const guardBytes = 16
	backing := bytes.Repeat([]byte{0xA5}, int(machine.ControlUsedBytes)+2*guardBytes)
	control := backing[guardBytes : guardBytes+int(machine.ControlUsedBytes)]
	if err := publishHostBootstrap(control, bootstrap); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(backing[:guardBytes], bytes.Repeat([]byte{0xA5}, guardBytes)) ||
		!bytes.Equal(backing[guardBytes+int(machine.ControlUsedBytes):], bytes.Repeat([]byte{0xA5}, guardBytes)) {
		t.Fatal("bootstrap publication wrote outside the control view")
	}

	for _, check := range []struct {
		name   string
		offset uint32
		want   uint32
	}{
		{"magic", machine.BootstrapMagicOffset, machine.ControlMagic},
		{"version", machine.BootstrapVersionOffset, machine.ControlProtocolVersion},
		{"capabilities", machine.BootstrapCapabilitiesOffset, machine.ControlCapabilitiesV1},
		{"host ready", machine.BootstrapReadyOffset, 1},
		{"control physical base", machine.BootstrapControlPhysicalOffset, uint32(machine.ControlRegionStart)},
		{"image physical base", machine.BootstrapImagePhysicalOffset, uint32(machine.ImageWindowStart)},
		{"buffer physical base", machine.BootstrapBufferPhysicalOffset, uint32(machine.TransferBufferStart)},
		{"executable length", machine.BootstrapExecutableLengthOffset, uint32(len(bootstrap))},
		{"kernel status ready", machine.ControlStatusOffset + machine.StatusReadyOffset, 0},
	} {
		if got := binary.LittleEndian.Uint32(control[check.offset : check.offset+4]); got != check.want {
			t.Errorf("%s at +%#x = %#x, want %#x", check.name, check.offset, got, check.want)
		}
	}

	payloadStart := machine.ControlExecutableBytesOffset
	payloadEnd := payloadStart + uint32(len(bootstrap))
	if !bytes.Equal(control[payloadStart:payloadEnd], bootstrap) {
		t.Fatal("published executable bytes differ from the assembled F2-04 bootstrap")
	}
	for i, value := range control[machine.ControlBootstrapSize:machine.ControlExecutableBytesOffset] {
		if value != 0 {
			t.Fatalf("reserved control gap byte +%#x = %#x, want zero", uint32(i)+machine.ControlBootstrapSize, value)
		}
	}
	for i, value := range control[payloadEnd:machine.ControlUsedBytes] {
		if value != 0 {
			t.Fatalf("unused executable byte +%#x = %#x, want zero", uint32(i)+payloadEnd, value)
		}
	}
	for offset := uint32(0x20); offset < machine.ControlBootstrapSize; offset++ {
		if control[offset] != 0 {
			t.Fatalf("reserved bootstrap byte +%#x = %#x, want zero", offset, control[offset])
		}
	}
	for offset := machine.ControlStatusOffset; offset < machine.ControlReservedGapOffset; offset++ {
		if control[offset] != 0 {
			t.Fatalf("status/mailbox byte +%#x = %#x, want zero before Boot", offset, control[offset])
		}
	}
}

func TestPublishHostBootstrapRejectsInvalidInputWithoutWrites(t *testing.T) {
	for _, test := range []struct {
		name      string
		control   []byte
		bootstrap []byte
	}{
		{name: "empty bootstrap", control: bytes.Repeat([]byte{0xA5}, int(machine.ControlUsedBytes))},
		{name: "misaligned bootstrap", control: bytes.Repeat([]byte{0xA5}, int(machine.ControlUsedBytes)), bootstrap: make([]byte, 6)},
		{name: "oversized bootstrap", control: bytes.Repeat([]byte{0xA5}, int(machine.ControlUsedBytes)), bootstrap: make([]byte, int(machine.ControlExecutableBytesSize)+4)},
		{name: "short control", control: bytes.Repeat([]byte{0xA5}, int(machine.ControlUsedBytes)-1), bootstrap: make([]byte, 4)},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := bytes.Clone(test.control)
			if err := publishHostBootstrap(test.control, test.bootstrap); err == nil {
				t.Fatal("invalid bootstrap/control was accepted")
			}
			if !bytes.Equal(test.control, before) {
				t.Fatal("control memory changed before validation completed")
			}
		})
	}
}
