package machine

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"
)

const (
	uvmEinval = ^uint32(0) // -1
	uvmEfault = ^uint32(1) // -2
	uvmMaxBuf = uint32(512)
	uvmBudget = 20_000
)

type uvmCallResult struct {
	w9     uint32
	loads  []asmAccessEvent
	stores []asmAccessEvent
}

type uvmEnv struct {
	t             *testing.T
	f             *kernelFixture
	kernelBufPhys uint32
	kernelBufVA   uint32
	stackBottom   uint32
	stackTop      uint32
}

func newUVMEnv(t *testing.T) *uvmEnv {
	t.Helper()
	f := newKernelFixture(t)
	f.mapKernel(uint32(TransferBufferStart))
	kernelBufPhys := f.phys(uint32(TransferBufferStart))
	return &uvmEnv{
		t:             t,
		f:             f,
		kernelBufPhys: kernelBufPhys,
		kernelBufVA:   kernelBoundary + uint32(TransferBufferStart),
		stackBottom:   kernelBoundary + uint32(KernelStackEnd) - pageSize,
		stackTop:      kernelBoundary + uint32(KernelStackEnd),
	}
}

func (e *uvmEnv) allocFrame() uint32 {
	e.t.Helper()
	if int(e.f.next+pageSize) > len(e.f.m.memory) {
		e.t.Fatal("fixture frame exhaustion")
	}
	frame := e.f.next
	e.f.next += pageSize
	return frame
}

func (e *uvmEnv) setRunningPID(pid uint32) {
	e.t.Helper()
	e.f.put(uint32(GlobalAddress(GlobalRunningPIDOffset)), pid)
}

func (e *uvmEnv) setUserPTE(pid, userPage, pte uint32) {
	e.t.Helper()
	ptPhys := uint32(PCBVectorStart) + pid*PCBStride + PCBPageTableOffset
	pteAddr := ptPhys + userPage*4
	e.f.identityPages(pteAddr / pageSize)
	binary.LittleEndian.PutUint32(e.f.m.memory[pteAddr:], pte)
}

func (e *uvmEnv) mapUserPage(pid, userPage, frame uint32) {
	e.t.Helper()
	e.setUserPTE(pid, userPage, isPteMappedMask|(frame/pageSize))
}

func (e *uvmEnv) unmapUserPage(pid, userPage uint32) {
	e.t.Helper()
	e.setUserPTE(pid, userPage, 0)
}

func (e *uvmEnv) call(label string, w7Val, w6Val, w5Val uint32, uptrOverride *uint32) uvmCallResult {
	e.t.Helper()
	m := e.f.m
	r := m.registers

	sentinelPC := kernelBoundary + e.f.labels["syscall_invalid_return"]
	excPC := kernelBoundary + e.f.labels["exception_supervisor"]

	r[w0], r[w1], r[w2], r[w3], r[w4] = 0x10101010, 0x21212121, 0x32323232, 0x43434343, 0x54545454
	r[k0], r[k1] = 0xC0FFEE00, 0x0BADF00D
	r[ecr], r[esa], r[esr], r[epc], r[efa] = 3, excPC, 0x28, 0x40, 0xDEADBEE0
	r[w8] = sentinelPC
	r[sp] = e.stackTop
	r[sr] = 32 | 4 // kernel mode, MMU on, interrupts off, comparison flag set
	if uptrOverride != nil {
		r[uptr] = *uptrOverride
	} else {
		r[uptr] = fixtureUPTR
	}
	r[kptr] = fixtureKPTR

	saved := map[Register]uint32{}
	for _, reg := range preservedRegisters {
		saved[reg] = r[reg]
	}

	r[w7] = w7Val
	r[w6] = w6Val
	r[w5] = w5Val
	r[w9] = 0x98989898
	r[pc] = kernelBoundary + e.f.labels[label]

	var res uvmCallResult
	s := e.f.runner("PC escaped kernel")
	s.onLoad = append(s.onLoad, func(ev asmAccessEvent) {
		res.loads = append(res.loads, ev)
	})
	s.onStore = append(s.onStore, func(ev asmAccessEvent) {
		res.stores = append(res.stores, ev)
	})
	s.onStep = append(s.onStep, func(_ Instruction, _ uint32) {
		if m.registers[pc] == excPC || m.registers[ecr] != saved[ecr] {
			s.fail(fmt.Sprintf("%s raised unexpected exception (PC=%#x ECR=%d)", label, m.registers[pc], m.registers[ecr]))
		}
	})

	s.run("call "+label, uvmBudget, func(Instruction, uint32) bool {
		return m.registers[pc] == sentinelPC
	})

	assertPreserved(e.t, e.f, saved)
	res.w9 = m.registers[w9]
	return res
}

