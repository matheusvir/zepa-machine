//go:build kernel

package main

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	assembler "zepa-machine/cross-assembler"
	"zepa-machine/machine"
)

const (
	kernelMappingOffset = machine.KernelVirtualOffset // kernel mapeado 3GB acima
	bootstrapSourceFile = "asm/samples/exec_intermediate.asm"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Println("Usage: go run -tags kernel . <memory_size> <time_slice>")
		return
	}

	sourceFile := "sackOS/kernel.asm"
	binaryCode, err := assembler.RunAssembler(sourceFile)
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		return
	}
	if err := validateKernelBinary(binaryCode); err != nil {
		log.Fatalf("kernel validation failed: %v", err)
	}

	bootstrapCode, err := assembleHostBootstrap()
	if err != nil {
		log.Fatalf("bootstrap preparation failed: %v", err)
	}

	memorySize, err := parseMemorySize(os.Args[1])
	if err != nil {
		log.Fatalf("Conversion failed: %v", err)
	}

	if memorySize%4 != 0 {
		log.Fatalf("memory_size must be a multiple of 4, got %dB", memorySize)
	}
	if memorySize < (1<<30)+(1<<12) {
		log.Fatalf("memory_size must be at least 1GB + 4KB, got %dB", memorySize)
	}
	if memorySize > (1 << 32) {
		log.Fatalf("memory_size must be at most 4GB, got %dB", memorySize)
	}

	timeSlice, err := strconv.Atoi(os.Args[2])
	if err != nil {
		log.Fatalf("Conversion failed: %v", err)
	}

	if _, _, err := hostControlRegionBounds(uint64(memorySize)); err != nil {
		log.Fatalf("memory_size cannot back the control region: %v", err)
	}

	machine := machine.NewMachine(memorySize, true)
	controlRegion, err := hostControlRegion(machine.GetMemory())
	if err != nil {
		log.Fatalf("control region unavailable: %v", err)
	}
	machine.LoadProgram(binaryCode)
	machine.RegisterKernelInitOperation()

	if err := initializeKernelGlobals(machine.GetMemory(), uint32(timeSlice)); err != nil {
		log.Fatalf("Initialize kernel globals: %v", err)
	}
	if err := publishHostBootstrap(controlRegion, bootstrapCode); err != nil {
		log.Fatalf("Publish host bootstrap: %v", err)
	}

	go machine.Boot()
	runTUIWithMachine(machine)
}

func validateKernelBinary(code []byte) error {
	if len(code) == 0 {
		return fmt.Errorf("kernel binary is empty")
	}
	maxBytes := uint64(machine.KernelCodeEnd - machine.KernelCodeStart)
	if uint64(len(code)) > maxBytes {
		return fmt.Errorf("kernel binary is %d bytes; code reservation allows at most %#x", len(code), maxBytes)
	}
	return nil
}

func assembleHostBootstrap() ([]byte, error) {
	return assembleBootstrap(bootstrapSourceFile)
}

func assembleBootstrap(sourceFile string) ([]byte, error) {
	code, err := assembler.RunAssembler(sourceFile)
	if err != nil {
		return nil, fmt.Errorf("assemble %s: %w", sourceFile, err)
	}
	if err := validateHostBootstrap(code); err != nil {
		return nil, fmt.Errorf("validate %s: %w", sourceFile, err)
	}
	return code, nil
}

func validateHostBootstrap(code []byte) error {
	if uint64(len(code)) > uint64(machine.ControlExecutableBytesSize) {
		return fmt.Errorf("bootstrap is %d bytes; control range allows at most %d", len(code), machine.ControlExecutableBytesSize)
	}
	if err := machine.ValidateExecutableBootstrapLength(uint32(len(code))); err != nil {
		return fmt.Errorf("bootstrap length %d: %w", len(code), err)
	}
	return nil
}

func hostControlRegion(memory []byte) ([]byte, error) {
	start, end, err := hostControlRegionBounds(uint64(len(memory)))
	if err != nil {
		return nil, err
	}
	return memory[int(start):int(end)], nil
}