func (e *uvmEnv) validate(buffer, mode uint32) uvmCallResult {
	e.t.Helper()
	return e.call("validate_user_buffer", buffer, mode, 0x65656565, nil)
}

func (e *uvmEnv) copyToUser(userBuf, kernelSrc, count uint32) uvmCallResult {
	e.t.Helper()
	return e.call("copy_to_user", userBuf, kernelSrc, count, nil)
}

func (e *uvmEnv) copyFromUser(userBuf, kernelDst, count uint32) uvmCallResult {
	e.t.Helper()
	return e.call("copy_from_user", userBuf, kernelDst, count, nil)
}

func (e *uvmEnv) hasLoadAt(loads []asmAccessEvent, virtAddr uint32) bool {
	for _, ev := range loads {
		if ev.virt == virtAddr {
			return true
		}
	}
	return false
}

func (e *uvmEnv) hasNonStackStore(stores []asmAccessEvent) bool {
	for _, ev := range stores {
		if ev.virt < e.stackBottom || ev.virt >= e.stackTop {
			return true
		}
	}
	return false
}

func uvmFillSentinel(buf []byte, seed byte) {
	for i := range buf {
		buf[i] = seed ^ byte(i*37+13)
	}
}

func uvmPutWord(frame []byte, offset, val uint32) {
	binary.LittleEndian.PutUint32(frame[offset:offset+4], val)
}

func TestUserMemoryValidation(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		env := newUVMEnv(t)
		frame0 := env.allocFrame()
		frame1 := env.allocFrame()
		frameHigh := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 0, frame0)
		env.mapUserPage(0, 1, frame1)
		env.mapUserPage(0, 0xBFFFF, frameHigh)

		lengths := []uint32{0, 1, 3, 4, uvmMaxBuf}
		for _, length := range lengths {
			// Buffer at VA 0x0000 (page 0)
			uvmPutWord(env.f.m.memory[frame0:frame0+pageSize], 0, length)
			for _, mode := range []uint32{0, 1} {
				res := env.validate(0, mode)
				if res.w9 != 0 {
					t.Fatalf("buffer=0 len=%d mode=%d: got %#x, want 0", length, mode, res.w9)
				}
			}

			// Aligned buffer at VA 0x1080 (page 1)
			uvmPutWord(env.f.m.memory[frame1:frame1+pageSize], 0x80, length)
			for _, mode := range []uint32{0, 1} {
				res := env.validate(0x1080, mode)
				if res.w9 != 0 {
					t.Fatalf("buffer=0x1080 len=%d mode=%d: got %#x, want 0", length, mode, res.w9)
				}
			}
		}

		// Buffer ending exactly at 0xC0000000: 0xBFFFFDFC + 4 + 512 == 0xC0000000
		uvmPutWord(env.f.m.memory[frameHigh:frameHigh+pageSize], 0xDFC, uvmMaxBuf)
		for _, mode := range []uint32{0, 1} {
			res := env.validate(0xBFFFFDFC, mode)
			if res.w9 != 0 {
				t.Fatalf("buffer=0xBFFFFDFC len=512 mode=%d: got %#x, want 0", mode, res.w9)
			}
		}

		// Multi-page mapped buffer spanning page 0 -> page 1 (0x0F00 + 4 + 512 = 0x1104)
		uvmPutWord(env.f.m.memory[frame0:frame0+pageSize], 0xF00, uvmMaxBuf)
		for _, mode := range []uint32{0, 1} {
			res := env.validate(0x0F00, mode)
			if res.w9 != 0 {
				t.Fatalf("buffer=0x0F00 len=512 mode=%d: got %#x, want 0", mode, res.w9)
			}
		}
	})

	t.Run("misaligned", func(t *testing.T) {
		env := newUVMEnv(t)
		frame1 := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 1, frame1)
		env.unmapUserPage(0, 2)
		// Put an invalid length (513) at 0x1000 so a header read would be detectable.
		uvmPutWord(env.f.m.memory[frame1:frame1+pageSize], 0, uvmMaxBuf+1)

		cases := []uint32{
			0x1001, 0x1002, 0x1003, // mapped page offsets +1/+2/+3
			0xC0000001, 0xC0004002, // misaligned kernel pointers (alignment checked first)
			0x2001, 0x2002, 0x2003, // misaligned unmapped pointers (alignment checked first)
		}
		for _, buf := range cases {
			for _, mode := range []uint32{0, 1} {
				res := env.validate(buf, mode)
				if res.w9 != uvmEinval {
					t.Fatalf("misaligned buf=%#x mode=%d: got %#x, want EINVAL (%#x)", buf, mode, res.w9, uvmEinval)
				}
				if env.hasLoadAt(res.loads, buf) || env.hasLoadAt(res.loads, buf&^3) {
					t.Fatalf("misaligned buf=%#x mode=%d performed unexpected header LOAD", buf, mode)
				}
			}
		}
	})

	t.Run("length-bounds", func(t *testing.T) {
		env := newUVMEnv(t)
		frame0 := env.allocFrame()
		frameHigh := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 0, frame0)
		env.mapUserPage(0, 0xBFFFF, frameHigh)

		for _, badLen := range []uint32{513, 1024, ^uint32(0)} {
			uvmPutWord(env.f.m.memory[frame0:frame0+pageSize], 0x100, badLen)
			for _, mode := range []uint32{0, 1} {
				res := env.validate(0x100, mode)
				if res.w9 != uvmEinval {
					t.Fatalf("len=%#x mode=%d: got %#x, want EINVAL (%#x)", badLen, mode, res.w9, uvmEinval)
				}
			}
		}

		// 0xBFFFFF00 with length 513 must return EINVAL (-1) before the 0xC0000000 overflow check (-2).
		uvmPutWord(env.f.m.memory[frameHigh:frameHigh+pageSize], 0xF00, 513)
		for _, mode := range []uint32{0, 1} {
			res := env.validate(0xBFFFFF00, mode)
			if res.w9 != uvmEinval {
				t.Fatalf("0xBFFFFF00 len=513 mode=%d: got %#x, want EINVAL (%#x)", mode, res.w9, uvmEinval)
			}
		}
	})

	t.Run("kernel-space", func(t *testing.T) {
		env := newUVMEnv(t)
		env.setRunningPID(0)

		for _, buf := range []uint32{0xC0000000, 0xC0004000, 0xFFFFF000} {
			for _, mode := range []uint32{0, 1} {
				res := env.validate(buf, mode)
				if res.w9 != uvmEfault {
					t.Fatalf("kernel buf=%#x mode=%d: got %#x, want EFAULT (%#x)", buf, mode, res.w9, uvmEfault)
				}
				if env.hasLoadAt(res.loads, buf) {
					t.Fatalf("kernel buf=%#x mode=%d performed data LOAD at buffer", buf, mode)
				}
			}
		}
	})

	t.Run("overflow", func(t *testing.T) {
		env := newUVMEnv(t)
		frame1 := env.allocFrame()
		frameHigh := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 1, frame1)
		env.mapUserPage(0, 0xBFFFF, frameHigh)

		// 1 byte past 0xC0000000: 0xBFFFFE00 + 4 + 509 == 0xC0000001
		uvmPutWord(env.f.m.memory[frameHigh:frameHigh+pageSize], 0xE00, 509)
		if res := env.validate(0xBFFFFE00, 0); res.w9 != uvmEfault {
			t.Fatalf("0xBFFFFE00+509: got %#x, want EFAULT (%#x)", res.w9, uvmEfault)
		}

		// 0xBFFFFF00 + 4 + 512 == 0xC0000104
		uvmPutWord(env.f.m.memory[frameHigh:frameHigh+pageSize], 0xF00, 512)
		if res := env.validate(0xBFFFFF00, 1); res.w9 != uvmEfault {
			t.Fatalf("0xBFFFFF00+512: got %#x, want EFAULT (%#x)", res.w9, uvmEfault)
		}

		// Defensive 32-bit wrap case (caught at kernel boundary check before step 7)
		if res := env.validate(0xFFFFFFFC, 0); res.w9 != uvmEfault {
			t.Fatalf("0xFFFFFFFC: got %#x, want EFAULT (%#x)", res.w9, uvmEfault)
		}

		// Invalid running_pid values must return EFAULT (-2) even when user buffer is valid.
		uvmPutWord(env.f.m.memory[frame1:frame1+pageSize], 0, 8)
		for _, badPID := range []uint32{256, ^uint32(0)} {
			env.setRunningPID(badPID)
			if res := env.validate(0x1000, 0); res.w9 != uvmEfault {
				t.Fatalf("running_pid=%#x: got %#x, want EFAULT (%#x)", badPID, res.w9, uvmEfault)
			}
		}
	})

	t.Run("unmapped-middle", func(t *testing.T) {
		env := newUVMEnv(t)
		frame0 := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 0, frame0)
		env.unmapUserPage(0, 1)

		// Page 0 mapped, page 1 unmapped: length 512 (and 253 -> 0x1001) spans into page 1.
		for _, length := range []uint32{253, 512} {
			uvmPutWord(env.f.m.memory[frame0:frame0+pageSize], 0xF00, length)
			for _, mode := range []uint32{0, 1} {
				res := env.validate(0x0F00, mode)
				if res.w9 != uvmEfault {
					t.Fatalf("0x0F00 len=%d mode=%d: got %#x, want EFAULT (%#x)", length, mode, res.w9, uvmEfault)
				}
			}
		}

		// buffer = 0 when page 0 is unmapped -> EFAULT (-2) without fault or header LOAD
		env.unmapUserPage(0, 0)
		for _, mode := range []uint32{0, 1} {
			res := env.validate(0, mode)
			if res.w9 != uvmEfault {
				t.Fatalf("unmapped page 0 buf=0 mode=%d: got %#x, want EFAULT (%#x)", mode, res.w9, uvmEfault)
			}
			if env.hasLoadAt(res.loads, 0) {
				t.Fatalf("unmapped page 0 buf=0 mode=%d performed LOAD at 0", mode)
			}
		}
	})

	t.Run("zero-length", func(t *testing.T) {
		env := newUVMEnv(t)
		frame0 := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 0, frame0)
		env.unmapUserPage(0, 1)

		// Header at 0x0FFC with length 0 -> end = 0x1000, page 1 is unmapped.
		uvmPutWord(env.f.m.memory[frame0:frame0+pageSize], 0xFFC, 0)
		for _, mode := range []uint32{0, 1} {
			res := env.validate(0x0FFC, mode)
			if res.w9 != 0 {
				t.Fatalf("0x0FFC len=0 mode=%d: got %#x, want 0", mode, res.w9)
			}
		}

		// copy_to_user and copy_from_user with count = 0 leave destination sentinel bytes untouched.
		kSlice := env.f.m.memory[env.kernelBufPhys : env.kernelBufPhys+64]
		uvmFillSentinel(kSlice, 0xA5)
		kBefore := append([]byte(nil), kSlice...)
		uBefore := append([]byte(nil), env.f.m.memory[frame0:frame0+pageSize]...)

		resTo := env.copyToUser(0x0FFC, env.kernelBufVA, 0)
		if resTo.w9 != 0 {
			t.Fatalf("copy_to_user count=0: got %#x, want 0", resTo.w9)
		}
		if env.hasNonStackStore(resTo.stores) || !bytes.Equal(env.f.m.memory[frame0:frame0+pageSize], uBefore) {
			t.Fatalf("copy_to_user count=0 modified user memory")
		}

		resFrom := env.copyFromUser(0x0FFC, env.kernelBufVA, 0)
		if resFrom.w9 != 0 {
			t.Fatalf("copy_from_user count=0: got %#x, want 0", resFrom.w9)
		}
		if env.hasNonStackStore(resFrom.stores) || !bytes.Equal(kSlice, kBefore) {
			t.Fatalf("copy_from_user count=0 modified kernel destination")
		}
	})

	t.Run("cross-process", func(t *testing.T) {
		env := newUVMEnv(t)
		pid0Page2 := env.allocFrame()

		// Ensure page 2 (0x2000) is mapped in fixtureKPTR as well as PID 0, and unmapped in PID 1.
		env.f.mapKernel(0x2000)
		if _, ok := env.f.m.lookupPhysical(kernelBoundary+0x2000, 4); !ok {
			t.Fatal("expected page 2 (0x2000) to be mapped in fixtureKPTR")
		}
		env.mapUserPage(0, 2, pid0Page2)
		env.unmapUserPage(1, 2)

		uvmPutWord(env.f.m.memory[pid0Page2:pid0Page2+pageSize], 0, 16)
		payload := []byte("cross-proc-ok!12")
		copy(env.f.m.memory[pid0Page2+4:pid0Page2+4+uint32(len(payload))], payload)

		kSlice := env.f.m.memory[env.kernelBufPhys : env.kernelBufPhys+64]
		uvmFillSentinel(kSlice, 0x5A)

		// PID 0 succeeds.
		env.setRunningPID(0)
		if res := env.validate(0x2000, 0); res.w9 != 0 {
			t.Fatalf("PID 0 validate: got %#x, want 0", res.w9)
		}
		if res := env.copyFromUser(0x2000, env.kernelBufVA, 16); res.w9 != 16 {
			t.Fatalf("PID 0 copy_from_user: got %#x, want 16", res.w9)
		}
		if !bytes.Equal(kSlice[:16], payload) {
			t.Fatalf("PID 0 copy_from_user payload = %q, want %q", kSlice[:16], payload)
		}

		// PID 1 must reject even when caller's UPTR points to PID 0's pt_phys or fixtureKPTR.
		env.setRunningPID(1)
		pid0PTPhys := uint32(PCBVectorStart) + PCBPageTableOffset
		staleKPTR := uint32(fixtureKPTR)
		for _, staleUPTR := range []uint32{pid0PTPhys, staleKPTR} {
			uptrVal := staleUPTR
			if res := env.call("validate_user_buffer", 0x2000, 0, 0, &uptrVal); res.w9 != uvmEfault {
				t.Fatalf("PID 1 validate (stale UPTR=%#x): got %#x, want EFAULT (%#x)", staleUPTR, res.w9, uvmEfault)
			}

			uvmFillSentinel(kSlice, 0x77)
			kBefore := append([]byte(nil), kSlice...)
			resFrom := env.call("copy_from_user", 0x2000, env.kernelBufVA, 16, &uptrVal)
			if resFrom.w9 != uvmEfault {
				t.Fatalf("PID 1 copy_from_user (stale UPTR=%#x): got %#x, want EFAULT (%#x)", staleUPTR, resFrom.w9, uvmEfault)
			}
			if env.hasNonStackStore(resFrom.stores) || !bytes.Equal(kSlice, kBefore) {
				t.Fatalf("PID 1 copy_from_user wrote bytes on EFAULT")
			}

			uBefore := append([]byte(nil), env.f.m.memory[pid0Page2:pid0Page2+pageSize]...)
			resTo := env.call("copy_to_user", 0x2000, env.kernelBufVA, 16, &uptrVal)
			if resTo.w9 != uvmEfault {
				t.Fatalf("PID 1 copy_to_user (stale UPTR=%#x): got %#x, want EFAULT (%#x)", staleUPTR, resTo.w9, uvmEfault)
			}
			if env.hasNonStackStore(resTo.stores) || !bytes.Equal(env.f.m.memory[pid0Page2:pid0Page2+pageSize], uBefore) {
				t.Fatalf("PID 1 copy_to_user wrote bytes on EFAULT")
			}
		}
	})

	t.Run("copy", func(t *testing.T) {
		env := newUVMEnv(t)
		frame0 := env.allocFrame()
		frame1 := env.allocFrame()
		frameHigh := env.allocFrame()

		env.setRunningPID(0)
		env.mapUserPage(0, 0, frame0)
		env.mapUserPage(0, 1, frame1)
		env.mapUserPage(0, 0xBFFFF, frameHigh)

		const (
			kGuardBefore = 64
			kBufSize     = uvmMaxBuf
			kGuardAfter  = 64
		)
		kRegion := env.f.m.memory[env.kernelBufPhys : env.kernelBufPhys+kGuardBefore+kBufSize+kGuardAfter]
		kDstVA := env.kernelBufVA + kGuardBefore
		kDst := kRegion[kGuardBefore : kGuardBefore+kBufSize]

		userPage0 := env.f.m.memory[frame0 : frame0+pageSize]
		userPage1 := env.f.m.memory[frame1 : frame1+pageSize]

		// Test copy_from_user and copy_to_user across page boundary 0x0FF0 -> 0x1000+ for 0, 1, 5, 13, 512 bytes.
		const crossVA = uint32(0x0FF0)
		const crossOff = uint32(0x0FF0)
		counts := []uint32{0, 1, 5, 13, 512}
		for _, count := range counts {
			// Positive copy_from_user
			uvmFillSentinel(userPage0, 0x11)
			uvmFillSentinel(userPage1, 0x22)
			uvmPutWord(userPage0, crossOff, count)
			expected := make([]byte, count)
			for i := uint32(0); i < count; i++ {
				b := byte((i*17 + count + 3) & 0xFF)
				expected[i] = b
				addr := crossOff + 4 + i
				if addr < pageSize {
					userPage0[addr] = b
				} else {
					userPage1[addr-pageSize] = b
				}
			}

			uvmFillSentinel(kRegion, 0xCC)
			guardBeforeSnap := append([]byte(nil), kRegion[:kGuardBefore]...)
			afterSnap := append([]byte(nil), kRegion[kGuardBefore+count:]...)

			resFrom := env.copyFromUser(crossVA, kDstVA, count)
			if resFrom.w9 != count {
				t.Fatalf("copy_from_user count=%d: got %#x, want %d", count, resFrom.w9, count)
			}
			if !bytes.Equal(kDst[:count], expected) {
				t.Fatalf("copy_from_user count=%d: payload mismatch", count)
			}
			if !bytes.Equal(kRegion[:kGuardBefore], guardBeforeSnap) || !bytes.Equal(kRegion[kGuardBefore+count:], afterSnap) {
				t.Fatalf("copy_from_user count=%d: surrounding sentinel bytes modified", count)
			}

			// Positive copy_to_user (header word must stay intact at capacity)
			uvmFillSentinel(userPage0, 0x33)
			uvmFillSentinel(userPage1, 0x44)
			const capHeader = uvmMaxBuf
			uvmPutWord(userPage0, crossOff, capHeader)
			uvmFillSentinel(kRegion, 0xDD)
			for i := uint32(0); i < count; i++ {
				kDst[i] = byte((i*29 + count + 7) & 0xFF)
			}

			user0Before := append([]byte(nil), userPage0...)
			user1Before := append([]byte(nil), userPage1...)

			resTo := env.copyToUser(crossVA, kDstVA, count)
			if resTo.w9 != count {
				t.Fatalf("copy_to_user count=%d: got %#x, want %d", count, resTo.w9, count)
			}
			// Verify header +0 was NOT modified.
			if gotHdr := binary.LittleEndian.Uint32(userPage0[crossOff : crossOff+4]); gotHdr != capHeader {
				t.Fatalf("copy_to_user count=%d modified +0 header: got %d, want %d", count, gotHdr, capHeader)
			}
			// Verify exact payload and unchanged surrounding bytes across pages 0 and 1.
			for i := uint32(0); i < pageSize; i++ {
				if i >= crossOff+4 && i < crossOff+4+count {
					want := kDst[i-(crossOff+4)]
					if userPage0[i] != want {
						t.Fatalf("copy_to_user count=%d page0[%#x] = %#x, want %#x", count, i, userPage0[i], want)
					}
				} else if userPage0[i] != user0Before[i] {
					t.Fatalf("copy_to_user count=%d modified sentinel page0[%#x]", count, i)
				}
			}
			for i := uint32(0); i < pageSize; i++ {
				abs := pageSize + i
				if abs >= crossOff+4 && abs < crossOff+4+count {
					want := kDst[abs-(crossOff+4)]
					if userPage1[i] != want {
						t.Fatalf("copy_to_user count=%d page1[%#x] = %#x, want %#x", count, i, userPage1[i], want)
					}
				} else if userPage1[i] != user1Before[i] {
					t.Fatalf("copy_to_user count=%d modified sentinel page1[%#x]", count, i)
				}
			}
		}

		// Negative copy_from_user and copy_to_user cases: 0 bytes modified on error.
		uvmPutWord(userPage1, 0, 16)
		uvmPutWord(userPage1, 0x100, 513)
		uvmPutWord(userPage1, 0x200, 0)
		uvmPutWord(userPage1, 0x300, 512)
		uvmPutWord(env.f.m.memory[frameHigh:frameHigh+pageSize], 0xF00, 512)
		env.unmapUserPage(0, 2) // ensure page 2 unmapped for unmapped-middle & cross-process

		type negCase struct {
			name    string
			setup   func()
			userBuf uint32
			count   uint32
			want    uint32
		}
		negCases := []negCase{
			{
				name:    "misaligned",
				userBuf: 0x1001,
				count:   4,
				want:    uvmEinval,
			},
			{
				name:    "header-gt-512",
				userBuf: 0x1100,
				count:   4,
				want:    uvmEinval,
			},
			{
				name:    "count-gt-header",
				userBuf: 0x1000,
				count:   17,
				want:    uvmEinval,
			},
			{
				name:    "count-1-header-0",
				userBuf: 0x1200,
				count:   1,
				want:    uvmEinval,
			},
			{
				name:    "count-513-header-512",
				userBuf: 0x1300,
				count:   513,
				want:    uvmEinval,
			},
			{
				name:    "count-max-uint32",
				userBuf: 0x1300,
				count:   ^uint32(0),
				want:    uvmEinval,
			},
			{
				name:    "count-0-misaligned",
				userBuf: 0x1001,
				count:   0,
				want:    uvmEinval,
			},
			{
				name:    "count-0-unmapped",
				userBuf: 0x3000,
				count:   0,
				want:    uvmEfault,
			},
			{
				name:    "overflow-0xBFFFFF00+512",
				userBuf: 0xBFFFFF00,
				count:   512,
				want:    uvmEfault,
			},
			{
				name: "unmapped-middle",
				setup: func() {
					uvmPutWord(userPage1, 0xF00, 512)
				},
				userBuf: 0x1F00, // page 1 mapped, page 2 unmapped
				count:   512,
				want:    uvmEfault,
			},
			{
				name: "cross-process",
				setup: func() {
					pid0Page2 := env.allocFrame()
					env.mapUserPage(0, 2, pid0Page2)
					uvmPutWord(env.f.m.memory[pid0Page2:pid0Page2+pageSize], 0, 16)
					env.unmapUserPage(1, 2)
					env.setRunningPID(1)
				},
				userBuf: 0x2000,
				count:   8,
				want:    uvmEfault,
			},
		}

		for _, tc := range negCases {
			env.setRunningPID(0)
			if tc.setup != nil {
				tc.setup()
			}

			uvmFillSentinel(kRegion, 0xEE)
			kBefore := append([]byte(nil), kRegion...)
			resFrom := env.copyFromUser(tc.userBuf, kDstVA, tc.count)
			if resFrom.w9 != tc.want {
				t.Fatalf("%s copy_from_user: got %#x, want %#x", tc.name, resFrom.w9, tc.want)
			}
			if env.hasNonStackStore(resFrom.stores) || !bytes.Equal(kRegion, kBefore) {
				t.Fatalf("%s copy_from_user modified destination on error", tc.name)
			}

			u0Before := append([]byte(nil), userPage0...)
			u1Before := append([]byte(nil), userPage1...)
			resTo := env.copyToUser(tc.userBuf, kDstVA, tc.count)
			if resTo.w9 != tc.want {
				t.Fatalf("%s copy_to_user: got %#x, want %#x", tc.name, resTo.w9, tc.want)
			}
			if env.hasNonStackStore(resTo.stores) || !bytes.Equal(userPage0, u0Before) || !bytes.Equal(userPage1, u1Before) {
				t.Fatalf("%s copy_to_user modified user memory on error", tc.name)
			}
		}
	})
}