func hostControlRegionBounds(backingBytes uint64) (uint64, uint64, error) {
	start := uint64(machine.ControlRegionStart)
	end := start + uint64(machine.ControlUsedBytes)
	if end < start || end > backingBytes {
		return 0, 0, fmt.Errorf("control range [%#x,%#x) exceeds memory backing (%d bytes)", start, end, backingBytes)
	}
	return start, end, nil
}

// publishHostBootstrap prepares the shared control records and executable
// bytes. Bootstrap Ready is published last; kernel status Ready belongs to ASM.
func publishHostBootstrap(control, bootstrap []byte) error {
	if uint64(len(control)) < uint64(machine.ControlUsedBytes) {
		return fmt.Errorf("control view is %d bytes; need %d", len(control), machine.ControlUsedBytes)
	}
	if err := validateHostBootstrap(bootstrap); err != nil {
		return err
	}

	used := control[:machine.ControlUsedBytes]
	clear(used)
	copy(used[machine.ControlExecutableBytesOffset:machine.ControlExecutableBytesOffset+uint32(len(bootstrap))], bootstrap)

	putControlWord := func(offset, value uint32) {
		binary.LittleEndian.PutUint32(used[offset:offset+machine.ControlWordBytes], value)
	}
	putControlWord(machine.BootstrapMagicOffset, machine.ControlMagic)
	putControlWord(machine.BootstrapVersionOffset, machine.ControlProtocolVersion)
	putControlWord(machine.BootstrapCapabilitiesOffset, machine.ControlCapabilitiesV1)
	putControlWord(machine.BootstrapControlPhysicalOffset, uint32(machine.ControlRegionStart))
	putControlWord(machine.BootstrapImagePhysicalOffset, uint32(machine.ImageWindowStart))
	putControlWord(machine.BootstrapBufferPhysicalOffset, uint32(machine.TransferBufferStart))
	putControlWord(machine.BootstrapExecutableLengthOffset, uint32(len(bootstrap)))

	// The host ready word is the publication commit. Do not set kernel
	// status.ready here; kernel.asm publishes that after setup completes.
	putControlWord(machine.BootstrapReadyOffset, 1)
	return nil
}

func initializeKernelGlobals(memory []byte, timeSlice uint32) error {
	offsets := [...]uint32{
		machine.GlobalMaxProcessesOffset,
		machine.GlobalTimeSliceOffset,
		machine.GlobalBufferSizeOffset,
	}
	values := [...]uint32{
		machine.PCBCount,
		timeSlice,
		machine.TransferBufferBytes,
	}

	for _, offset := range offsets {
		address := machine.GlobalAddress(offset)
		if uint64(address)+4 > uint64(len(memory)) {
			return fmt.Errorf("global address %#x exceeds memory backing (%d bytes)", address, len(memory))
		}
	}

	for i, offset := range offsets {
		address := int(machine.GlobalAddress(offset))
		binary.LittleEndian.PutUint32(memory[address:address+4], values[i])
	}
	return nil
}

func parseMemorySize(sizeStr string) (int, error) {
	sizeStr = strings.ToUpper(strings.TrimSpace(sizeStr))
	multiplier := 1

	switch {
	case strings.HasSuffix(sizeStr, "GB"):
		multiplier = 1 << 30
		sizeStr = strings.TrimSuffix(sizeStr, "GB")
	case strings.HasSuffix(sizeStr, "MB"):
		multiplier = 1 << 20
		sizeStr = strings.TrimSuffix(sizeStr, "MB")
	case strings.HasSuffix(sizeStr, "KB"):
		multiplier = 1 << 10
		sizeStr = strings.TrimSuffix(sizeStr, "KB")
	case strings.HasSuffix(sizeStr, "B"):
		sizeStr = strings.TrimSuffix(sizeStr, "B")
	}

	val, err := strconv.Atoi(sizeStr)
	if err != nil {
		return 0, fmt.Errorf("invalid memory format: %s", sizeStr)
	}

	return val * multiplier, nil
}
