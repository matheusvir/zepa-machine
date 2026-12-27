setup:
    STRD W0, #0x400C ; memory_size low addr

    MV UPTR, #0x4024    ; pcb_v low addr
    MV W1, #80           ; page_table offset

    ADD UPTR, UPTR, W1       ; UPTR = pcb_v[0].page_table address

    MV W1, #20
    MV W9, #1
    SHL W9, W9, W1           ; W9 = sets bit 20 (valid) to 1
    STORE W9, UPTR           ; identity mapping, allocates the first frame to the first page

    ; MV sign-extends: #0x9024 loads 0xFFFF9024 (-0x6FDC), so the high half is
    ; 0x3001, not 0x3000: 0x30010000 - 0x6FDC = 0x30009024. Do not "fix" it.
    MV W0, #0x3001
    MV W1, #16
    SHL W0, W0, W1

    MV W1, #0x9024
    ADD W0, W0, W1       ; W0 = 0x30009024 = kernel_page_table low first address

    MV W2, #0
    ADD KPTR, W0, W2     ; KPTR = 0x30009024 = kernel_page_table low first address

    MV W1, #1
    MV W2, #20
    SHL W1, W1, W2           ; W1 = 2^20, the size of the kernel page_table

    ADD W1, W1, W0           ; W1 = the end of the kernel page_table

    MV W2, #4                ; W2 = byte step
    MV W3, #1                ; W3 = one step
    setup_kernel_mapping_loop:
        CMP W0, W1
        BEQ setup_end_kernel_mapping

        STORE W9, W0      ; maps the high address page to the low frame
        ADD W0, W0, W2    ; W0 = next pte address
        ADD W9, W9, W3        ; W9 = next page frame id
        JUMP setup_kernel_mapping_loop


    setup_end_kernel_mapping:

    MV ESR, #32     ; enable MMU
    MV EPC, #4
    ADD EPC, EPC, PC ; EPC points to next instruction, since fetch already updates PC

    MRET

    ; now using virtual addresses

    MV W9, #3
    MV W1, #30
    SHL W9, W9, W1       ; W9 = 3GB mark
    
    MV W1, #4
    ADD W0, W9, W1       ; W0 = 3GB mark + 4 bytes
    ADD W0, W0, PC       ; W0 points to the instruction after the jump, but on high addresses
    JMPR W0

    ; now in high addresses
    MV W0 #0
    ADD W1, W9, UPTR   ; W1 = uptr virtual address
    STORE W0, W1       ; unmaps the identity, sets the pcb_v[0].page_table[0] to invalid

    ; MV sign-extends #0x9024 to 0xFFFF9024 (-0x6FDC), so the high half is
    ; 0x3011, not 0x3010: 0x30110000 - 0x6FDC = 0x30109024. Do not "fix" it.
    MV W0, #0x3011
    MV W1, #16
    SHL W0, W0, W1
    MV W1, #0x9024
    ADD W0, W0, W1     ; W0 = 0x30109024 = physical bitmap addr
    ADD W0, W0, W9     ; W0 = virtual bitmap addr

    MV W1, #1
    MV W2, #15
    SHL W1, W1, W2     ; W1 = 2^18 frames / 8 bits = 2^15 bytes of the bitmap to populate
    ADD W1, W1, W0     ; W1 = the end of the bitmap populate portion
    
    MV W2, #-1         ; W2 = all ones, to populate the bitmap
    MV W3, #4          ; byte step

    setup_populate_bitmap_loop:
        CMP W0, W1
        BEQ setup_end_populate_bitmap

        STORE W2, W0   ; populate the bitmap

        ADD W0, W0, W3 ; W0 goes to the next byte
        JUMP setup_populate_bitmap_loop
    
    setup_end_populate_bitmap:

    ; Console communication frame (F1-03 / INT-06 #48 §3.2):
    ;   Physical [0x3012A000, 0x3012B000), kernel VA 0xF012A000, size 0x1000.
    ;   CON_IN_HEAD=0x000, CON_IN_TAIL=0x004, CON_IN_FLAGS=0x008, CON_IN_BUF=0x010 (1024 B)
    ;   CON_OUT_HEAD=0x410, CON_OUT_TAIL=0x414, CON_OUT_FLAGS=0x418, CON_OUT_BUF=0x420 (1024 B)
    ;
    ; Mark frame 0x3012A in the F2-01 bitmap: word 0x3010F048, mask 0x00000400.
    ; MV sign-extends #0xF048 to 0xFFFFF048 (-0x0FB8), so high half is 0x3011:
    ; 0x30110000 - 0x0FB8 = 0x3010F048.
    MV W0, #0x3011
    MV W1, #16
    SHL W0, W0, W1
    MV W1, #0xF048
    ADD W0, W0, W1         ; W0 = 0x3010F048 = console bitmap word physical addr
    ADD W0, W0, W9         ; W0 = 0xF010F048 = console bitmap word virtual addr
    LOAD W2, W0
    MV W1, #0x0400         ; bit 10 = frame 0x3012A % 32
    OR W2, W2, W1
    STORE W2, W0

    ; Zero the six console header/counter words and the two reserved words (+0x00C, +0x41C)
    ; so both rings start empty and reserved slots match the signed #48 §3.2 layout.
    ; MV sign-extends #0xA000 to 0xFFFFA000 (-0x6000), so high half is 0x3013:
    ; 0x30130000 - 0x6000 = 0x3012A000.
    MV W0, #0x3013
    MV W1, #16
    SHL W0, W0, W1
    MV W1, #0xA000
    ADD W0, W0, W1         ; W0 = 0x3012A000 = console frame physical addr
    ADD W0, W0, W9         ; W0 = 0xF012A000 = console frame virtual addr
    MV W1, #0
    MV W2, #4
    STORE W1, W0           ; CON_IN_HEAD (+0x000) = 0
    ADD W3, W0, W2
    STORE W1, W3           ; CON_IN_TAIL (+0x004) = 0
    ADD W3, W3, W2
    STORE W1, W3           ; CON_IN_FLAGS (+0x008) = 0
    ADD W3, W3, W2
    STORE W1, W3           ; CON_IN_RESERVED (+0x00C) = 0
    MV W3, #0x410
    ADD W3, W0, W3
    STORE W1, W3           ; CON_OUT_HEAD (+0x410) = 0
    ADD W3, W3, W2
    STORE W1, W3           ; CON_OUT_TAIL (+0x414) = 0
    ADD W3, W3, W2
    STORE W1, W3           ; CON_OUT_FLAGS (+0x418) = 0
    ADD W3, W3, W2
    STORE W1, W3           ; CON_OUT_RESERVED (+0x41C) = 0

    MV W0, #-1
    MV W1, #0x4010
    ADD W1, W1, W9        ; W1 = running_pid virtual addr
    STORE W0, W1          ; running_pid = -1

    ; The kernel stack has its own reservation, physical [0x3FFC0000, 0x3FFD0000).
    ; Its top is a constant, independent of BUFFER_SIZE, so pushes never reach
    ; the control map, image window or transfer buffer above it.
    MV SP, #-3                     ; SP = 0xFFFFFFFD
    MV W0, #16
    SHL SP, SP, W0                 ; SP = 0xFFFD0000 = kernel stack top (physical 0x3FFD0000)
    MV W0, #0x4018
    ADD W0, W0, W9                 ; W0 = kernel_stack_pointer virtual addr
    STORE SP, W0                   ; sets kernel_stack_pointer

    ; Publish readiness in the F2-01 control status record at control +0x100
    ; (physical 0x3FFD0100, virtual 0xFFFD0100): version 1, phase ready (1), and
    ; then ready = 1. Ready is the last store of setup: every kernel structure
    ; above is final, and nothing is stored between it and the MRET below.
    ; Setup does not read or write the host bootstrap or any other record.
    MV W0, #0x3FFD
    MV W1, #16
    SHL W0, W0, W1                 ; W0 = 0x3FFD0000 = control region physical addr
    MV W1, #0x0100
    ADD W0, W0, W1                 ; W0 = 0x3FFD0100 = status record physical addr
    ADD W0, W0, W9                 ; W0 = 0xFFFD0100 = status record virtual addr
    MV W1, #1
    MV W2, #4
    STORE W1, W0                   ; status.version = 1
    ADD W0, W0, W2
    STORE W1, W0                   ; status.phase = 1 (ready)
    ADD W0, W0, W2
    STORE W1, W0                   ; status.ready = 1, the final setup store

    MV W0, #8       ; 2 instructions offset

    MV ESR, #48     ; enable interruptions and mmu
    ADD EPC, PC, W0 ; the infinite loop below
    ADD ESA, PC, W0 ; the exception_supervisor initial address
    
    MRET ; go to infinite loop, waiting for program inputs

JUMP #0

exception_supervisor:
    ; store w0 and w1 in scratch_space

    MV K0 #3
    MV K1 #30
    SHL K1 K0 K1          ; K1 = 3 << 30 = 3GB

    MV K0 #0x401C
    ADD K1 K1 K0 ; k1 points to scratch_space_0
    STORE W0 K1 ; saves w0 in scratch_space_0

    MV W0 #4
    ADD K1 K1 W0 ; k1 points to scratch_space_1
    STORE W1 K1 ; saves w1 in scratch_space_1

    MV W0 #0
    CMP ECR W0 ; if ECR = 0 (clock interruption)
    BEQ clock_int

    MV W0 #3
    MV W1 #30
    SHL K0 W0 W1 ; K0 = 3GB

    MV W1 #0x4010 ; 
    ADD W1 K0 W1 ;
    LOAD W1 W1 ; w1 = running_pid 

    MV W0 #-1

    CMP W0 W1
    BEQ jumpToHandler


    MV W0 #3
    MV K1 #20
    SHL W0 W0 K1          ; W0 = 3 << 20 = 0x300000 (3MB)
    MV K1 #0x50
    ADD W0 W0 K1          ; W0 = 0x300050 = 3145808 (3MB + 80)
    MUL W1 W1 W0 ; W1 = RUNNING_PID * pcb_size

    MV W0 #0x4024 ; 
    ADD W0 K0 W0 ; w0 = pcb_v_addr
    ADD W0 W0 W1 ; W0 = pcb[RUNNING_PID] address

    MV W1 #28
    ADD W0 W0 W1 ;  W0 = pcb[RUNNING_PID].w2 address

    MV W1 #4 ; uses W1 to jump to next register address
    ; save registers

    STORE W2 W0
    ADD W0 W1 W0

    STORE W3 W0
    ADD W0 W1 W0

    STORE W4 W0
    ADD W0 W1 W0

    STORE W5 W0
    ADD W0 W1 W0

    STORE W6 W0
    ADD W0 W1 W0

    STORE W7 W0
    ADD W0 W1 W0

    STORE W8 W0
    ADD W0 W1 W0

    STORE W9 W0
    ADD W0 W1 W0

    STORE EPC W0
    ADD W0 W1 W0

    STORE SP W0
    ADD W0 W1 W0

    STORE ESR W0
  
    MV W3 #48
    SUB W0 W0 W3 ; w0 points to pcb[RUNNING_PID].w0

    MV W2 #0x401C
    ADD W2 W2 K0          ; w2 = 3GB + 0x401C = scratch_space_0
    LOAD W2 W2            ; w2 = w0 salvo
    STORE W2 W0           ; pcb[running_pid].w0 = w0

    MV W8 #4
    ADD W0 W0 W8 ; w0 points to pcb[RUNNING_PID].w1

    MV W2 #0x4020
    ADD W2 W2 K0          ; w2 = 3GB + 0x4020 = scratch_space_1
    LOAD W2 W2            ; w2 = w1 salvo
    STORE W2 W0           ; pcb[running_pid].w1 = w1

    jumpToHandler:
        MV W0 #1
        MV W1 #1 

        CMP ECR W0
        BEQ input_int

        ADD W0 W0 W1

        CMP ECR W0
        BEQ kill_int

        ADD W0 W0 W1 
        
        CMP ECR W0
        BEQ syscall_int

        ADD W0 W0 W1 
        
        CMP ECR W0
        BEQ fault_int    

        ADD W0 W0 W1

        CMP ECR W0
        BEQ page_fault_exc

        JUMP console_dispatch
; INTERRUPTIONS


clock_int:
  MV K0, #3
  MV K1, #30
  SHL K0, K0, K1                    ; K0 = 3GB kernel offset

  MV K1, #0x4014
  ADD K1, K1, K0                     ; k1 = clock_interrupt_count address
  LOAD W0, K1                        ; w0 = clock_interrupt_count

  MV W1, #1
  ADD W0, W0, W1                    ; clock_interrupt_count += 1

  MV W1, #0x4004
  ADD W1, W1, K0      ; W1 = time_slice address
  LOAD W1, W1         ; W1 = time_slice 
  CMP W0, W1
  BEQ clock_reset                   ; if clock_interrupt_count == TIME_SLICE, reset and check running


    STORE W0, K1              ; clock_interrupt_count
  clock_return:
    MV W0, #0x401C
    ADD W0, W0, K0            ; W0 = scratch_space_0 addr
    LOAD W0, W0               ; scratch_space_0

    MV W1, #0x4020
    ADD W1, W1, K0            ; W1 = scratch_space_0 addr
    LOAD W1, W1               ; scratch_space_1
    MRET

  clock_reset:
    MV W0, #0
    STORE W0, K1       ; clock_interrupt_count = 0

  MV K1, #0x4010
  ADD K1, K1, K0       ; K1 = running_pid addr

  LOAD W0, K1          ; running_pid
  MV W1, #-1
  CMP W0, W1
  BEQ clock_return                   ; if running_pid == -1, clock_return

  ; saving registers
  MV W0, #0x30
  MV W1, #16
  SHL W0, W0, W1
  MV W1, #0x50
  ADD W0, W0, W1      ; W0 = pcb_size
  LOAD W1, K1         ; running_pid    
  MUL W1, W0, W1      ; W1 = running_pid * pcb_size
  
  MV W0, #0x4024
  ADD W0, W0, K0      ; W0 = pcb_v address
  
  ADD W1, W0, W1      ; W1 = pcb_v[running_pid] initial address

  MV W0, #68
  ADD W1, W0, W1
  STORE ESR, W1                   ; saving SR

  MV W0, #4
  SUB W1, W1, W0
  STORE SP, W1                    ; saving SP

  SUB W1, W1, W0
  STORE EPC, W1                   ; saving PC

  SUB W1, W1, W0
  STORE W9, W1                    ; saving W9

  SUB W1, W1, W0
  STORE W8, W1                    ; saving W8

  SUB W1, W1, W0
  STORE W7, W1                    ; saving W7
  
  SUB W1, W1, W0
  STORE W6, W1                    ; saving W6
  
  SUB W1, W1, W0
  STORE W5, W1                    ; saving W5

  SUB W1, W1, W0
  STORE W4, W1                    ; saving W4

  SUB W1, W1, W0
  STORE W3, W1                    ; saving W3

  SUB W1, W1, W0
  STORE W2, W1                    ; saving W2

  MV W3, #0x4020
  ADD W3, W3, K0           ; W3 = scratch_space_1 address
  LOAD W3, W3              ; W3 = scratch_space_1
  SUB W1, W1, W0
  STORE W3, W1                    ; saving W1

  MV W3, #0x401C
  ADD W3, W3, K0           ; W3 = scratch_space_0 address
  LOAD W3, W3              ; W3 = scratch_space_0
  SUB W1, W1, W0
  STORE W3, W1                    ; saving W0

  JUMP schedule


input_int:
    ; K0 = kernel boundary = 0xC0000000
    MV K0, #0xC000
    MV W0, #16
    SHL K0, K0, W0

    ; F2-15: a pending typed RequestInit uses the same exception entry, but
    ; does not read or overwrite the legacy transfer buffer.
    MV W0, #0xFFFD
    MV W1, #16
    SHL W0, W0, W1                 ; W0 = control map virtual base
    MV W1, #0x140
    ADD W0, W0, W1                 ; W0 = request record
    MV W1, #0x10
    ADD W1, W0, W1
    LOAD W2, W1                    ; W2 = request.valid_token
    MV W1, #0x14
    ADD W1, W0, W1
    LOAD W3, W1                    ; W3 = request.ack_token
    CMP W2, W3
    BEQ input_legacy
    LOAD W1, W0                    ; W1 = request.kind
    MV W2, #2                      ; RequestInit
    CMP W1, W2
    BEQ init_int

    input_legacy:
    ; Get buffer_input_size from buffer
    ; BUFFER_START = VIRTUAL_MEMORY_LIMIT - BUFFER_SIZE
    MV W3, #0                      ; W3 = VIRTUAL_MEMORY_LIMIT

    MV W2, #0x4008
    ADD W2, K0, W2
    LOAD W2, W2                      ; W2 = BUFFER_SIZE

    SUB W3, W3, W2                   ; W3 = BUFFER_START address
    LOAD W3, W3                      ; W3 = buffer_input_size (first 4 bytes of buffer)

    ; Save buffer_input_size to scratch_space_0 for later use
    MV W1, #0x401C
    ADD W1, K0, W1
    STORE W3, W1                     ; scratch_space_0 = buffer_input_size

    ; Search for a free PCB slot
    ; for pid in range(0, MAX_PROCESSES)
    MV W4, #0                        ; W4 = pid = 0
    MV W5, #0x4000
    ADD W5, K0, W5
    LOAD W5, W5                      ; W5 = MAX_PROCESSES

    input_loop:
        CMP W4, W5
        BEQ input_end                ; No free slot found

        ; W0 = pcb_size (0x00300050)
        MV W0, #0x30
        MV W1, #16
        SHL W0, W0, W1
        MV W1, #0x50
        ADD W0, W0, W1

        ; Compute &pcb_v[pid]
        MUL W1, W4, W0               ; W1 = pid * pcb_size
        MV W8, #0x4024
        ADD W0, K0, W8               ; W0 = 0xC0004024 (pcb_v virtual base address)
        ADD W0, W0, W1               ; W0 = &pcb_v[pid] (virtual address)

        ; Read flags at offset 72
        MV W1, #72
        ADD W8, W0, W1               ; W8 = &pcb_v[pid].flags
        LDB W6, W8                   ; W6 = flags byte

        ; Check is_mapped (bit 0)
        MV W1, #1
        AND W6, W6, W1               ; isolate bit 0
        MV W1, #0
        CMP W6, W1
        BGT next_input_iteration     ; is_mapped == 1, try next pid

        ; Found free slot - Initialize PCB
        ; W0 = &pcb_v[pid], W4 = pid, W8 = &flags

        ; flags = 0b00001001 = 9 (is_mapped=1, scheduler_state=ready)
        MV W6, #9
        STRB W6, W8                  ; pcb_v[pid].flags = 9

        MV W7, #-1                   ; W7 = -1 for parent, child, siblings, status_addr

        ; parent_pid = -1 (offset 0)
        STORE W7, W0

        ; child = -1 (offset 4)
        MV W1, #4
        ADD W8, W0, W1
        STORE W7, W8

        ; prev_sibling = -1 (offset 8)
        MV W1, #8
        ADD W8, W0, W1
        STORE W7, W8

        ; next_sibling = -1 (offset 12)
        MV W1, #12
        ADD W8, W0, W1
        STORE W7, W8

        ; status_addr = -1 (offset 16)
        MV W1, #16
        ADD W8, W0, W1
        STORE W7, W8

        ; pages_used = 0 (offset 76)
        MV W7, #0
        MV W1, #76
        ADD W8, W0, W1
        STORE W7, W8

        ; Initialize registers to 0
        MV W7, #0

        MV W1, #20
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W0 = 0

        MV W1, #24
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W1 = 0

        MV W1, #28
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W2 = 0

        MV W1, #32
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W3 = 0

        MV W1, #36
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W4 = 0

        MV W1, #40
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W5 = 0

        MV W1, #44
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W6 = 0

        MV W1, #48
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W7 = 0

        MV W1, #52
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W8 = 0

        MV W1, #56
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.W9 = 0

        MV W1, #60
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.PC = 0

        ; SP = 3GB = 0xC0000000 (offset 64)
        MV W7, #3
        MV W1, #1024
        MUL W7, W7, W1
        MUL W7, W7, W1
        MUL W7, W7, W1        ; W7 = 3GB = 0xC0000000

        MV W1, #64
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.SP = 3GB

        ; SR = 56 (offset 68)
        MV W7, #56
        MV W1, #68
        ADD W8, W0, W1
        STORE W7, W8          ; pcb.SR = 56

        ; Set UPTR to page table of new process

        MV W1, #80
        ADD W1, W0, W1                 ; W1 = virtual address of page table
        SUB UPTR, W1, K0               ; UPTR = physical address of page table

        ; Map pages for the program code

        MV W3, #0x401C
        ADD W3, K0, W3
        LOAD W3, W3                    ; W3 = buffer_input_size

        MV W2, #4095
        ADD W3, W3, W2                 ; W3 = buffer_input_size + 4095
        MV W2, #4096
        UDIV W3, W3, W2                ; W3 = num_pages = ceil(buffer_input_size / 4096)

        ; Save pcb_v[pid] base (W0) and pid (W4) to kernel stack
        MV W1, #0x4018
        ADD W1, K0, W1
        LOAD SP, W1                    ; SP = kernel_stack_pointer
        MV W1, #4
        SUB SP, SP, W1
        STORE W0, SP                   ; push pcb_v[pid] base
        SUB SP, SP, W1
        STORE W4, SP                   ; push pid

        MV W2, #0                      ; W2 = page_id = 0

    input_map_loop:
        CMP W2, W3
        BEQ input_map_done             ; All pages mapped successfully

        ; Push page_id (W2) and num_pages (W3) before map_page call
        MV W1, #4
        SUB SP, SP, W1
        STORE W3, SP                   ; push num_pages
        SUB SP, SP, W1
        STORE W2, SP                   ; push page_id

        ; Setup map_page call: W9 = page_id, W8 = return address
        MV W1, #0
        ADD W9, W2, W1                 ; W9 = page_id

        MV W1, #4
        ADD W8, PC, W1                 ; W8 = return address
        JUMP map_page

    input_map_return:
        ; Pop page_id and num_pages
        MV W1, #4
        LOAD W2, SP                    ; W2 = page_id
        ADD SP, SP, W1
        LOAD W3, SP                    ; W3 = num_pages
        ADD SP, SP, W1

        ; Check map_page result (W9: 0=success, 1=no free frame)
        MV W1, #0
        CMP W9, W1
        BEQ input_map_ok

        ; ===== MAP FAILED: kill(pid) with exit code 3 =====
        MV W1, #4
        LOAD W4, SP                    ; W4 = pid
        ADD SP, SP, W1
        LOAD W0, SP                    ; W0 = pcb_v[pid] base
        ADD SP, SP, W1

        ; pcb_v[pid].W9 = 3 (page fault exit code)
        MV W1, #56
        ADD W0, W0, W1
        MV W1, #3
        STORE W1, W0                   ; pcb_v[pid].W9 = 3

        MV W1, #0
        ADD W9, W4, W1                 ; W9 = pid
        JUMP kill

    input_map_ok:
        MV W1, #1
        ADD W2, W2, W1
        JUMP input_map_loop

    input_map_done:
        MV W1, #4
        LOAD W4, SP                    ; W4 = pid
        ADD SP, SP, W1
        LOAD W0, SP                    ; W0 = pcb_v[pid] base
        ADD SP, SP, W1

        ; Copy buffer content to user virtual memory
        MV W3, #0                    ; W3 = virtual_memory_limit

        MV W2, #0x4008
        ADD W2, K0, W2
        LOAD W2, W2                    ; W2 = BUFFER_SIZE

        SUB W3, W3, W2                 ; W3 = BUFFER_START
        MV W2, #4
        ADD W3, W3, W2                 ; W3 = buffer data start (skip size word)

        MV W6, #0x401C
        ADD W6, K0, W6
        LOAD W6, W6                    ; W6 = buffer_input_size
        MV W8, #0                      ; W8 = index = 0 (user virtual address)
        MV W2, #4                      ; W2 = step

    input_copy_loop:
        CMP W8, W6
        BEQ input_copy_end
        BGT input_copy_end

        ADD W7, W3, W8                 ; W7 = buffer_data_start + index
        LOAD W5, W7                    ; W5 = buffer[index]

        STORE W5, W8                   ; memory[user_virtual_addr] = W5

        ADD W8, W8, W2                 ; index += 4
        JUMP input_copy_loop

    input_copy_end:
        ; W8 = buffer_input_size
        ; Pad memory with zeros until the end of the 4KB boundary.

        MV W5, #4095
        AND W5, W8, W5                 ; W5 = W8 % 4096 (bytes used in last page)
        
        MV W6, #0
        CMP W5, W6
        BEQ input_schedule             ; If aligned to 4096, no padding

        MV W6, #4096
        SUB W6, W6, W5                 ; W6 = remaining bytes to zero out
        ADD W6, W8, W6                 ; W6 = exact virtual address where padding stops
        
        MV W5, #0                      ; W5 = 0 (Data to write)
        MV W2, #4                      ; Step

    input_pad_loop:
        CMP W8, W6
        BGT input_schedule
        BEQ input_schedule

        STORE W5, W8                   ; memory[user_virtual_addr] = 0
        ADD W8, W8, W2
        JUMP input_pad_loop

    input_schedule:
        JUMP schedule

    next_input_iteration:
        MV W2, #1
        ADD W4, W4, W2                 ; pid++
        JUMP input_loop

    input_end:
        JUMP schedule


; F2-15: create the root intermediate process for a typed RequestInit.
; The PCB stays unmapped/unready until its page table is clean, its bootstrap
; page is zeroed and copied, and its initial context is complete.
init_int:
    ; Use the reserved kernel stack. Locals at SP+0..20:
    ;   PCB base, bootstrap length, failure reason, PID, ImageID, RequestID.
    MV W0, #0x4018
    ADD W0, K0, W0
    LOAD SP, W0
    MV W1, #4
    MV W0, #0xFFFD
    MV W2, #16
    SHL W0, W0, W2
    MV W2, #0x140
    ADD W0, W0, W2                 ; W0 = request record

    MV W2, #0x18
    ADD W3, W0, W2
    LOAD W3, W3                     ; W3 = RequestID
    SUB SP, SP, W1
    STORE W3, SP                    ; local RequestID
    MV W2, #4
    ADD W3, W0, W2
    LOAD W3, W3                     ; W3 = ImageID
    SUB SP, SP, W1
    STORE W3, SP                    ; local ImageID
    MV W3, #-1
    SUB SP, SP, W1
    STORE W3, SP                    ; local PID = none
    MV W3, #0
    SUB SP, SP, W1
    STORE W3, SP                    ; local failure reason
    SUB SP, SP, W1
    STORE W3, SP                    ; local bootstrap length
    SUB SP, SP, W1
    STORE W3, SP                    ; local PCB base

    ; Consume the request mailbox only after reading its full-width identity.
    MV W2, #0x10
    ADD W3, W0, W2
    LOAD W3, W3                     ; W3 = valid token
    MV W2, #0x14
    ADD W4, W0, W2
    LOAD W6, W4                     ; W6 = ack token, W4 = ack address
    MV W2, #0
    CMP W3, W2
    BEQ init_bad_request
    CMP W3, W6
    BEQ init_bad_request
    STORE W3, W4                    ; acknowledge accepted request

    ; Request v1 requires PID, flags and reserved words to be zero.
    MV W2, #8
    ADD W4, W0, W2
    LOAD W4, W4
    MV W2, #0
    CMP W4, W2
    BEQ #2
    JUMP init_bad_request
    MV W2, #0x0C
    ADD W4, W0, W2
    LOAD W4, W4
    MV W2, #0
    CMP W4, W2
    BEQ #2
    JUMP init_bad_request
    MV W2, #0x1C
    ADD W4, W0, W2
    LOAD W4, W4
    MV W2, #0
    CMP W4, W2
    BEQ #2
    JUMP init_bad_request
    MV W2, #20
    ADD W4, SP, W2
    LOAD W4, W4                     ; RequestID must identify a transaction
    MV W2, #0
    CMP W4, W2
    BGT #2
    JUMP init_bad_request

    ; PhaseInitializing blocks admission until the terminal record is published.
    MV W0, #0xFFFD
    MV W2, #16
    SHL W0, W0, W2
    MV W2, #0x104
    ADD W0, W0, W2
    MV W2, #3
    STORE W2, W0

    ; image_validate checks host/kernel readiness, the descriptor and the
    ; complete image mapping. It does not copy the image into this process.
    MV W2, #16
    ADD W9, SP, W2
    LOAD W9, W9                     ; W9 = full ImageID
    MV W2, #4
    ADD W8, PC, W2
    JUMP image_validate
    init_image_validate_return:
    MV W2, #0
    CMP W9, W2
    BEQ init_validate_bootstrap
    JUMP init_failure               ; W9 is a DiagnosticReason

    init_validate_bootstrap:
    ; Validate the F2-16 executable bootstrap metadata before reading its bytes.
    MV W0, #0xFFFD
    MV W2, #16
    SHL W0, W0, W2                  ; W0 = control map virtual base
    MV W2, #8
    ADD W3, W0, W2
    LOAD W3, W3                     ; capabilities must be zero in v1
    MV W2, #0
    CMP W3, W2
    BEQ init_bootstrap_control_base
    MV W9, #5
    JUMP init_failure

    init_bootstrap_control_base:
    MV W2, #0x10
    ADD W3, W0, W2
    LOAD W3, W3
    MV W2, #0x3FFD
    MV W4, #16
    SHL W2, W2, W4
    CMP W3, W2
    BEQ init_bootstrap_image_base
    MV W9, #5
    JUMP init_failure

    init_bootstrap_image_base:
    MV W2, #0x14
    ADD W3, W0, W2
    LOAD W3, W3
    MV W2, #0x3FFE
    MV W4, #16
    SHL W2, W2, W4
    CMP W3, W2
    BEQ init_bootstrap_buffer_base
    MV W9, #5
    JUMP init_failure

    init_bootstrap_buffer_base:
    MV W2, #0x18
    ADD W3, W0, W2
    LOAD W3, W3
    MV W2, #0x3FFF
    MV W4, #16
    SHL W2, W2, W4
    CMP W3, W2
    BEQ init_bootstrap_length
    MV W9, #5
    JUMP init_failure

    init_bootstrap_length:
    MV W2, #0x1C
    ADD W3, W0, W2
    LOAD W3, W3                     ; W3 = executable bootstrap length
    MV W2, #0
    CMP W3, W2
    BEQ init_invalid_bootstrap
    MV W2, #256
    CMP W3, W2
    BGT init_invalid_bootstrap
    MV W2, #3
    AND W4, W3, W2
    MV W2, #0
    CMP W4, W2
    BEQ init_bootstrap_length_valid

    init_invalid_bootstrap:
    MV W9, #5
    JUMP init_failure

    init_bootstrap_length_valid:
    MV W2, #4
    ADD W2, SP, W2
    STORE W3, W2                    ; save length across PCB search/helpers

    ; MAX_PROCESSES is bounded by the fixed PCB vector.
    MV W5, #0x4000
    ADD W5, K0, W5
    LOAD W5, W5
    MV W6, #256
    CMP W5, W6
    BGT init_invalid_layout
    MV W6, #0
    CMP W5, W6
    BGT init_find_pcb
    MV W9, #4
    JUMP init_failure               ; no PCB slots configured

    init_find_pcb:
    MV W4, #0                       ; PID
    init_find_pcb_loop:
    CMP W4, W5
    BLT init_check_pcb
    MV W9, #4
    JUMP init_failure               ; no free PCB

    init_check_pcb:
    MV W1, #0x30
    MV W2, #16
    SHL W1, W1, W2
    MV W2, #0x50
    ADD W1, W1, W2                 ; W1 = PCB stride
    MUL W2, W4, W1
    MV W1, #0x4024
    ADD W7, K0, W1
    ADD W7, W7, W2                 ; W7 = pcb_v[pid]
    MV W1, #72
    ADD W6, W7, W1
    LDB W6, W6
    MV W1, #1
    AND W6, W6, W1
    MV W1, #0
    CMP W6, W1
    BEQ init_reserve_pcb
    MV W1, #1
    ADD W4, W4, W1
    JUMP init_find_pcb_loop

    init_reserve_pcb:
    MV W1, #12
    ADD W2, SP, W1
    STORE W4, W2                    ; save PID
    STORE W7, SP                    ; save PCB base

    ; Reuse the kernel's checked release path to remove any residual user PTEs.
    MV W1, #80
    ADD W6, W7, W1
    MV W1, #4
    ADD W8, PC, W1
    JUMP page_release
    init_page_release_return:
    MV W1, #0
    CMP W9, W1
    BEQ init_prepare_pcb
    JUMP init_invalid_layout

    init_invalid_layout:
    MV W9, #5
    JUMP init_failure

    init_prepare_pcb:
    LOAD W7, SP                     ; W7 = reserved PCB base
    MV W0, #-1
    STORE W0, W7                    ; parent_pid = -1
    MV W1, #4
    ADD W2, W7, W1
    STORE W0, W2                    ; child = -1
    MV W1, #8
    ADD W2, W7, W1
    STORE W0, W2                    ; previous sibling = -1
    MV W1, #12
    ADD W2, W7, W1
    STORE W0, W2                    ; next sibling = -1
    MV W1, #16
    ADD W2, W7, W1
    STORE W0, W2                    ; status address = -1

    ; Reset all ten saved registers. W8 is filled with ImageID below.
    MV W0, #20
    ADD W0, W7, W0
    MV W1, #0
    MV W2, #10
    init_zero_registers:
    STORE W1, W0
    MV W3, #4
    ADD W0, W0, W3
    MV W3, #1
    SUB W2, W2, W3
    MV W3, #0
    CMP W2, W3
    BGT init_zero_registers

    MV W1, #16
    ADD W2, SP, W1
    LOAD W2, W2                     ; W2 = ImageID
    MV W1, #52
    ADD W0, W7, W1
    STORE W2, W0                    ; initial W8 = complete ImageID
    MV W1, #60
    ADD W0, W7, W1
    MV W2, #0
    STORE W2, W0                    ; PC = 0
    MV W2, #0xC000
    MV W3, #16
    SHL W2, W2, W3
    MV W1, #64
    ADD W0, W7, W1
    STORE W2, W0                    ; SP = user memory limit
    MV W2, #56
    MV W1, #68
    ADD W0, W7, W1
    STORE W2, W0                    ; SR = user + interrupts + MMU
    MV W1, #76
    ADD W0, W7, W1
    MV W2, #0
    STORE W2, W0                    ; pages_used = 0 after page_release

    ; Set UPTR to this PCB's page table, then allocate user page zero.
    MV W1, #80
    ADD W2, W7, W1
    SUB UPTR, W2, K0
    MV W9, #0
    MV W1, #4
    ADD W8, PC, W1
    JUMP map_page
    init_map_page_return:
    MV W1, #0
    CMP W9, W1
    BEQ init_zero_user_page
    MV W9, #3
    JUMP init_failure               ; no free frames

    init_zero_user_page:
    MV W0, #0
    MV W1, #4096
    MV W2, #4
    MV W3, #0
    init_zero_user_page_loop:
    STORE W3, W0
    ADD W0, W0, W2
    CMP W0, W1
    BLT init_zero_user_page_loop

    ; Copy only the F2-16 bootstrap bytes from control+0x200. The destination
    ; is virtual page zero through UPTR; the image window and transfer buffer
    ; are never used as this copy's source or destination.
    MV W0, #0                       ; destination offset
    MV W1, #4
    ADD W2, SP, W1
    LOAD W1, W2                     ; bootstrap length
    MV W2, #0xFFFD
    MV W3, #16
    SHL W2, W2, W3
    MV W3, #0x200
    ADD W2, W2, W3                  ; source = control+0x200
    MV W3, #4
    init_copy_bootstrap_loop:
    CMP W0, W1
    BEQ init_bootstrap_copied
    LOAD W4, W2
    STORE W4, W0
    ADD W0, W0, W3
    ADD W2, W2, W3
    JUMP init_copy_bootstrap_loop

    init_bootstrap_copied:
    ; Final publication point: the PCB becomes visible to schedule only now.
    LOAD W7, SP
    MV W0, #9
    MV W1, #72
    ADD W1, W7, W1
    STRB W0, W1                    ; mapped + ready, last PCB state store
    MV W0, #0xFFFD
    MV W2, #16
    SHL W0, W0, W2
    MV W2, #0x104
    ADD W0, W0, W2
    MV W2, #1
    STORE W2, W0                   ; PhaseReady

    ; Publish init-created event before the terminal result.
    MV W5, #1
    MV W1, #12
    ADD W0, SP, W1
    LOAD W0, W0                    ; PID
    MV W1, #16
    ADD W2, SP, W1
    LOAD W1, W2                    ; ImageID
    MV W2, #0                      ; reason
    MV W3, #20
    ADD W4, SP, W3
    LOAD W3, W4                    ; RequestID
    MV W6, #0xFFFD
    MV W4, #16
    SHL W6, W6, W4
    MV W4, #0x180
    ADD W7, W6, W4
    MV W4, #4
    ADD W8, PC, W4
    JUMP event_publish
    init_success_event_return:

    MV W5, #3                      ; ResultInitCreated
    MV W1, #12
    ADD W0, SP, W1
    LOAD W0, W0                    ; PID
    MV W1, #16
    ADD W2, SP, W1
    LOAD W1, W2                    ; ImageID
    MV W2, #0                      ; reason
    MV W3, #20
    ADD W4, SP, W3
    LOAD W3, W4                    ; RequestID
    MV W4, #0                      ; termination code
    MV W6, #0xFFFD
    MV W9, #16
    SHL W6, W6, W9
    MV W9, #0x160
    ADD W7, W6, W9
    MV W9, #4
    ADD W8, PC, W9
    JUMP result_publish
    init_success_result_return:
    JUMP init_schedule

    init_bad_request:
    ; Release even a malformed pending publication so the request slot cannot
    ; remain wedged. Result/event identify the transaction, never a PID.
    MV W2, #0x14
    ADD W4, W0, W2
    STORE W3, W4
    MV W9, #5
    JUMP init_failure

    init_failure:
    MV W1, #8
    ADD W2, SP, W1
    STORE W9, W2                    ; save DiagnosticReason
    MV W0, #0xFFFD
    MV W2, #16
    SHL W0, W0, W2
    MV W2, #0x104
    ADD W0, W0, W2
    MV W2, #1
    STORE W2, W0                    ; restore PhaseReady

    MV W5, #2                      ; EventInitFailed
    MV W0, #-1                      ; no process was published
    MV W1, #16
    ADD W2, SP, W1
    LOAD W1, W2                    ; ImageID
    MV W2, #8
    ADD W3, SP, W2
    LOAD W2, W3                    ; reason
    MV W3, #20
    ADD W4, SP, W3
    LOAD W3, W4                    ; RequestID
    MV W6, #0xFFFD
    MV W4, #16
    SHL W6, W6, W4
    MV W4, #0x180
    ADD W7, W6, W4
    MV W4, #4
    ADD W8, PC, W4
    JUMP event_publish
    init_failure_event_return:

    MV W5, #4                      ; ResultInitFailed
    MV W0, #-1
    MV W1, #16
    ADD W2, SP, W1
    LOAD W1, W2                    ; ImageID
    MV W2, #8
    ADD W3, SP, W2
    LOAD W2, W3                    ; reason
    MV W3, #20
    ADD W4, SP, W3
    LOAD W3, W4                    ; RequestID
    MV W4, #0                      ; no process termination code
    MV W6, #0xFFFD
    MV W9, #16
    SHL W6, W6, W9
    MV W9, #0x160
    ADD W7, W6, W9
    MV W9, #4
    ADD W8, PC, W9
    JUMP result_publish
    init_failure_result_return:

    init_schedule:
    ; Restore the stack top for the next exception before entering the scheduler.
    MV W0, #0x4018
    ADD W0, K0, W0
    LOAD SP, W0
    JUMP schedule


kill_int:
    MV K0, #3
    MV K1, #30
    SHL K0, K0, K1  ; K0 = 3GB kernel offset

    ; Obtém o início do buffer
    MV W9, #0       ; W9 = virtual_memory_limit

    MV W7, #0x4008  ; #0x4008 BUFFER_SIZE
    ADD W7, W7, K0  ; W7 = buffer_size virtual address
    LOAD W7, W7     ; W7 = buffer_Size
    SUB W9, W9, W7  ; W9 = buffer address

    ; +0 = tamanho
    ; +4 = PID
    MV  W6, #4
    ADD W9, W9, W6
    LOAD W9, W9

    MV W1, #0x4000 ; MAX_PROCESSES (verifica pid)
    ADD W1, W1, K0 ; W1 = max_processes virtual addr
    LOAD W1, W1    ; W1 = max_processes

    CMP W9, W1
    BGT not_valid
    BEQ not_valid

    ; PCB_SIZE = 0x00300050
    MV  W2, #0x30
    MV  W0, #16
    SHL W2, W2, W0

    MV  W0, #0x50
    ADD W2, W2, W0

    ; &pcb_v[pid]
    MUL W3, W9, W2

    MV  W4, #0x4024 ; #0x4024 pcb_vector physical address
    ADD W4, W4, K0  ; W4 = pcb_vector virtual address
    ADD W3, W3, W4

    ; flags no offset 72
    MV  W5, #72
    ADD W5, W3, W5
    LDB W6, W5

    ; is_mapped
    MV  W8, #1
    AND W7, W6, W8

    MV  W0, #0
    CMP W7, W0
    BEQ not_valid

    ; is_zombie
    MV  W8, #2
    AND W7, W6, W8

    CMP W7, W8
    BEQ not_valid

    ; pcb_v[pid].w9 = 2
    MV  W5, #56
    ADD W5, W3, W5

    MV  W6, #2
    STORE W6, W5

    ; W9 continua contendo o PID
    JUMP kill

not_valid:
    JUMP schedule

syscall_int:
    ; K0 = kernel boundary = 0xC0000000
    MV K0, #0xC000
    MV W1, #16
    SHL K0, K0, W1

    MV W1, #0
    CMP W9, W1
    BEQ fork

    MV W1, #1
    CMP W9, W1
    BEQ wait

    MV W1, #2
    CMP W9, W1
    BEQ exit

    MV W1, #3
    CMP W9, W1
    BEQ getPID

    MV W1, #4
    CMP W9, W1
    BEQ rele

    MV W1, #5
    CMP W9, W1
    BEQ exec

    MV W1, #6
    CMP W9, W1
    BEQ console_read_handler

    MV W1, #7
    CMP W9, W1
    BEQ console_write_handler

syscall_invalid_return:
    ; Invalid Syscall: pcb_v[running_pid].w9 = -1
    MV W0, #0x30
    MV W1, #16
    SHL W0, W0, W1
    
    MV W1, #0x50
    ADD W0, W0, W1              ; W0 = pcb_size (0x300050)
    
    MV W8, #0x4010
    ADD W8, K0, W8              ; W8 = 0xC0004010 (&running_pid)
    LOAD W1, W8                 ; W1 = running_pid
    MUL W1, W1, W0              ; W1 = running_pid * pcb_size

    MV W8, #0x4024
    ADD W0, K0, W8              ; W0 = 0xC0004024 (pcb_v base address)
    ADD W0, W0, W1              ; W0 = &pcb_v[running_pid]

    MV W3, #56                  ; offset of W9 in PCB
    ADD W0, W0, W3              ; W0 = &pcb_v[running_pid].w9

    MV W3, #-1                  ; value -1
    STORE W3, W0                ; pcb_v[running_pid].w9 = -1

    JUMP schedule

console_read_handler:
    ; TODO(F1-06): implement console input; this hook returns -1 for now.
    JUMP syscall_invalid_return

console_write_handler:
    ; TODO(F1-07): implement console output; this hook returns -1 for now.
    JUMP syscall_invalid_return



fault_int:
  MV W8, #3
  MV W7, #30
  SHL W8, W8, W7        ; W8 = 3GB kernel offset

  MV W0, #0x4024        ; pcb_v initial physical address
  ADD W0, W0, W8        ; pcb_v initial virtual address

  MV W9, #0x4010        ; running_pid physical address
  ADD W9, W9, W8        ; W9 = running_pid virtual address
  LOAD W9, W9           ; W9 = running_pid

  MV W1, #0x30
  MV W2, #16
  SHL W1, W1, W2
  MV W2, #0x50
  ADD W1, W1, W2        ; pcb_size

  MUL W1, W9, W1       ; W1 = running_pid * pcb_size
  ADD W0, W0, W1       ; W0 = pcb_v[running_pid] initial address

  MV W1, #56           ; pcb W9 offset
  ADD W0, W0, W1       ; W0 = pcb_v[running_pid].W9 initial address

  MV W1, #1
  STORE W1, W0         ; pcb_v[running_pid].W9 = 1

  JUMP kill            ; kill(running_pid)

; exceptions

page_fault_exc:
    ; ===================================================
    ; 1. Verificação de Segurança (Kernel Boundary)
    ; ===================================================

    MV W0, #3
    MV W2, #30
    SHL W0, W0, W2                 ; W0 = 3 << 30 = 0xC0000000
    
    CMP EFA, W0
    BLT page_fault_valid_address   ; Se EFA < 0xC0000000, é endereço de usuário válido
    
    ; Se EFA >= 0xC0000000, checa se ESR indica modo usuário (bit 3 == 1)
    MV W1, #8                      ; bit 3 (0b1000)
    AND W2, ESR, W1
    CMP W2, W1
    BEQ page_fault_kill            ; Se for modo usuário e acessou kernel, mata o processo

page_fault_valid_address:
    ; ===================================================
    ; 2. Cálculo do page_id e chamada do map_page
    ; ===================================================
    ; page_id = EFA >> 12 (Em ZEPA, SHL negativo faz shift right)
    MV W1, #-12
    SHL W9, EFA, W1
    
    MV W0 #12
    ADD W0 PC W0 ; W0 = return_from_map_page

    MV W1 #0
    ADD W8 W0 W1  ; Endereço de retorno exigido pela map_page
    JUMP map_page

return_from_map_page:
    ; W9 contém o retorno de map_page (0 = sucesso)
    MV W0, #0
    CMP W9, W0
    BEQ page_fault_clear_page      ; Se sucesso, vai limpar a página

page_fault_kill:
    ; ===================================================
    ; Tratamento de Falha: pcb_v[running_pid].w9 = 3 e kill()
    ; ===================================================
    MV W8, #0x4010
    ADD W8, K0, W8
    LOAD W9, W8      ; W9 = running_pid

    MV W1, #3
    MV W2, #20
    SHL W1, W1, W2                 ; W1 = 3 << 20 = 0x300000 (3MB)
    MV W2, #80
    ADD W1, W1, W2                 ; W1 = 0x300050 = 3145808 (3MB + 80)

    MUL W0, W9, W1                 ; W0 = running_pid * pcb_size
    
    MV W8, #0x4024
    ADD W1, K0, W8                  ; W1 = pcb_v base
    ADD W0, W0, W1                 ; W0 = endereço de pcb_v[running_pid]
    
    MV W1, #56                     ; Offset de W9 no PCB
    ADD W0, W0, W1                 ; W0 = endereço de pcb_v[running_pid].W9
    
    MV W1, #3
    STORE W1, W0                   ; pcb_v[running_pid].W9 = 3
    
    JUMP kill                      ; kill(running_pid) - não retorna

page_fault_clear_page:
    ; ===================================================
    ; 3. Limpeza da Página (Zero-fill)
    ; ===================================================
    ; aligned_efa = (EFA >> 12) << 12
    MV W1, #-12
    SHL W2, EFA, W1
    MV W1, #12
    SHL W2, W2, W1                 ; W2 = EFA alinhado (início da página)

    MV W3, #4096                   ; Tamanho da página (limit do loop)
    MV W4, #0                      ; Offset = 0
    MV W5, #0                      ; Valor zero para limpar memória
    MV W7, #4                      ; Passo do loop = 4 bytes (32 bits)

page_fault_clear_loop:
    CMP W4, W3
    BEQ page_fault_restore         ; Se offset == 4096, terminou a limpeza
    
    ADD W6, W2, W4                 ; W6 = aligned_EFA + offset
    STORE W5, W6                   ; memory[aligned_EFA + offset] = 0
    
    ADD W4, W4, W7                 ; offset += 4
    JUMP page_fault_clear_loop

page_fault_restore:
    ; ===================================================
    ; 4. Ajuste do EPC e Restauração de Contexto
    ; ===================================================
    ; O exception_supervisor já salvou os registradores no PCB antes de chamar essa função.
    ; Precisamos subtrair 4 do PC salvo no PCB (offset 60) para re-executar a instrução.
    
    MV W8, #0x4010
    ADD W8, K0, W8
    LOAD W9, W8     ; w9 = running_pid
    
    MV W1, #3
    MV W2, #20
    SHL W1, W1, W2                 ; W1 = 3 << 20 = 0x300000 (3MB)
    MV W2, #80
    ADD W1, W1, W2                 ; W1 = 0x300050 = 3145808 (3MB + 80)

    MUL W0, W9, W1
    
    MV W8, #0x4024
    ADD W1, K0, W8                 ; w1 = pcb_v[0]
    ADD W6, W0, W1                 ; W6 = base de pcb_v[running_pid]

    MV W1, #60                     ; Offset do PC (EPC) no PCB
    ADD W2, W6, W1                 ; W2 = endereço de pcb_v[running_pid].PC
    LOAD W3, W2                    ; W3 = EPC salvo
    
    MV W4, #4
    SUB W3, W3, W4                 ; EPC = EPC - 4
    STORE W3, W2                   ; Atualiza o PC salvo no PCB

    ; O label schedule_restore_context exige:
    ; W1 = &pcb_v[running_pid]
    ; W8 = 3GB kernel offset

    MV W1, #0
    ADD W1, W1, W6    ; W1 = pcb_v[running_pid] addr
    
    MV W8, #0
    ADD W8, W8, K0    ; W8 = 3GB kernel offset

    JUMP schedule_restore_context


; SYSCALLS

fork:
    ; K0 = kernel boundary = 0xC0000000
    MV K0, #0xC000
    MV W0, #16
    SHL K0, K0, W0

    ; Search for a free PCB slot
    ; for pid in range(0, MAX_PROCESSES)
    
    MV W4, #0                        ; W4 = pid = 0

    MV W5, #0x4000
    ADD W5, K0, W5
    LOAD W5, W5                      ; W5 = MAX_PROCESSES

    fork_loop:
        CMP W4, W5
        BEQ fork_end                 ; No free slot found

        ; W0 = pcb_size (0x00300050)
        MV W0, #0x30
        MV W1, #16
        SHL W0, W0, W1
        MV W1, #0x50
        ADD W0, W0, W1

        ; Compute &pcb_v[pid]
        MUL W1, W4, W0
        MV W8, #0x4024
        ADD W0, K0, W8               ; W0 = 0xC0004024
        ADD W0, W0, W1               ; W0 = &pcb_v[pid]

        ; Read flags (offset 72)
        MV W1, #72
        ADD W8, W0, W1
        LDB W6, W8

        ; Check is_mapped (bit 0)
        MV W1, #1
        AND W6, W6, W1
        MV W1, #0
        CMP W6, W1
        BGT next_iteration           ; is_mapped == 1, skip

        ; Initialize child PCB
        ; W0 = &pcb_v[pid], W4 = pid

        ; flags = 9 (is_mapped=1, scheduler_state=ready)
        MV W6, #9
        STRB W6, W8

        ; parent_pid = -1 (offset 0)
        ; parent_pid is only set to running_pid when fork is for sure going to work
        ; if it returns -1 and kill the child, it must not create a zombie process
        MV W7, #-1    ; W7 = -1
        STORE W7, W0

        ; child = -1 (offset 4)
        MV W1, #4
        ADD W8, W0, W1
        STORE W7, W8

        ; prev_sibling = -1 (offset 8)
        MV W1, #8
        ADD W8, W0, W1
        STORE W7, W8

        ; next_sibling = -1 (offset 12)
        MV W1, #12
        ADD W8, W0, W1
        STORE W7, W8

        ; status_addr = -1 (offset 16)
        MV W1, #16
        ADD W8, W0, W1
        STORE W7, W8

        ; pages_used = 0 (offset 76)
        MV W7, #0
        MV W1, #76
        ADD W8, W0, W1
        STORE W7, W8

        ; Compute parent PCB address
        ; W7 = &pcb_v[running_pid]

        MV W3, #0x30
        MV W1, #16
        SHL W3, W3, W1
        MV W1, #0x50
        ADD W3, W3, W1               ; W3 = pcb_size (0x300050)
        
        MV W1, #0x4010
        ADD W1, K0, W1
        LOAD W1, W1                  ; W1 = running_pid

        MUL W1, W1, W3
        MV W8, #0x4024
        ADD W7, K0, W8               ; W7 = 0xC0004024
        ADD W7, W7, W1               ; W7 = &pcb_v[running_pid]

        ; Copy registers from parent to child
        ; W0 = child PCB, W7 = parent PCB
        ; Loop offsets 20..68, skip offset 56 (W9 already set)
        ; Copies: W0-W8, PC, SP, SR (12 registers)

        MV W2, #20                    ; W2 = current offset
        MV W3, #72                    ; W3 = end (exclusive)
        MV W6, #4                     ; W6 = step

    fork_copy_regs_loop:
        CMP W2, W3
        BEQ fork_copy_regs_done

        ; Skip W9 at offset 56
        MV W1, #56
        CMP W2, W1
        BEQ fork_copy_regs_skip

        ; Copy: parent[offset] -> child[offset]
        ADD W8, W7, W2
        LOAD W1, W8
        ADD W8, W0, W2
        STORE W1, W8

    fork_copy_regs_skip:
        ADD W2, W2, W6                ; offset += 4
        JUMP fork_copy_regs_loop

    fork_copy_regs_done:

        ; Setup UPTR and store page table addresses
        MV W2, #0
        ADD W2, W2, K0             ; W2 = 0xC0000000 (kernel mapping offset)

        ; Child PT = &pcb_v[pid] + 80
        MV W1, #80
        ADD W1, W0, W1                   ; W1 = virtual child pt addr
        SUB W1, W1, W2                   ; W1 = physical child pt addr
        
        MV W8, #0x4020
        ADD W8, K0, W8                   ; W8 = 0xC0004020 (&scratch_space_1)
        STORE W1, W8                     ; scratch_space_1 = child PT (physical)
        MV UPTR, #0
        ADD UPTR, UPTR, W1               ; UPTR = child PT (physical)

        ; Parent PT = &pcb_v[running_pid] + 80
        MV W1, #80
        ADD W1, W7, W1                   ; W1 = virtual parent pt addr
        SUB W1, W1, W2                   ; W1 = physical parent pt addr
        
        MV W8, #0x401C
        ADD W8, K0, W8                   ; W8 = 0xC000401C (&scratch_space_0)
        STORE W1, W8                     ; scratch_space_0 = parent PT (physical)

        ; Save child PCB (W0), pid (W4), parent PCB (W7) to kernel stack
        MV W8, #0x4018
        ADD W8, K0, W8                   ; W8 = 0xC0004018 (&kernel_stack_pointer)
        LOAD SP, W8                      ; SP = kernel_stack_pointer

        MV W1, #4
        SUB SP, SP, W1
        STORE W0, SP                  ; push child PCB addr
        SUB SP, SP, W1
        STORE W4, SP                  ; push pid
        SUB SP, SP, W1
        STORE W7, SP                  ; push parent PCB addr

        ; Compute total PTEs = 786432
        MV W3, #768
        MV W1, #1024
        MUL W3, W3, W1               ; W3 = 786432

        ; W6 = physical parent PT base addr
        MV W8, #0x401C
        ADD W8, K0, W8               ; W8 = 0xC000401C (&scratch_space_0)
        LOAD W6, W8                  ; W6 = physical parent PT base addr
        ADD W6, W6, W2               ; W6 = virtual parent PT base addr

        MV W2, #0                     ; W2 = pte_index = 0

    fork_pte_loop:
        CMP W2, W3
        BEQ fork_pte_done

        ; Read PTE from parent page table
        MV W1, #4
        MUL W8, W2, W1
        ADD W8, W6, W8               ; W8 = &parent_pt[pte_index]
        LOAD W5, W8                  ; W5 = PTE value

        ; Check Valid bit (bit 20 of PTE)
        MV W1, #1
        MV K1, #20
        SHL W1, W1, K1
        CMP W5, W1
        BLT fork_pte_next            ; PTE not valid, skip

        ; PTE is valid: map page + copy content 

        ; Push pte_index (W2), total_ptes (W3), parent_pt_base (W6)
        MV W1, #4
        SUB SP, SP, W1
        STORE W6, SP
        SUB SP, SP, W1
        STORE W3, SP
        SUB SP, SP, W1
        STORE W2, SP

        ; Set UPTR to child PT for map_page to map into child's table
        MV W8, #0x4020
        ADD W8, K0, W8
        LOAD UPTR, W8                    ; UPTR = child PT (physical)

        ; Call map_page: W9 = page_id = pte_index, W8 = return addr
        MV W1, #0
        ADD W9, W2, W1               ; W9 = page_id

        MV W1, #4
        ADD W8, PC, W1               ; W8 = return addr
        JUMP map_page

    fork_map_return:
        ; Pop pte_index, total_ptes, parent_pt_base
        MV W1, #4
        LOAD W2, SP
        ADD SP, SP, W1
        LOAD W3, SP
        ADD SP, SP, W1
        LOAD W6, SP
        ADD SP, SP, W1

        ; Check map_page result (W9: 0=ok, 1=fail)
        MV W1, #0
        CMP W9, W1
        BEQ fork_map_ok

        ; MAP FAILED: kill(pid) with exit code 3
        MV W1, #4
        LOAD W7, SP
        ADD SP, SP, W1
        LOAD W4, SP                   ; W4 = pid
        ADD SP, SP, W1
        LOAD W0, SP                   ; W0 = child PCB addr
        ADD SP, SP, W1

        ; pcb_v[parent_pid].W9 = -1
        MV W1, #56
        ADD W8, W7, W1                ; W8 = parent.W9
        MV W1, #-1
        STORE W1, W8                  ; parent.W9 = -1 failed fork

        ; pcb_v[pid].W9 = 3
        MV W1, #56
        ADD W0, W0, W1
        MV W1, #3
        STORE W1, W0

        ; W9 = pid for kill()
        MV W1, #0
        ADD W9, W4, W1
        JUMP kill

    fork_map_ok:
        ; Copy page content (4KB) from parent to child
        ; virtual_base = pte_index * 4096
        MV W1, #4096
        MUL W9, W2, W1               ; W9 = page virtual base addr

        ; Push pte_index (W2), total_ptes (W3), parent_pt_base (W6)
        MV W1, #4
        SUB SP, SP, W1
        STORE W6, SP
        SUB SP, SP, W1
        STORE W3, SP
        SUB SP, SP, W1
        STORE W2, SP

        MV W2, #0                     ; W2 = word_offset = 0
        MV W3, #4096                  ; W3 = page_size (4KB)
        MV W6, #4                     ; W6 = step

    fork_copy_page_loop:
        CMP W2, W3
        BEQ fork_copy_page_done

        ; W8 = virtual address to copy
        ADD W8, W9, W2

        ; Switch UPTR to parent -> read
        MV W7, #0x401C
        ADD W7, K0, W7
        LOAD UPTR, W7                 ; UPTR = parent PT (physical)
        LOAD W5, W8                   ; W5 = parent_page[offset]

        ; Switch UPTR to child -> write
        MV W7, #0x4020
        ADD W7, K0, W7
        LOAD UPTR, W7                 ; UPTR = child PT (physical)
        STORE W5, W8                  ; child_page[offset] = W5

        ADD W2, W2, W6                ; offset += 4
        JUMP fork_copy_page_loop

    fork_copy_page_done:
        ; Pop pte_index, total_ptes, parent_pt_base
        MV W1, #4
        LOAD W2, SP
        ADD SP, SP, W1
        LOAD W3, SP
        ADD SP, SP, W1
        LOAD W6, SP
        ADD SP, SP, W1

    fork_pte_next:
        MV W1, #1
        ADD W2, W2, W1
        JUMP fork_pte_loop

    fork_pte_done:
        ; All parent PTEs processed. Pop parent PCB, pid, child PCB.
        MV W1, #4
        LOAD W7, SP
        ADD SP, SP, W1
        LOAD W4, SP
        ADD SP, SP, W1
        LOAD W0, SP
        ADD SP, SP, W1

        ; Set fork return values
        ; pcb_v[running_pid].w9 = pid
        MV W1, #56
        ADD W8, W7, W1
        STORE W4, W8                  ; parent gets child pid

        ; pcb_v[pid].w9 = -2
        ADD W8, W0, W1                ; W1 still 56
        MV W1, #-2
        STORE W1, W8                  ; child gets -2

        ; parent_pid = running_pid (offset 0)
        MV W8, #0x4010
        ADD W8, K0, W8
        LOAD W5, W8                  ; W5 = running_pid
        STORE W5, W0

        ; Link sibling list
        ; pcb_v[pid].next_sibling = pcb_v[running_pid].child
        MV W1, #4
        ADD W8, W7, W1
        LOAD W1, W8                   ; W1 = old_child = pcb_v[running_pid].child

        MV W3, #12
        ADD W8, W0, W3
        STORE W1, W8                  ; pcb_v[pid].next_sibling = old_child

        ; if old_child != -1: pcb_v[old_child].prev_sibling = pid
        MV W3, #-1
        CMP W1, W3
        BEQ skip_prev_sibling

            ; Compute &pcb_v[old_child]
            MV W3, #0x30
            MV W0, #16
            SHL W3, W3, W0
            MV W0, #0x50
            ADD W3, W3, W0            ; W3 = pcb_size (0x300050)
            MUL W1, W1, W3
            MV W8, #0x4024
            ADD W3, K0, W8            ; W3 = 0xC0004024 (&pcb_v[0] virtual)
            ADD W1, W1, W3            ; W1 = &pcb_v[old_child] (virtual address)

            MV W3, #8
            ADD W1, W1, W3
            STORE W4, W1              ; pcb_v[old_child].prev_sibling = pid

        skip_prev_sibling:
            ; pcb_v[running_pid].child = pid
            MV W1, #4
            ADD W8, W7, W1
            STORE W4, W8

        JUMP schedule

    next_iteration:
        MV W1, #1
        ADD W4, W4, W1               ; pid++
        JUMP fork_loop

    fork_end:
        ; No free slot: pcb_v[running_pid].w9 = -1
        MV W0, #0x30
        MV W1, #16
        SHL W0, W0, W1
        MV W1, #0x50
        ADD W0, W0, W1               ; W0 = pcb_size (0x300050)
        
        MV W1, #0x4010
        ADD W1, W1, K0     ; W1 = running_pid virtual address
        LOAD W1, W1        ; W1 = running_pid

        MUL W1, W1, W0
        MV W0, #0x4024               ; W0 = pcb_v physical address
        ADD W0, W0, W1               ; &pcb_v[running_pid] physical address
        ADD W0, W0, K0               ; W0 = pcb_v[running_pid] virtual address

        MV W1, #56
        ADD W0, W0, W1               ; &pcb_v[running_pid].w9
        MV W1, #-1
        STORE W1, W0                  ; pcb_v[running_pid].w9 = -1
        JUMP schedule

wait:
    MV K0, #3
    MV K1, #30
    SHL K0, K0, K1      ; K0 = 3GB kernel offset

    MV W8, #0x4024
    ADD W0, K0, W8                ; W0 points to pcb_v first byte
    MV W8 #52 
    ADD W0, W0, W8 ; w0 points to pcb_v[0].w8

    MV K1, #0x30
    MV W8, #16
    SHL K1, K1, W8
    MV W8, #0x50
    ADD K1, K1, W8 ; K1 = bytes size of each pcb

    MV W2, #0x4010
    ADD W2, K0, W2
    LOAD W1, W2  ; W1 = running_pid
    MUL W1 W1 K1 ; W1 = RUNNING_PID * pcb_size bytes
    ADD W0 W0 W1 ; w0 points to pcb_v[RUNNING_PID].w8
    
    LOAD W9 W0 ; w9 = status_addr

status_addr_check:

    CMP W9 K0     ; compares status_addr with 3GB kernel offset
    BGT fault_int
    BEQ fault_int ; fault_int if status_addr in a kernel address

    MV W7, #3
    AND W7, W7, W9  ; checks if status_addr is 4 byte aligned
    MV W6, #0
    CMP W7, W6
    BGT fault_int   ; fault_int if status_addr is not 4 byte aligned

    MV W7, #-12
    SHL W2 W9 W7 ; w2 = page_number (takes off offset from status_addr)

    MV W6 #28 ; 
    ADD W0 W0 W6 ; w0 points to pcb_v[RUNNING_PID].page_table[0]

    MV W6 #4
    MUL W6 W2 W6 
    ADD W3 W0 W6 ; w3 points to pcb_v[RUNNING_PID].page_table[page_number]

    LOAD W4 W3 ; w4 = pcb_v[RUNNING_PID].page_table[page_number]
    
    ; W7 = 20th bit, valid
    MV W7, #1
    MV W6, #20
    SHL W7, W7, W6
    CMP W4 W7
    BLT fault_int ; page_number(status_addr) is not mapped, page_fault


    MV W8 #76
    SUB W2 W0 W8 ; w2 points to pcb_v[RUNNING_PID].child 
    LOAD W6 W2 ; w6 = pcb_v[RUNNING_PID].child 

    MV W8 #-1 
    CMP W6 W8 ; if pcb_v[RUNNING_PID].child  == -1:
    BEQ #2

    JUMP wait_skip_no_child

        MV W8 #52
        ADD W6 W2 W8 ; w6 points to pcb_v[RUNNING_PID].w9
        MV W8 #-1
        STORE W8 W6
        JUMP schedule

    wait_skip_no_child:
    LOAD W3 W2 ; w3 = curr_child = pcb_v[running_pid].childPID
    MV W8, #0x4024
    ADD W0, K0, W8                ; W0 = pcb_v base

; w0 points to pcb_v[0] first byte
; w1  = RUNNING_PID * pcb_size bytes
; w2 points to pcb_v[RUNNING_PID].child 
; w3 = pcb_v[running_pid].childPID
; w4 = pcb_v[RUNNING_PID].page_table[page_number]

    waitLoop:
        ;calculate pcb_v[curr_child]
        ; w3 = curr_child

        MUL W1 W3 K1

        ADD W1 W0 W1 ;W1 points to pcb_v[curr_child] first byte

        MV W8 #72
        ADD W1 W1 W8 ; w1 points to pcb_v[curr_child].flags
        LDB W6 W1 ; w6 = pcb_v[curr_child].flags

        MV W8 #2 ;0b00000000000000000000000000000010
        OR W8 W8 W6
        CMP W6 W8
        BEQ curr_child_is_zombie 

            ;if !pcb_v[curr_child].is_zombie:
            ; curr_child = pcb_v[curr_child].next_sibling

            MV W8 #60
            SUB W3 W1 W8 ; w3 points to pcb_v[curr_child].next_siblingPID
            LOAD W6 W3 ; w6 = pcb_v[curr_child].next_siblingPID

            MV W8 #-1
            CMP W6 W8 ; if pcb_v[curr_child].next_siblingPID == -1
            BEQ setWaitingStatus

            LOAD W3 W3 ; w3 = curr_child = pcb_v[curr_child].next_siblingPID
            JUMP waitLoop ; goes to next Iteration

        ; else (pcb_v[curr_child].is_zombie)

        curr_child_is_zombie:
            MV W8  #-2 ;0b11111111111111111111111111111110
            LDB W6 W1 ; w6 = pcb_v[curr_child].flags
            AND W8 W8 W6 
            STRB W8 W1 ; sets pcb_v[curr_child].is_mapped = 0


            
            ; w0 points to pcb_v[0] first byte
            ; w1 points to pcb_v[curr_child].flags
            ; w2 points to pcb_v[running_pid].child
            ; w3 = curr_child
            

            MV W8 #52
            ADD W4 W2 W8 ; w4 points to pcb_v[running_pid].w9
            STORE W3 W4 ; pcb_v[running_pid].w9 = curr_child

            MV W8 #16 
            SUB W1 W1 W8 ; w1 points to pcb_v[curr_child].w9
            LOAD W6 W1 ; w6 = pcb_v[curr_child].w9

            STORE W6 W9 ; running_pid_virtual_memory[status_addr] = pcb_v[curr_child].w9

            MV W8 #44
            SUB W1 W1 W8 ; w1 points to pcb_v[curr_child].next_sibling

            LOAD W6 W2 ; w6 = pcb_v[running_pid].child
            CMP W6 W3 ; if curr_child == pcb_v[running_pid].child
            BEQ #2

            JUMP curr_child_is_not_first_children

            LOAD W6 W1 ; w6 = pcb_v[curr_child].next_sibling
            STORE W6 W2 ; pcb_v[running_pid].child = pcb_v[curr_child].next_sibling

            JUMP link_next_sibling
            
        

        curr_child_is_not_first_children:
            MV W8 #4
            SUB W4 W1 W8 ; w4 points to pcb_v[curr_child].prev_sibling
            LOAD W7 W4   ; w7 = pcb_v[curr_child].prev_sibling

            MUL W5 W7 K1 ; 
            ADD W5 W0 W5 ; w5 points to pcb_v[pcb_v[running_pid].prev_sibling] first byte

            MV W8 #12
            ADD W5 W5 W8 ; w5 points to pcb_v[pcb_v[running_pid].prev_sibling].next_sibling

            LOAD W7 W1 ; w7 = pcb_v[curr_child].next_sibling
            STORE W7 W5 ; pcb_v[pcb_v[running_pid].prev_sibling].next_sibling = pcb_v[curr_child].next_sibling

        
            ; else
        link_next_sibling:


            ; w1 points to pcb_v[curr_child].next_sibling
            LOAD W7 W1 ; w7 = pcb_v[curr_child].next_sibling
            MV W8 #-1
            CMP W7 W8 ; if pcb_v[curr_child].next_sibling == -1 
            BEQ schedule

            MUL W5 W7 K1 
            ADD W5 W0 W5 ; w5 points to pcb_v[pcb_v[running_pid].next_sibling] first byte

            MV W8 #8
            ADD W5 W5 W8 ; w5 points to pcb_v[pcb_v[running_pid].next_sibling].prev_sibling

            MV W8 #4
            SUB W1 W1 W8 ; w1 = pcb_v[curr_child].prev_sibling
            LOAD W8 W1
            STORE W8 W5 ; pcb_v[pcb_v[running_pid].next_sibling].prev_sibling = pcb_v[curr_child].prev_sibling

            JUMP schedule

    setWaitingStatus:
        ; w2 = pcb_v[running_pid].child

        MV W8 #12
        ADD W2 W2 W8 ; w2 = pcb_v[running_pid].status_add
        STORE W9 W2 ; pcb_v[running_pid].status_addr = status_addr

        MV W8 #56
        ADD W2 W2 W8 ; w2 points to pcb_v[running_pid].flags

        LDB W4 W2 ; w4 = pcb_v[running_pid].flags

        ; pcb_v[running_pid].scheduler_state = blocked
        ; pcb_v[running_pid].is_waiting = 1
        ; same to set flags byte to  0bXXX101XX

        
        ; set 1's 
        MV W8 #20 ; 0b00010100
        OR W4 W4 W8

        ; set 0
        MV W8 #-9 ; 0b11110111
        AND W4 W4 W8

        STRB W4 W2 ;

        JUMP schedule


exit:
    MV W6, #0xC000             ; W6 = upper part of kernel boundary
    MV W7, #16                 ; W7 = shift amount
    SHL W6, W6, W7            ; W6 = 0xC0000000 (kernel boundary)

    MV W5, #0x4010             ; #0x4010 running_pid
    ADD W5, W6, W5            ; W5 = running_pid virtual address
    LOAD W9, W5               ; W9 = running_pid

    MV W1, #0x30               ; W1 = upper part of pcb_size
    MV W7, #16                 ; W7 = shift amount
    SHL W1, W1, W7            ; W1 = 0x00300000 (page table size)

    MV W7, #0x50               ; W7 = 80 bytes of PCB fields
    ADD W1, W1, W7             ; W1 = 0x00300050 (pcb_size)

    MUL W0, W9, W1             ; W0 = running_pid * pcb_size

    MV W1, #0x4024             ; #0x4024 pcb_vector
    ADD W1, W6, W1             ; W1 = pcb_v virtual initial address
    ADD W0, W0, W1             ; W0 = pcb_v[running_pid] initial address

    MV W1, #52                 ; W1 = W8 offset inside PCB
    ADD W0, W0, W1             ; W0 = pcb_v[running_pid].W8 address
    LOAD W2, W0                ; W2 = pcb_v[running_pid].W8 (status_code)

    MV W1, #4                  ; W1 = distance from W8 to W9
    ADD W0, W0, W1             ; W0 = pcb_v[running_pid].W9 address
    STORE W2, W0               ; pcb_v[running_pid].W9 = status_code

    JUMP kill                  ; kill(running_pid), with PID still in W9


getPID:
    MV W2, #0x4010
    ADD W2, K0, W2
    LOAD W0, W2    ; W0 = running_pid
    
    MV W8, #0x4024
    ADD W1, K0, W8                ; W1 = pcb_v base

    MV W8, #0x30
    MV W7, #16
    SHL W8, W8, W7
    MV W7, #0x50
    ADD W8, W8, W7 ; W8 = pcb_size

    MUL W2 W0 W8 ; RUNNING_PID * pcb_size get the offset of bytes to acess pcb[RUNNING_PID]
    
    ADD W1 W1 W2 ; W1 = pcb[RUNNING_PID] addr

    MV W8 #56
    ADD W1 W1 W8 ; W1 = pcb[RUNNING_PID].w9 addr

    STORE W0 W1 ; stores RUNNING_PID on pcb[RUNNING_PID].w9

    JUMP schedule


rele:
    JUMP schedule


; HELPERS


kill:

  ; Release the target's user pages before any lifecycle effect (F2-02).
  ; W0 keeps the PID across page_release, which preserves W0-W4.
  MV W0, #0
  ADD W0, W9, W0          ; W0 = pid

  MV K0, #0xC000
  MV W1, #16
  SHL K0, K0, W1          ; K0 = 0xC0000000

  MV W1, #0x4018          ; #0x4018 kernel_stack_pointer
  ADD W1, K0, W1
  LOAD SP, W1             ; SP = kernel stack (the interrupted SP is saved in the PCB)

  MV W1, #0x30
  MV W2, #16
  SHL W1, W1, W2
  MV W2, #0x50
  ADD W1, W1, W2          ; W1 = pcb_size
  MUL W7, W1, W9
  MV W2, #0x4024          ; #0x4024 pcb_vector
  ADD W2, K0, W2
  ADD W7, W2, W7          ; W7 = pcb_v[pid] virtual address
  MV W6, #80
  ADD W6, W7, W6          ; W6 = pcb_v[pid].page_table virtual address

  MV W1, #4
  ADD W8, PC, W1          ; W8 = return address
  JUMP page_release

  MV W1, #0
  CMP W9, W1
  BEQ #2
  JUMP kill_cleanup_panic ; W9 = 5: corrupt metadata, stop before lifecycle effects

  MV W1, #0
  ADD W9, W0, W1          ; W9 = pid again for the lifecycle code below

  ; K0 = kernel boundary = 0xC0000000
  MV K0, #0xC000
  MV W1, #16
  SHL K0, K0, W1

  MV W0, #0x4024          ; #0x4024 pcb_vector
  ADD W0, K0, W0          ; W0 = pcb_v virtual initial address

  MV W1, #0x30
  MV W2, #16
  SHL W1, W1, W2
  MV W2, #0x50
  ADD W1, W1, W2          ; W1 = pcb_size
  
  MUL W2, W1, W9
  ADD W2, W0, W2          ; W2 = pcb_v[pid].parent_pid address

  LOAD W3, W2             ; W3 = pcb_v[pid].parent_pid

  MV W4, #-1
  CMP W3, W4
  BEQ kill_no_parent      ; if parent != -1

    MUL W3, W3, W1
    ADD W3, W3, W0        ; W3 = pcb_v[parent] initial address

    MV W4, #72
    ADD W3, W3, W4        ; W3 = pcb_v[parent].flags address

    LDB W4, W3           ; W4 = pcb_v[parent].flags
    MV W5, #4
    AND W4, W4, W5        ; W4 = pcb_v[parent].is_waiting

    CMP W4, W5
    BEQ #2                ; if pcb_v[parent].is_waiting
    JUMP kill_not_waiting

      MV W4, #9           ; mapped = 1, zombie = 0, waiting = 0, state = ready
      STRB W4, W3

      MV W5, #16
      SUB W3, W3, W5      ; W3 = pcb_v[parent].W9 address
      STORE W9, W3        ; pcb_v[parent].W9 = pid

      MV W5, #40
      SUB W3, W3, W5      ; W3 = pcb_v[parent].status_addr address
      LOAD W4, W3         ; W4 = pcb_v[parent].status_addr

      MV W5, #64
      ADD UPTR, W3, W5      ; UPTR = pcb_v[parent].page_table virtual address
      SUB UPTR, UPTR, K0    ; UPTR = pcb_v[parent].page_table physical address

      MV W5, #56
      ADD W2, W2, W5      ; W2 = pcb_v[pid].W9 address
      LOAD W5, W2         ; W5 = pcb_v[pid].W9

      STORE W5, W4        ; memory[pcb_v[parent].status_addr] = pcb_v[pid].w9

      MV W5, #12
      SUB W3, W3, W5      ; W3 = pcb_v[parent].child address
      LOAD W4, W3         ; W4 = pcb_v[parent].child

      CMP W4, W9
      BEQ #2              ; if pcb_v[parent].child = pid
      JUMP #6

        MV W5, #44
        SUB W2, W2, W5    ; W2 = pcb_v[pid].next_sibling address
        LOAD W4, W2       ; W4 = pcb_v[pid].next_sibling
        STORE W4, W3      ; pcb_v[parent].child = pcb_v[pid].next_sibling
        ADD W2, W2, W5    ; W2 = pcb_v[pid].W9 address


      MV W5, #48
      SUB W2, W2, W5      ; W2 = pcb_v[pid].prev_sibling address
      LOAD W3, W2         ; W3 = pcb_v[pid].prev_sibling

      MV W5, #4
      ADD W2, W2, W5      ; W2 = pcb_v[pid].next_sibling address
      LOAD W4, W2         ; W4 = pcb_v[pid].next_sibling


      MV W5, #-1
      CMP W3, W5
      BEQ #6              ; if pcb_v[pid].prev_sibling != -1

        MUL W5, W3, W1
        ADD W5, W5, W0    ; W5 = pcb_v[pcb_v[pid].prev_sibling] initial address
        MV W6, #12
        ADD W5, W5, W6    ; W5 = pcb_v[pcb_v[pid].prev_sibling].next_sibling address

        STORE W4, W5      ; pcb_v[pcb_v[pid].prev_sibling].next_sibling = pcb_v[pid].next_sibling


      MV W5, #-1
      CMP W4, W5
      BEQ #6              ; if pcb_v[pid].next_sibling != -1

        MUL W5, W4, W1
        ADD W5, W5, W0    ; W5 = pcb_v[pcb_v[pid].next_sibling] initial address
        MV W6, #8
        ADD W5, W5, W6    ; W5 = pcb_v[pcb_v[pid].next_sibling].prev_sibling address

        STORE W3, W5      ; pcb_v[pcb_v[pid].next_sibling].prev_sibling = pcb_v[pid].prev_sibling

      
      MV W3, #60
      ADD W2, W2, W3      ; W2 = pcb_v[pid].flags address
      LDB W3, W2         ; W3 = pcb_v[pid].flags

      MV W4, #-2          ; everything 1 except the LSB
      AND W3, W3, W4      ; is_mapped = 0
      STRB W3, W2        ; pcb_v[pid].is_mapped = 0

      JUMP kill_orphanize ; execution after the elses

    kill_not_waiting:
      ; here W2 = pcb_v[pid].parent_pid address
      MV W3, #72
      ADD W2, W2, W3      ; W2 = pcb_v[pid].flags address
      LDB W3, W2         ; W3 = pcb_v[pid].flags

      MV W4, #2
      OR W3, W3, W4       ; is_zombie = 1
      STRB W3, W2        ; pcb_v[pid].is_zombie = 1
      JUMP kill_orphanize ; execution after the elses


  kill_no_parent:
    ; here W2 = pcb_v[pid].parent_pid address
    MV W3, #72
    ADD W2, W2, W3      ; W2 = pcb_v[pid].flags address
    LDB W3, W2         ; W3 = pcb_v[pid].flags

    MV W4, #-2          ; everything 1 except the LSB
    AND W3, W3, W4      ; is_mapped = 0
    STRB W3, W2        ; pcb_v[pid].is_mapped = 0

  
  kill_orphanize:
    ; here W2 = pcb_v[pid].flags address

    MV W3, #68
    SUB W2, W2, W3      ; W2 = pcb_v[pid].child address
    LOAD W3, W2          ; W3 = pcb_v[pid].child (curr_child)
    MV W7, #-1

    orphanize_loop:
      CMP W3, W7
      BEQ orphanize_end

      MUL W4, W3, W1
      ADD W4, W4, W0    ; W4 = pcb_v[curr_child].parent_pid address
      STORE W7, W4      ; pcb_v[curr_child].parent_pid = -1

      MV W6, #8
      ADD W4, W4, W6    ; W4 = pcb_v[curr_child].prev_sibling address
      STORE W7, W4      ; pcb_v[curr_child].prev_sibling = -1

      MV W6, #4
      ADD W4, W4, W6    ; W4 = pcb_v[curr_child].next_sibling address
      LOAD W5, W4       ; W5 = pcb_v[curr_child].next_sibling = next
      STORE W7, W4      ; pcb_v[curr_child].next_sibling = -1

      MV W8, #0
      ADD W3, W5, W8    ; W3 = curr_child = next
      JUMP orphanize_loop


  orphanize_end:
    ; user pages were already released by page_release at kill entry
    JUMP schedule


kill_cleanup_panic:
  ; F2-02 invariant panic: page_release returned W9 = 5 for the PID in W0.
  ; Nothing was released and no lifecycle state was changed. kill runs in
  ; exception context with interrupts disabled, so the CPU stays here until
  ; the machine is restarted. Reached only from kill.
  JUMP kill_cleanup_panic


schedule:

    ; W8 = kernel boundary = 0xC0000000

    MV W8, #0xC000
    MV W0, #16
    SHL W8, W8, W0

    ; clock_interrupt_count = 0

    MV W0, #0x4014 ; #0x4014 clock_interrupt_count
    ADD W0, W8, W0

    MV W5, #0
    STORE W5, W0

    ; W7 = MAX_PROCESSES

    MV W0, #0x4000 ; #0x4000 MAX_PROCESSES
    ADD W0, W8, W0
    LOAD W7, W0

    ; W6 = PCB_SIZE

    MV W6, #0x30
    MV W0, #16
    SHL W6, W6, W0     ; W6 = 0x300000

    MV W0, #0x50
    ADD W6, W6, W0     ; W6 = 0x300050

    ; if running_pid >= MAX_PROCESSES:
    ;     running_pid = 0

    MV W0, #0x4010 ; #0x4010 running_pid
    ADD W0, W8, W0
    LOAD W9, W0

    CMP W9, W7
    BEQ schedule_reset_running_pid
    BGT schedule_reset_running_pid

    JUMP schedule_check_current_process

    schedule_reset_running_pid:
    MV W9, #0


    ; if pcb_v[running_pid].scheduler_state == running:
    ;     pcb_v[running_pid].scheduler_state = ready

    schedule_check_current_process:
    MUL W1, W9, W6

    MV W0, #0x4024 ; #0x4024 pcb_vector
    ADD W0, W8, W0
    ADD W1, W0, W1

    MV W0, #72
    ADD W0, W1, W0
    LDB W2, W0

    MV W5, #0x18
    AND W5, W2, W5

    MV W0, #0
    CMP W5, W0
    BEQ schedule_set_current_ready

    JUMP schedule_calculate_limit_pid


    schedule_set_current_ready:

    MV W5, #-25
    AND W2, W2, W5

    MV W5, #0x08
    OR W2, W2, W5

    MV W0, #72
    ADD W0, W1, W0
    STRB W2, W0

    schedule_calculate_limit_pid:
    ; limit_pid = running_pid + 1
    ; limit_pid shitty name? @cartaxo

    MV W0, #1
    ADD W3, W9, W0


    ; if limit_pid == MAX_PROCESSES:
    ;     limit_pid = 0

    CMP W3, W7
    BEQ schedule_limit_pid_zero

    JUMP schedule_limit_pid_ready


    schedule_limit_pid_zero:
    MV W3, #0


    ; curr_pid = limit_pid

    schedule_limit_pid_ready:

    MV W4, #0
    ADD W4, W4, W3


    schedule_search_loop:

    ; if pcb_v[curr_pid].is_mapped == 1:

    MUL W1, W4, W6

    MV W0, #0x4024 ; #0x4024 pcb_vector
    ADD W0, W8, W0
    ADD W1, W0, W1

    MV W0, #72
    ADD W0, W1, W0
    LDB W2, W0

    MV W5, #0x01
    AND W5, W2, W5

    MV W0, #0x01
    CMP W5, W0
    BEQ schedule_check_zombie

    JUMP schedule_next_pid


    schedule_check_zombie:

    ; if pcb_v[curr_pid].is_zombie == 0:

    MV W5, #0x02
    AND W5, W2, W5

    MV W0, #0
    CMP W5, W0
    BEQ schedule_check_ready

    JUMP schedule_next_pid


    schedule_check_ready:

    ; if pcb_v[curr_pid].scheduler_state == ready:

    MV W5, #0x18
    AND W5, W2, W5

    MV W0, #0x08
    CMP W5, W0
    BEQ schedule_process_found

    JUMP schedule_next_pid


    schedule_process_found:

    ; pcb_v[curr_pid].scheduler_state = running

    MV W5, #-25
    AND W2, W2, W5

    MV W0, #72
    ADD W0, W1, W0
    STRB W2, W0


    ; running_pid = curr_pid

    MV W9, #0
    ADD W9, W9, W4

    MV W0, #0x4010 ; #0x4010 running_pid
    ADD W0, W8, W0
    STORE W9, W0


    ; UPTR = pcb_v[running_pid].page_table address


    MV W6, #0
    ADD W6, W6, W1

    SUB W0, W6, W8

    MV W5, #80
    ADD W0, W0, W5

    MV W5, #0
    ADD UPTR, W0, W5


    ; load every register of pcb_v[running_pid] into the CPU

    JUMP schedule_restore_context

    schedule_restore_context:


    MV W0, #24
    ADD W0, W1, W0
    LOAD W5, W0              

    MV W0, #0x401C ; #0x401C scratch_space_0
    ADD W0, W8, W0
    STORE W5, W0




    MV W0, #52
    ADD W0, W1, W0
    LOAD W5, W0              

    MV W0, #0x4020 ; #0x4020 scratch_space_1
    ADD W0, W8, W0
    STORE W5, W0


    ; restore PC -> EPC

    MV W0, #60
    ADD W0, W1, W0
    LOAD W5, W0

    MV EPC, #0
    ADD EPC, EPC, W5


    ; restore SP

    MV W0, #64
    ADD W0, W1, W0
    LOAD W5, W0

    MV SP, #0
    ADD SP, SP, W5



    MV W0, #68
    ADD W0, W1, W0
    LOAD W5, W0

    MV ESR, #0
    ADD ESR, ESR, W5


    ; restore W2

    MV W0, #28
    ADD W0, W1, W0
    LOAD W2, W0


    ; restore W3

    MV W0, #32
    ADD W0, W1, W0
    LOAD W3, W0


    ; restore W4

    MV W0, #36
    ADD W0, W1, W0
    LOAD W4, W0


    ; restore W5

    MV W0, #40
    ADD W0, W1, W0
    LOAD W5, W0


    ; restore W6

    MV W0, #44
    ADD W0, W1, W0
    LOAD W6, W0


    ; restore W7

    MV W0, #48
    ADD W0, W1, W0
    LOAD W7, W0

    ; restore W9

    MV W0, #56
    ADD W0, W1, W0
    LOAD W9, W0


    ; restore W0

    MV W0, #20
    ADD W0, W1, W0
    LOAD W0, W0



    MV W1, #0x401C ; #0x401C scratch_space_0
    ADD W1, W8, W1
    LOAD W1, W1


    MV K0, #0x4020      ; K0 = scratch_space_1 virtual address
    ADD W8, W8, K0      ; W8 = scratch_space_1 physical address
    LOAD W8, W8



    MRET


    schedule_next_pid:

    ; curr_pid++

    MV W0, #1
    ADD W4, W4, W0


    ; if curr_pid == MAX_PROCESSES:
    ;     curr_pid = 0

    CMP W4, W7
    BEQ schedule_wrap_pid

    JUMP schedule_check_search_end


    schedule_wrap_pid:

    MV W4, #0


    schedule_check_search_end:

    ; while curr_pid != limit_pid

    CMP W4, W3
    BEQ schedule_no_ready_process

    JUMP schedule_search_loop


    schedule_no_ready_process:

    ; running_pid = -1

    MV W9, #-1

    MV W0, #0x4010 ; #0x4010 running_pid
    ADD W0, W8, W0
    STORE W9, W0


    MV ESR, #48
    MV EPC, #4
    ADD EPC, EPC, PC  ; EPC points to the JUMP loop
    MRET

loop:
    JUMP loop


map_page:
  ; MV sign-extends #0x9024 to 0xFFFF9024 (-0x6FDC), so the high half is
  ; 0x3011, not 0x3010: 0x30110000 - 0x6FDC = 0x30109024. Do not "fix" it.
  MV W0, #0x3011
  MV W1, #16
  SHL W0, W0, W1
  MV W1, #0x9024
  ADD W0, W0, W1       ; W0 = 0x30109024 = bitmap physical address

  MV K0, #3
  MV K1, #30
  SHL K0, K0, K1       ; K0 = 3GB kernel boundary
  ADD W0, W0, K0       ; W0 = bitmap virtual address

  MV W1, #0x400C       ; #0x400C memory_size
  ADD W1, W1, K0       ; W1 = memory_size virtual address
  LOAD W1, W1          ; W1 = memory_size

  MV W2, #0
  CMP W1, W2
  BEQ memory_is_4gb    ; If memory_size == 0, it overflowed from 4GB

  ; normal case
  MV W2, #-12
  SHL W1, W1, W2       ; W1 = frame_number (memory/4KB)
  JUMP memory_calculation_done

  memory_is_4gb:
    ; Build 0x100000 (1,048,576 frames)
    MV W1, #1
    MV W2, #20
    SHL W1, W1, W2       ; W1 = 1 << 20 = 0x100000 frames

  memory_calculation_done:
  MV W7, #0            ; W7 = current frame_id

  map_find_word_loop:
    CMP W7, W1
    BEQ map_frame_not_found
    BGT map_frame_not_found     ; if current frame_id >= frame_number

    LOAD W2, W0                 ; W2 = current word of the bitmap
    MV W3, #-1                  ; mask of a fully occupied bitmap word
    CMP W2, W3
    BLT map_found_free_word     ; if there is a bit = 0 in the word, jump

      MV W2, #4                 
      ADD W0, W0, W2
      MV W2, #32
      ADD W7, W7, W2            ;update current bitmap word address and current frame id
      JUMP map_find_word_loop   ; go to next word if there is no bit = 0

    
    map_found_free_word:

      MV W3, #1            ; current bit to be checked

      map_find_bit_loop:

        MV W5, #1
        AND W4, W2, W3     ; W4 = current bit of the bitmap word
        CMP W4, W3
        BLT map_found_free_bit    ; if the bitmap is free at the set bit in W3, jump

          SHL W3, W3, W5
          ADD W7, W7, W5          ; update current bit and page frame id

          CMP W7, W1
          BEQ map_frame_not_found
          BGT map_frame_not_found     ; if current frame_id >= frame_number

          JUMP map_find_bit_loop  ; go to next bit

      map_found_free_bit:

        OR W2, W2, W3
        STORE W2, W0       ; set the found free bit to 1 and save it to the bitmap

        MV W1, #-12
        SHL W1, K0, W1     ; id of the first kernel page (0xC0000)
        CMP W9, W1
        BGT map_kernel_pte
        BEQ map_kernel_pte       ; jump if it is a kernel page

          ; if it is an user page:
          MV W1, #2
          SHL W3, W9, W1     ; W3 = page table offset of the page to be mapped
          
          ADD W4, UPTR, W3   ; W4 = physical pte address to be set 
          ADD W4, W4, K0     ; W4 = virtual pte address to be set 

          MV W5, #4
          SUB W5, UPTR, W5   ; W5 = process.pages_used physical address
          ADD W5, W5, K0     ; W5 = process.pages_used virtual address

          LOAD W6, W5        ; W6 = process.pages_used
          MV W1, #1
          ADD W6, W6, W1
          STORE W6, W5       ; process.pages_used += 1
          JUMP map_pte
        
        map_kernel_pte:
          SUB W3, W9, W1     ; page_id -= 0xC0000 (normalize to the start of KPTR)
          MV W1, #2
          SHL W3, W3, W1     ; W3 = page table offset of the page to be mapped
          
          ADD W4, KPTR, W3   ; W4 = physical pte address to be set 
          ADD W4, W4, K0     ; W4 = virtual pte address to be set

        map_pte:

          MV W1, #1
          MV W2, #20
          SHL W1, W1, W2     ; to set the valid bit = 1 of the pte (bit 20)
          ADD W7, W7, W1     ; W7 = pte (valid = 1 and page frame id)
          STORE W7, W4       ; mapping the page to the frame

          MV W9, #0
          JMPR W8           ; return

  map_frame_not_found:

    MV W1, #-12
    SHL W1, K0, W1     ; id of the first kernel page (0xC0000)
    CMP W9, W1
    BLT map_frame_not_found_user ; jump if it is an user page

      ; kernel page and not found, panic
      JUMP #0
    
    map_frame_not_found_user:
      MV W9, #1
      JMPR W8   ; return

; ---------------------------------------------------------------------------
; page_release: returning user-page release helper (F2-02, zesh#18)
;
; In:  W7 = target PCB kernel virtual address
;      W6 = target page-table kernel virtual address (must be W7 + 80)
;      W8 = kernel continuation, returned to with JMPR W8
;      SP = mapped kernel stack (descending), at least 48 free bytes below it
; Out: W9 = 0 all user pages released, pages_used = 0
;      W9 = 5 invalid layout, count or frame; nothing was released
; Preserves W0-W4, W8, K0, K1, UPTR, KPTR, SP, exception registers and the
; non-comparison SR bits. Clobbers W5, W6, W7, W9 and the comparison flags.
; Never touches process identity, family links, flags, saved context,
; status memory or scheduling state.
;
; Stack frame after the prologue (48 bytes):
;   SP+0  scratch: address of the PTE being checked
;   SP+4  bitmap kernel virtual address
;   SP+8  address of target pages_used (PCB + 76)
;   SP+12 return address of page_release_check4 / page_release_one4
;   SP+16 unused (kept so the frame size stays 48 bytes)
;   SP+20 K1, SP+24 K0, SP+28 W4, SP+32 W3, SP+36 W2, SP+40 W1, SP+44 W0
; Working registers: W0 = table base, W1 = low block address,
;   W2 = high block top address, W3 = valid count (phase 1) / remaining
;   count (phase 2), W4 = valid-bit mask, W9 = 4 in the scan loops,
;   K0 = number of physical frames, K1 = internal link.
;
; Traversal: both phases walk the table in blocks of 4 PTEs from both ends.
; The low block is [W1, W1+12], the high block is [W2-12, W2]. The table has
; 0xC0000 = 8 * 0x18000 entries, so the two blocks never overlap and the
; pointers cross exactly (W1 > W2) after 0x18000 iterations: every PTE is
; visited at most once per phase. A block whose OR has no valid bit is skipped;
; only blocks containing a valid PTE are examined entry by entry.
; Phase 1 always walks the whole table, because a count that is lower than the
; number of valid PTEs can only be detected there. Phase 2 stops as soon as the
; remaining count is 0: phase 1 already proved that no valid PTE is left, so
; its cost does not depend on the number of pages.
; Duplicate frames inside the table are not checked: map_page only hands out
; free frames, and releasing the same frame twice is harmless (the AND clear is
; idempotent and the count check still applies). Like xv6 uvmunmap, the helper
; trusts the allocator for this and checks only what can corrupt other owners.
; ---------------------------------------------------------------------------
page_release:
  MV W9, #4
  SUB SP, SP, W9
  STORE W0, SP
  SUB SP, SP, W9
  STORE W1, SP
  SUB SP, SP, W9
  STORE W2, SP
  SUB SP, SP, W9
  STORE W3, SP
  SUB SP, SP, W9
  STORE W4, SP
  SUB SP, SP, W9
  STORE K0, SP
  SUB SP, SP, W9
  STORE K1, SP
  MV W9, #20
  SUB SP, SP, W9          ; five local slots

  MV W5, #0xC000
  MV W9, #16
  SHL W5, W5, W9          ; W5 = kernel boundary 0xC0000000

  ; W7 must be the exact base of a PCB slot below max_processes
  MV W0, #0x4024          ; #0x4024 pcb_vector
  ADD W0, W5, W0          ; W0 = pcb_v virtual address
  CMP W7, W0
  BLT page_release_fail

  SUB W1, W7, W0          ; W1 = byte offset into pcb_v
  MV W2, #0x30
  MV W9, #16
  SHL W2, W2, W9
  MV W9, #0x50
  ADD W2, W2, W9          ; W2 = pcb_size 0x300050
  UDIV W3, W1, W2         ; W3 = slot index
  MUL W4, W3, W2
  CMP W4, W1
  BEQ #2
  JUMP page_release_fail  ; not aligned to a PCB base

  MV W4, #0x4000          ; #0x4000 max_processes
  ADD W4, W5, W4
  LOAD W4, W4
  CMP W3, W4
  BLT #2
  JUMP page_release_fail  ; slot index >= max_processes
  MV W4, #256
  CMP W3, W4
  BLT #2
  JUMP page_release_fail  ; slot beyond the reserved PCB vector

  MV W4, #80
  ADD W4, W7, W4
  CMP W6, W4
  BEQ #2
  JUMP page_release_fail  ; W6 is not this PCB's page table

  MV W4, #76
  ADD W4, W7, W4          ; W4 = &pages_used
  MV W9, #8
  ADD W9, SP, W9
  STORE W4, W9            ; SP+8 = &pages_used

  ; MV sign-extends #0x9024 to 0xFFFF9024 (-0x6FDC), so the high half is
  ; 0x3011, not 0x3010: 0x30110000 - 0x6FDC = 0x30109024. Do not "fix" it.
  MV W4, #0x3011
  MV W9, #16
  SHL W4, W4, W9
  MV W9, #0x9024
  ADD W4, W4, W9          ; W4 = 0x30109024 = bitmap physical address
  ADD W4, W5, W4          ; W4 = bitmap virtual address
  MV W9, #4
  ADD W9, SP, W9
  STORE W4, W9            ; SP+4 = bitmap

  ; K0 = number of physical frames (memory_size 0 encodes 4 GiB)
  MV K0, #0x400C          ; #0x400C memory_size
  ADD K0, W5, K0
  LOAD K0, K0
  MV W9, #0
  CMP K0, W9
  BEQ page_release_mem_4gb
  MV W9, #-12
  SHL K0, K0, W9
  JUMP page_release_mem_done
  page_release_mem_4gb:
    MV K0, #1
    MV W9, #20
    SHL K0, K0, W9        ; 0x100000 frames
  page_release_mem_done:

  MV W0, #0
  ADD W0, W6, W0          ; W0 = table base

  ; Phase 1: read-only preflight of the whole table, from both ends
  MV W1, #0
  ADD W1, W0, W1          ; W1 = first low block
  MV W2, #0x30
  MV W9, #16
  SHL W2, W2, W9
  MV W9, #4
  SUB W2, W2, W9
  ADD W2, W0, W2          ; W2 = last PTE address (index 0xBFFFF)
  MV W3, #0               ; W3 = valid PTEs seen
  MV W4, #1
  MV W9, #20
  SHL W4, W4, W9          ; W4 = valid-bit mask (bit 20)
  MV W9, #4               ; W9 = PTE step

  page_release_pre_loop:
    CMP W1, W2
    BGT page_release_pre_done   ; low crossed high: every entry visited once

    LOAD W5, W1                 ; OR of the low block
    ADD W7, W1, W9
    LOAD W6, W7
    OR W5, W5, W6
    ADD W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    ADD W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    AND W5, W5, W4
    CMP W5, W4
    BLT page_release_pre_high   ; no valid PTE in the low block
    MV W5, #0
    ADD W5, W1, W5              ; W5 = low block base
    MV K1, #4
    ADD K1, PC, K1
    JUMP page_release_check4

  page_release_pre_high:
    LOAD W5, W2                 ; OR of the high block
    SUB W7, W2, W9
    LOAD W6, W7
    OR W5, W5, W6
    SUB W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    SUB W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    AND W5, W5, W4
    CMP W5, W4
    BLT page_release_pre_step   ; no valid PTE in the high block
    MV W5, #12
    SUB W5, W2, W5              ; W5 = high block base
    MV K1, #4
    ADD K1, PC, K1
    JUMP page_release_check4

  page_release_pre_step:
    MV W5, #16
    ADD W1, W1, W5
    SUB W2, W2, W5
    JUMP page_release_pre_loop

  page_release_pre_done:
  MV W9, #8
  ADD W9, SP, W9
  LOAD W9, W9
  LOAD W9, W9             ; W9 = persisted pages_used
  CMP W3, W9
  BEQ #2
  JUMP page_release_fail  ; count disagrees with the table (either direction)

  ; Phase 2: release with the same traversal; W3 = remaining count
  MV W1, #0
  ADD W1, W0, W1
  MV W2, #0x30
  MV W9, #16
  SHL W2, W2, W9
  MV W9, #4
  SUB W2, W2, W9
  ADD W2, W0, W2
  MV W9, #4               ; W4 still holds the valid-bit mask

  page_release_rel_loop:
    MV W5, #0
    CMP W3, W5
    BEQ page_release_rel_done   ; count is 0: phase 1 proved no valid PTE is left
    CMP W1, W2
    BGT page_release_rel_done

    LOAD W5, W1
    ADD W7, W1, W9
    LOAD W6, W7
    OR W5, W5, W6
    ADD W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    ADD W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    AND W5, W5, W4
    CMP W5, W4
    BLT page_release_rel_high
    MV W5, #0
    ADD W5, W1, W5
    MV K1, #4
    ADD K1, PC, K1
    JUMP page_release_one4      ; release the low block

  page_release_rel_high:
    LOAD W5, W2
    SUB W7, W2, W9
    LOAD W6, W7
    OR W5, W5, W6
    SUB W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    SUB W7, W7, W9
    LOAD W6, W7
    OR W5, W5, W6
    AND W5, W5, W4
    CMP W5, W4
    BLT page_release_rel_step
    MV W5, #12
    SUB W5, W2, W5
    MV K1, #4
    ADD K1, PC, K1
    JUMP page_release_one4      ; release the high block

  page_release_rel_step:
    MV W5, #16
    ADD W1, W1, W5
    SUB W2, W2, W5
    JUMP page_release_rel_loop

  page_release_rel_done:
  MV W9, #8
  ADD W9, SP, W9
  LOAD W9, W9
  LOAD W9, W9             ; W9 = persisted pages_used after release
  MV W5, #0
  CMP W9, W5
  BEQ #2
  JUMP page_release_fail  ; unexpected after preflight: never report success
  MV W9, #0
  JUMP page_release_return

  page_release_fail:
    MV W9, #5

  page_release_return:
    MV W5, #20
    ADD SP, SP, W5        ; drop local slots
    MV W5, #4
    LOAD K1, SP
    ADD SP, SP, W5
    LOAD K0, SP
    ADD SP, SP, W5
    LOAD W4, SP
    ADD SP, SP, W5
    LOAD W3, SP
    ADD SP, SP, W5
    LOAD W2, SP
    ADD SP, SP, W5
    LOAD W1, SP
    ADD SP, SP, W5
    LOAD W0, SP
    ADD SP, SP, W5
    JMPR W8               ; return to the caller's continuation


; page_release_check4 / page_release_one4: run page_release_check or
; page_release_one on the 4 PTEs starting at W5 (lowest address first).
; In: W5 = block base, K1 = return address. On return W4 = valid-bit mask
; and W9 = 4 again, as the scan loops expect. Uses SP+12.
page_release_check4:
  MV W9, #12
  ADD W9, SP, W9
  STORE K1, W9            ; SP+12 = return address
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_check ; entry 0
  MV W9, #4
  ADD W5, W5, W9
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_check ; entry 1
  MV W9, #4
  ADD W5, W5, W9
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_check ; entry 2
  MV W9, #4
  ADD W5, W5, W9
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_check ; entry 3
  JUMP page_release_block_return

page_release_one4:
  MV W9, #12
  ADD W9, SP, W9
  STORE K1, W9            ; SP+12 = return address
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_one   ; entry 0
  MV W9, #4
  ADD W5, W5, W9
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_one   ; entry 1
  MV W9, #4
  ADD W5, W5, W9
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_one   ; entry 2
  MV W9, #4
  ADD W5, W5, W9
  MV K1, #4
  ADD K1, PC, K1
  JUMP page_release_one   ; entry 3

page_release_block_return:
  MV W4, #1
  MV W9, #20
  SHL W4, W4, W9          ; W4 = valid-bit mask
  MV W9, #12
  ADD W9, SP, W9
  LOAD K1, W9
  MV W9, #4               ; W9 = PTE step
  JMPR K1


; page_release_check: phase-1 check of one PTE (read-only).
; In: W5 = PTE address, K1 = return address. W5 is preserved on return.
; Uses W4, W6, W7, W9 and SP+0.
; Valid PTE: W3 += 1 and frame checks; any violation jumps to page_release_fail.
page_release_check:
  LOAD W6, W5
  MV W7, #11
  SHL W6, W6, W7
  MV W7, #-11
  SHL W6, W6, W7          ; W6 = valid bit (20) and frame id (0-19)
  MV W7, #-20
  SHL W7, W6, W7          ; W7 = valid bit
  MV W9, #1
  CMP W7, W9
  BEQ #2
  JMPR K1                 ; invalid PTE: nothing to check

  ADD W3, W3, W9          ; one more valid PTE
  STORE W5, SP            ; SP+0 = address of this PTE

  MV W7, #12
  SHL W7, W6, W7
  MV W9, #-12
  SHL W7, W7, W9          ; W7 = frame id
  CMP W7, K0
  BLT #2
  JUMP page_release_fail  ; frame outside physical memory

  MV W9, #4
  MV W4, #16
  SHL W9, W9, W4          ; W9 = 0x40000, first non-reserved frame
  CMP W7, W9
  BLT page_release_fail   ; reserved frame (kernel, PCBs, tables, bitmap)

  MV W9, #4
  ADD W9, SP, W9
  LOAD W9, W9             ; W9 = bitmap address
  MV W4, #-5
  SHL W4, W7, W4
  MV W5, #2
  SHL W4, W4, W5
  ADD W9, W9, W4
  LOAD W9, W9             ; W9 = bitmap word holding the frame
  MV W4, #31
  AND W7, W7, W4          ; W7 = bit index
  MV W4, #0
  SUB W7, W4, W7          ; W7 = -bit index
  SHL W9, W9, W7          ; W9 = word >> bit index
  MV W4, #1
  AND W9, W9, W4
  CMP W9, W4
  BEQ #2
  JUMP page_release_fail  ; frame already free in the bitmap

  LOAD W5, SP             ; restore the PTE address for the caller
  JMPR K1


; page_release_one: phase-2 release of one PTE.
; In: W5 = PTE address, K1 = return address, W3 = remaining count.
; Valid PTE: clear its bitmap bit (AND with complement), invalidate the PTE
; and persist pages_used - 1. W5 is preserved. Uses W4, W6, W7, W9.
page_release_one:
  LOAD W6, W5
  MV W7, #11
  SHL W6, W6, W7
  MV W7, #-11
  SHL W6, W6, W7          ; W6 = valid bit and frame id
  MV W7, #-20
  SHL W7, W6, W7
  MV W9, #1
  CMP W7, W9
  BEQ #2
  JMPR K1                 ; invalid PTE: nothing to release

  MV W7, #0
  CMP W3, W7
  BEQ page_release_fail   ; unexpected: count already zero, no underflow

  MV W7, #12
  SHL W6, W6, W7
  MV W7, #-12
  SHL W6, W6, W7          ; W6 = frame id

  MV W9, #4
  ADD W9, SP, W9
  LOAD W9, W9             ; W9 = bitmap address
  MV W7, #-5
  SHL W7, W6, W7
  MV W4, #2
  SHL W7, W7, W4
  ADD W9, W9, W7          ; W9 = bitmap word address
  MV W7, #31
  AND W6, W6, W7          ; W6 = bit index
  MV W7, #1
  SHL W7, W7, W6          ; W7 = 1 << bit index
  MV W6, #-1
  XOR W7, W7, W6          ; W7 = ~(1 << bit index)
  LOAD W6, W9
  AND W6, W6, W7
  STORE W6, W9            ; clear only this frame's bit

  MV W6, #0
  STORE W6, W5            ; invalidate the PTE

  MV W6, #1
  SUB W3, W3, W6
  MV W6, #8
  ADD W6, SP, W6
  LOAD W6, W6
  STORE W3, W6            ; persist pages_used - 1
  JMPR K1


; ---------------------------------------------------------------------------
; F2-10 image and event helpers. Callers: init (F2-15/F2-19) and exec
; (F2-14/F2-18/F2-22). Both follow the page_release linkage: W8 = kernel
; continuation, return with JMPR W8, result in W9. Callers run in kernel mode
; with the MMU on, interrupts off and SP on the kernel stack.
; ---------------------------------------------------------------------------

; image_validate(image_id): read-only check that image_id names the current,
; well-formed, fully mapped image in the protected window.
; In:  W9 = requested ImageID, W8 = continuation.
; Out: W9 = 0 accepted (W7 = payload length), 1 invalid-image,
;      2 image-unavailable or 5 invalid-layout (DiagnosticReason values).
; Preserves W0-W4, W8, K0, K1, UPTR, KPTR and SP; clobbers W5-W7, W9 and
; the comparison flags. Uses 5 words below SP. Stores nothing else.
; Each check reads only words that earlier checks made safe to read: the
; window is read last, after every page it covers is known to be mapped.
image_validate:
  MV W5, #4
  SUB SP, SP, W5
  STORE W0, SP
  SUB SP, SP, W5
  STORE W1, SP
  SUB SP, SP, W5
  STORE W2, SP
  SUB SP, SP, W5
  STORE W3, SP
  SUB SP, SP, W5
  STORE W4, SP

  MV W2, #0
  ADD W1, W9, W2          ; W1 = requested ImageID

  ; 1. physical backing must reach the 1 GiB layout end (memory_size 0 = 4 GiB)
  MV W2, #0xC000
  MV W3, #16
  SHL W2, W2, W3          ; W2 = kernel boundary 0xC0000000
  MV W3, #0x400C          ; #0x400C memory_size
  ADD W2, W2, W3
  LOAD W2, W2             ; W2 = memory_size
  MV W3, #0
  CMP W2, W3
  BEQ image_validate_backing_ok
  MV W3, #0x4000
  MV W4, #16
  SHL W3, W3, W4          ; W3 = 0x40000000 = physical layout end
  CMP W2, W3
  BLT image_validate_layout
  image_validate_backing_ok:

  ; MV sign-extends #0xFFFD to 0xFFFFFFFD; shifting left by 16 drops the
  ; extension, so W0 = 0xFFFD0000 = control map virtual (physical 0x3FFD0000).
  MV W0, #0xFFFD
  MV W3, #16
  SHL W0, W0, W3          ; W0 = control map base

  ; 2. bootstrap magic 0x46324331 at +0x00 and version 1 at +0x04
  LOAD W2, W0
  MV W3, #0x4632
  MV W4, #16
  SHL W3, W3, W4
  MV W4, #0x4331
  ADD W3, W3, W4          ; W3 = 0x46324331
  CMP W2, W3
  BEQ #2
  JUMP image_validate_layout
  MV W3, #0x04
  ADD W2, W0, W3
  LOAD W2, W2             ; W2 = bootstrap.version
  MV W3, #1
  CMP W2, W3
  BEQ #2
  JUMP image_validate_layout

  ; 3. host bootstrap-ready at +0x0C
  MV W3, #0x0C
  ADD W2, W0, W3
  LOAD W2, W2
  MV W3, #1
  CMP W2, W3
  BEQ #2
  JUMP image_validate_unavailable

  ; 4. kernel status version 1 at +0x100
  MV W3, #0x100
  ADD W2, W0, W3
  LOAD W2, W2
  MV W3, #1
  CMP W2, W3
  BEQ #2
  JUMP image_validate_layout

  ; 5. kernel status ready at +0x108
  MV W3, #0x108
  ADD W2, W0, W3
  LOAD W2, W2
  MV W3, #1
  CMP W2, W3
  BEQ #2
  JUMP image_validate_unavailable

  ; 6. the requested ImageID is nonzero
  MV W3, #0
  CMP W1, W3
  BEQ image_validate_unavailable

  ; 7. descriptor lifecycle Valid at +0x138 (tokens are ignored on purpose)
  MV W3, #0x138
  ADD W2, W0, W3
  LOAD W2, W2
  MV W3, #1
  CMP W2, W3
  BEQ #2
  JUMP image_validate_unavailable

  ; 8. descriptor ImageID at +0x120 equals the requested one
  MV W3, #0x120
  ADD W2, W0, W3
  LOAD W2, W2
  CMP W2, W1
  BEQ #2
  JUMP image_validate_unavailable

  ; 9. descriptor physical base at +0x128 is the fixed window 0x3FFE0000
  MV W3, #0x128
  ADD W2, W0, W3
  LOAD W2, W2
  MV W3, #0x3FFE
  MV W4, #16
  SHL W3, W3, W4          ; W3 = 0x3FFE0000
  CMP W2, W3
  BEQ #2
  JUMP image_validate_invalid

  ; 10. payload length at +0x124: nonzero, multiple of 4, at most 65532
  MV W3, #0x124
  ADD W2, W0, W3
  LOAD W7, W2             ; W7 = payload length
  MV W3, #0
  CMP W7, W3
  BEQ image_validate_invalid
  MV W3, #3
  AND W2, W7, W3
  MV W3, #0
  CMP W2, W3
  BEQ #2
  JUMP image_validate_invalid
  MV W3, #1
  MV W4, #16
  SHL W3, W3, W4
  MV W4, #4
  SUB W3, W3, W4          ; W3 = 0xFFFC = 65532
  CMP W7, W3
  BGT image_validate_invalid

  ; 11. every window page covered by prefix + payload maps to its own frame.
  ; W2 = pages = (4 + length + 0xFFF) >> 12, 1..16 after check 10.
  MV W3, #0x1003
  ADD W2, W7, W3
  MV W3, #-12
  SHL W2, W2, W3
  ; W3 = KPTR word of the first window page, read through the kernel window:
  ; KPTR + 0xC0000000 + 0x3FFE0 * 4.
  MV W3, #0xC000
  MV W4, #16
  SHL W3, W3, W4
  ADD W3, KPTR, W3
  MV W4, #0x3FFE
  MV W5, #6
  SHL W4, W4, W5          ; W4 = 0xFFF80 = 0x3FFE0 * 4
  ADD W3, W3, W4
  ; W4 = expected PTE bits: valid bit 20 | frame 0x3FFE0 (+1 per page)
  MV W4, #0x3FFE
  MV W5, #4
  SHL W4, W4, W5          ; W4 = 0x3FFE0
  MV W6, #0x10
  MV W5, #16
  SHL W6, W6, W5          ; W6 = 0x100000 = valid bit
  OR W4, W4, W6
  ADD W5, W6, W6
  MV W9, #1
  SUB W5, W5, W9          ; W5 = 0x1FFFFF = valid bit and frame field
  image_validate_map_loop:
    LOAD W6, W3           ; KPTR word only; the window itself is not touched
    AND W6, W6, W5
    CMP W6, W4
    BEQ #2
    JUMP image_validate_layout
    MV W9, #4
    ADD W3, W3, W9        ; next KPTR word
    MV W9, #1
    ADD W4, W4, W9        ; next expected frame
    SUB W2, W2, W9
    MV W9, #0
    CMP W2, W9
    BGT image_validate_map_loop

  ; 12. the window length prefix equals the descriptor length.
  ; MV sign-extends #0xFFFE; the shift drops it: W2 = 0xFFFE0000.
  MV W2, #0xFFFE
  MV W3, #16
  SHL W2, W2, W3          ; W2 = image window virtual (physical 0x3FFE0000)
  LOAD W2, W2             ; W2 = length prefix
  CMP W2, W7
  BEQ #2
  JUMP image_validate_invalid

  MV W9, #0               ; accepted; W7 = payload length
  JUMP image_validate_return

  image_validate_layout:
    MV W9, #5
    JUMP image_validate_return
  image_validate_unavailable:
    MV W9, #2
    JUMP image_validate_return
  image_validate_invalid:
    MV W9, #1

  image_validate_return:
    MV W5, #4
    LOAD W4, SP
    ADD SP, SP, W5
    LOAD W3, SP
    ADD SP, SP, W5
    LOAD W2, SP
    ADD SP, SP, W5
    LOAD W1, SP
    ADD SP, SP, W5
    LOAD W0, SP
    ADD SP, SP, W5
    JMPR W8               ; return to the caller's continuation


; event_publish(kind, pid, image_id, reason, request_id): publish one
; lifecycle event into the F2-01 event slot (control +0x180).
; In:  W7 = event slot virtual address (must be 0xFFFD0180), W5 = kind
;      (1 init-created, 2 init-failed, 3 exec-started, 4 exec-succeeded,
;      5 exec-failed), W0 = PID, W1 = ImageID, W2 = reason, W3 = RequestID,
;      W8 = continuation.
; Out: W9 = 0 published (W6 = new valid token), 5 invalid slot, kind or token
;      exhaustion, 6 slot busy (an unacknowledged event is still there).
; Every check precedes the first store, so 5 and 6 leave the slot unchanged.
; The valid token is the last store: until then valid == ack and the reader
; does not consume the slot. The ack word (+0x18) belongs to the reader and
; is never written. Preserves W0-W4, W8, K0, K1, UPTR, KPTR and SP; clobbers
; W5-W7, W9 and the comparison flags. Uses no stack.
event_publish:
  ; MV sign-extends #0xFFFD; the shift drops it: W9 = 0xFFFD0180.
  MV W9, #0xFFFD
  MV W6, #16
  SHL W9, W9, W6
  MV W6, #0x180
  ADD W9, W9, W6          ; W9 = event slot virtual (physical 0x3FFD0180)
  CMP W7, W9
  BEQ #2
  JUMP event_publish_invalid

  MV W9, #1
  CMP W5, W9
  BLT event_publish_invalid   ; kind 0
  MV W9, #5
  CMP W5, W9
  BGT event_publish_invalid   ; kind above exec-failed

  MV W9, #0x14
  ADD W9, W7, W9
  LOAD W6, W9             ; W6 = current valid token
  MV W9, #0x18
  ADD W9, W7, W9
  LOAD W9, W9             ; W9 = ack token
  CMP W6, W9
  BEQ #2
  JUMP event_publish_busy     ; never overwrite an unconsumed event

  MV W9, #1
  ADD W6, W6, W9          ; W6 = next token
  MV W9, #0
  CMP W6, W9
  BEQ event_publish_invalid   ; wraparound would reuse the "never published" 0

  STORE W5, W7            ; +0x00 kind
  MV W9, #4
  ADD W5, W7, W9
  STORE W2, W5            ; +0x04 reason
  ADD W5, W5, W9
  STORE W0, W5            ; +0x08 PID
  ADD W5, W5, W9
  STORE W1, W5            ; +0x0C ImageID
  ADD W5, W5, W9
  STORE W3, W5            ; +0x10 RequestID
  MV W9, #0x1C
  ADD W5, W7, W9
  MV W9, #0
  STORE W9, W5            ; +0x1C reserved zero
  MV W9, #0x14
  ADD W5, W7, W9
  STORE W6, W5            ; +0x14 valid token: the publication, last store
  MV W9, #0
  JMPR W8

  event_publish_invalid:
    MV W9, #5
    JMPR W8
  event_publish_busy:
    MV W9, #6
    JMPR W8

; Console ring primitives (F1-05, refs #57; layout INT-06 #48 §3.2).
; The console frame is kernel virtual 0xF012A000 (physical 0x3012A000). Both
; rings are 1024-byte byte rings with monotonic 32-bit head/tail counters:
; byte index = counter & 0x3FF, empty = head == tail, full = head - tail == 1024.
; The TUI produces CON_IN and consumes CON_OUT through the machine accessors;
; these helpers are the kernel side. A producer stores the bytes before it
; advances head; a consumer copies the bytes before it advances tail.
; ABI (same as image_validate/event_publish): kernel mode, MMU on, interrupts
; disabled, W8 = continuation, result in W9. Preserved: W0-W4, W8, K0, K1,
; UPTR, KPTR, SP, ECR, ESA, ESR, EPC, EFA and the SR bits other than the
; comparison flags. Clobbered: W5, W6, W7, W9 and the comparison flags.
; MV sign-extends #0xA000 to 0xFFFFA000 (-0x6000), so the high half is
; 0xF013: 0xF0130000 - 0x6000 = 0xF012A000.

; con_in_pending: bytes waiting in the input ring.
; Out: W9 = CON_IN_HEAD - CON_IN_TAIL. Uses no stack and stores nothing.
con_in_pending:
  MV W5, #0xF013
  MV W6, #16
  SHL W5, W5, W6
  MV W6, #0xA000
  ADD W5, W5, W6          ; W5 = console frame
  LOAD W6, W5             ; W6 = CON_IN_HEAD
  MV W7, #4
  ADD W7, W5, W7
  LOAD W7, W7             ; W7 = CON_IN_TAIL
  SUB W9, W6, W7
  JMPR W8

; con_in_flags: the CON_IN_FLAGS word, written only by the TUI.
; Out: W9 = flags (bit 0 EOF, bit 1 DATA, bit 2 ATTACHED). Uses no stack and
; stores nothing.
con_in_flags:
  MV W5, #0xF013
  MV W6, #16
  SHL W5, W5, W6
  MV W6, #0xA000
  ADD W5, W5, W6          ; W5 = console frame
  MV W6, #8
  ADD W6, W5, W6
  LOAD W9, W6             ; W9 = CON_IN_FLAGS
  JMPR W8

; con_in_pop(dst, max): move bytes from the input ring to dst.
; In:  W7 = destination virtual address, W6 = maximum byte count.
; Out: W9 = bytes copied = the next min(max, pending) bytes, stopping after the
;      first LF (0x0A), which is copied and counted. CON_IN_TAIL advances by
;      W9 with one store, after the last byte is copied; when W9 = 0 (max 0
;      or empty ring) nothing is stored. W7 ends one past the last byte copied.
;      Counters claiming more than 1024 pending bytes (a tail moved past head
;      is corruption) read as empty: nothing is copied and CON_IN_TAIL is
;      unchanged, so the kernel never replays stale ring bytes.
; The caller guarantees [dst, dst + max) is mapped and writable: the kernel
; has no nested exception handling. CON_IN_HEAD is read once, so bytes the
; TUI publishes during the call are left for the next one.
; Stack: pushes W0-W4 (20 bytes); every return pops them.
con_in_pop:
  MV W5, #4
  SUB SP, SP, W5
  STORE W0, SP
  SUB SP, SP, W5
  STORE W1, SP
  SUB SP, SP, W5
  STORE W2, SP
  SUB SP, SP, W5
  STORE W3, SP
  SUB SP, SP, W5
  STORE W4, SP

  MV W0, #0xF013
  MV W5, #16
  SHL W0, W0, W5
  MV W5, #0xA000
  ADD W0, W0, W5          ; W0 = console frame
  LOAD W1, W0             ; W1 = CON_IN_HEAD snapshot
  MV W5, #4
  ADD W5, W0, W5
  LOAD W2, W5             ; W2 = cursor = CON_IN_TAIL
  MV W5, #0
  ADD W3, W2, W5          ; W3 = CON_IN_TAIL on entry
  SUB W9, W1, W2          ; W9 = pending
  MV W5, #0x400
  CMP W9, W5
  BGT con_in_pop_done     ; corrupt counters read as empty
  MV W5, #0x10
  ADD W0, W0, W5          ; W0 = CON_IN_BUF

  con_in_pop_loop:
    MV W5, #0
    CMP W6, W5
    BEQ con_in_pop_done   ; max reached
    CMP W2, W1
    BEQ con_in_pop_done   ; ring empty
    MV W5, #0x3FF
    AND W4, W2, W5
    ADD W4, W0, W4        ; W4 = &CON_IN_BUF[cursor & 0x3FF]
    LDB W4, W4
    STRB W4, W7
    MV W5, #1
    ADD W7, W7, W5
    ADD W2, W2, W5
    SUB W6, W6, W5
    MV W5, #0x0A
    CMP W4, W5
    BEQ con_in_pop_done   ; the LF ends the line
    JUMP con_in_pop_loop

  con_in_pop_done:
    SUB W9, W2, W3        ; W9 = bytes copied
    MV W5, #0
    CMP W9, W5
    BEQ con_in_pop_return
    MV W5, #0x0C
    SUB W5, W0, W5        ; W5 = &CON_IN_TAIL (CON_IN_BUF - 0x0C)
    STORE W2, W5          ; consume: the only store outside the stack

  con_in_pop_return:
    MV W5, #4
    LOAD W4, SP
    ADD SP, SP, W5
    LOAD W3, SP
    ADD SP, SP, W5
    LOAD W2, SP
    ADD SP, SP, W5
    LOAD W1, SP
    ADD SP, SP, W5
    LOAD W0, SP
    ADD SP, SP, W5
    JMPR W8

; con_out_free: free bytes in the output ring.
; Out: W9 = 1024 - (CON_OUT_HEAD - CON_OUT_TAIL), or 0 when the counters
;      claim more than 1024 used bytes (a tail moved past head is treated as
;      full, so the kernel never overwrites undrained output). Uses no stack
;      and stores nothing.
con_out_free:
  MV W5, #0xF013
  MV W6, #16
  SHL W5, W5, W6
  MV W6, #0xA000
  ADD W5, W5, W6          ; W5 = console frame
  MV W6, #0x410
  ADD W6, W5, W6
  LOAD W7, W6             ; W7 = CON_OUT_HEAD
  MV W6, #0x414
  ADD W6, W5, W6
  LOAD W6, W6             ; W6 = CON_OUT_TAIL
  SUB W7, W7, W6          ; W7 = used
  MV W9, #0x400
  CMP W7, W9
  BGT con_out_free_none
  SUB W9, W9, W7
  JMPR W8
  con_out_free_none:
    MV W9, #0
    JMPR W8

; con_out_push(src, length): all-or-nothing copy into the output ring.
; In:  W7 = source virtual address, W6 = length.
; Out: W9 = length when it fits in con_out_free: the bytes are copied, then
;      CON_OUT_HEAD advances by length as the last store (length 0 stores
;      nothing). W9 = -3 (ENOSPC, contracts.md §3.4) when it does not fit:
;      no byte is copied, CON_OUT_HEAD is unchanged and CON_OUT_FLAGS bit 0
;      (OVERFLOW, diagnostic) is set. The kernel never clears OVERFLOW.
; The caller guarantees [src, src + length) is mapped and enforces
; MAX_XFER. W7 ends one past the last byte copied.
; Stack: pushes W0-W4 (20 bytes); every return pops them.
con_out_push:
  MV W5, #4
  SUB SP, SP, W5
  STORE W0, SP
  SUB SP, SP, W5
  STORE W1, SP
  SUB SP, SP, W5
  STORE W2, SP
  SUB SP, SP, W5
  STORE W3, SP
  SUB SP, SP, W5
  STORE W4, SP

  MV W0, #0xF013
  MV W5, #16
  SHL W0, W0, W5
  MV W5, #0xA000
  ADD W0, W0, W5          ; W0 = console frame
  MV W5, #0x410
  ADD W0, W0, W5          ; W0 = &CON_OUT_HEAD
  LOAD W1, W0             ; W1 = cursor = CON_OUT_HEAD
  MV W5, #4
  ADD W5, W0, W5
  LOAD W2, W5             ; W2 = CON_OUT_TAIL
  SUB W2, W1, W2          ; W2 = used
  MV W3, #0x400
  CMP W2, W3
  BGT con_out_push_full   ; corrupt counters read as full
  SUB W3, W3, W2          ; W3 = free
  CMP W6, W3
  BGT con_out_push_full

  MV W5, #0
  ADD W3, W1, W5          ; W3 = CON_OUT_HEAD on entry
  MV W2, #0x10
  ADD W2, W0, W2          ; W2 = CON_OUT_BUF (&CON_OUT_HEAD + 0x10)

  con_out_push_loop:
    MV W5, #0
    CMP W6, W5
    BEQ con_out_push_publish
    LDB W4, W7
    MV W5, #0x3FF
    AND W5, W1, W5
    ADD W5, W2, W5        ; W5 = &CON_OUT_BUF[cursor & 0x3FF]
    STRB W4, W5
    MV W5, #1
    ADD W7, W7, W5
    ADD W1, W1, W5
    SUB W6, W6, W5
    JUMP con_out_push_loop

  con_out_push_publish:
    SUB W9, W1, W3        ; W9 = length
    MV W5, #0
    CMP W9, W5
    BEQ con_out_push_return
    STORE W1, W0          ; publish: CON_OUT_HEAD is the last store
    JUMP con_out_push_return

  con_out_push_full:
    MV W5, #8
    ADD W5, W0, W5        ; W5 = &CON_OUT_FLAGS
    LOAD W4, W5
    MV W3, #1
    OR W4, W4, W3
    STORE W4, W5          ; OVERFLOW
    MV W9, #-3

  con_out_push_return:
    MV W5, #4
    LOAD W4, SP
    ADD SP, SP, W5
    LOAD W3, SP
    ADD SP, SP, W5
    LOAD W2, SP
    ADD SP, SP, W5
    LOAD W1, SP
    ADD SP, SP, W5
    LOAD W0, SP
    ADD SP, SP, W5
    JMPR W8

; console_dispatch continues jumpToHandler for cause 6 (consoleInt, F1-05),
; appended here so no existing label moves. W0 = 5 and W1 = 1 on entry.
console_dispatch:
    ADD W0 W0 W1

    CMP ECR W0
    BEQ console_int

    JUMP #0   ; invalid exception cause, panic

; PCB flags (offset 72): bit 0 is_mapped, bit 1 is_zombie, bit 2 is_waiting
; (owned by wait), bits 3-4 scheduler_state (0 running, 1 ready, 2 blocked),
; bit 5 console_wait (F1-05). A console reader is mapped, not a zombie, not
; is_waiting, blocked and console_wait: flags & 0x3F == 0x31.

; console_int: the host enqueued input or set EOF. Wakes at most one console
; reader per read that can now return without blocking, then schedules:
; schedule covers both a running process and the idle loop (running_pid = -1),
; where an MRET would never pick a ready reader.
; Reads available = LF bytes among the pending bytes, plus 1 for bytes after
; the last LF, plus 1 when CON_IN_FLAGS.EOF is set. A woken reader restarts
; read (con_block_reader rewinds its PC), so a reader woken for input that
; another reader consumed first simply blocks again. Counters that claim more
; than 1024 pending bytes come from a host bug and wake nobody. Waiters are
; woken in PID order; wait-blocked, zombie, unmapped and running PCBs are never
; written.
console_int:
    MV W1, #4
    ADD W8, PC, W1
    JUMP con_in_pending
    MV W5, #0
    ADD W0, W9, W5          ; W0 = pending, from one CON_IN_HEAD snapshot

    MV W1, #4
    ADD W8, PC, W1
    JUMP con_in_flags
    MV W5, #0
    ADD W1, W9, W5          ; W1 = CON_IN_FLAGS

    MV W5, #0x400
    CMP W0, W5
    BGT console_int_schedule ; corrupt counters: wake nobody

    ; W6 = CON_IN_BUF, W3 = cursor = CON_IN_TAIL, W7 = end = tail + pending.
    ; Only the kernel moves the tail, and the bytes below the snapshot are
    ; already published, so the scan is stable while the host enqueues more.
    MV W6, #0xF013
    MV W5, #16
    SHL W6, W6, W5
    MV W5, #0xA000
    ADD W6, W6, W5          ; W6 = console frame
    MV W5, #4
    ADD W5, W6, W5
    LOAD W3, W5             ; W3 = CON_IN_TAIL
    ADD W7, W3, W0          ; W7 = end
    MV W5, #0x10
    ADD W6, W6, W5          ; W6 = CON_IN_BUF

    MV W2, #0               ; W2 = reads available
    MV W4, #0x0A            ; W4 = last byte seen; LF means no partial line

    console_int_scan:
      CMP W3, W7
      BEQ console_int_scan_done
      MV W5, #0x3FF
      AND W4, W3, W5
      ADD W4, W6, W4
      LDB W4, W4            ; W4 = CON_IN_BUF[cursor & 0x3FF]
      MV W5, #1
      ADD W3, W3, W5
      MV W5, #0x0A
      CMP W4, W5
      BEQ console_int_scan_line
      JUMP console_int_scan
    console_int_scan_line:
      MV W5, #1
      ADD W2, W2, W5        ; one complete line
      JUMP console_int_scan

    console_int_scan_done:
    MV W5, #0x0A
    CMP W4, W5
    BEQ console_int_eof
    MV W5, #1
    ADD W2, W2, W5          ; bytes after the last LF

    console_int_eof:
    MV W5, #1
    AND W5, W1, W5
    MV W9, #0
    CMP W5, W9
    BEQ console_int_wake
    MV W5, #1
    ADD W2, W2, W5          ; EOF: one read returns 0

    console_int_wake:
    MV W8, #0xC000
    MV W5, #16
    SHL W8, W8, W5          ; W8 = kernel boundary
    MV W5, #0x4000          ; #0x4000 MAX_PROCESSES
    ADD W5, W8, W5
    LOAD W7, W5             ; W7 = MAX_PROCESSES
    MV W6, #0x30
    MV W5, #16
    SHL W6, W6, W5
    MV W5, #0x50
    ADD W6, W6, W5          ; W6 = PCB_SIZE (0x300050)
    MV W5, #0x4024          ; #0x4024 pcb_vector
    ADD W5, W8, W5
    MV W9, #72
    ADD W1, W5, W9          ; W1 = &pcb_v[0].flags
    MV W3, #0               ; W3 = pid

    console_int_wake_loop:
      MV W5, #0
      CMP W2, W5
      BEQ console_int_schedule ; every available read has a reader
      CMP W3, W7
      BEQ console_int_schedule ; every PCB visited
      LDB W4, W1            ; W4 = pcb_v[pid].flags
      MV W5, #0x3F
      AND W5, W4, W5
      MV W9, #0x31
      CMP W5, W9
      BEQ console_int_wake_one
      JUMP console_int_wake_next
    console_int_wake_one:
      MV W5, #-57           ; 0b11000111: clear console_wait and scheduler_state
      AND W4, W4, W5
      MV W5, #0x08          ; scheduler_state = ready
      OR W4, W4, W5
      STRB W4, W1
      MV W5, #1
      SUB W2, W2, W5
    console_int_wake_next:
      ADD W1, W1, W6
      MV W5, #1
      ADD W3, W3, W5
      JUMP console_int_wake_loop

    console_int_schedule:
    JUMP schedule

; con_block_reader: block the running process on console input (F1-05).
; read (F1-06) jumps here when con_in_pending is 0 and CON_IN_FLAGS.EOF is
; clear, after exception_supervisor saved the context. It moves the saved PC
; back to the SYSCALL, so a woken reader runs read again from the start with
; its saved registers; sets console_wait (bit 5) and scheduler_state = blocked,
; leaving is_waiting (bit 2, owned by wait) alone; and jumps to schedule.
; Never returns. Only console_int clears console_wait.
con_block_reader:
    MV W8, #0xC000
    MV W5, #16
    SHL W8, W8, W5          ; W8 = kernel boundary
    MV W5, #0x4010          ; #0x4010 running_pid
    ADD W5, W8, W5
    LOAD W9, W5             ; W9 = running_pid
    MV W1, #0x30
    MV W5, #16
    SHL W1, W1, W5
    MV W5, #0x50
    ADD W1, W1, W5          ; W1 = PCB_SIZE (0x300050)
    MUL W1, W9, W1
    MV W5, #0x4024          ; #0x4024 pcb_vector
    ADD W5, W8, W5
    ADD W1, W5, W1          ; W1 = &pcb_v[running_pid]

    MV W5, #60
    ADD W2, W1, W5          ; W2 = &pcb_v[running_pid].pc
    LOAD W3, W2
    MV W5, #4
    SUB W3, W3, W5
    STORE W3, W2            ; saved PC = the SYSCALL: read restarts on wake

    MV W5, #72
    ADD W2, W1, W5          ; W2 = &pcb_v[running_pid].flags
    LDB W3, W2
    MV W5, #-25             ; 0b11100111: clear scheduler_state
    AND W3, W3, W5
    MV W5, #0x30            ; console_wait | scheduler_state = blocked
    OR W3, W3, W5
    STRB W3, W2

    JUMP schedule


; result_publish(kind, pid, image_id, reason, request_id, termination_code):
; publish one terminal result into the F2-13 result slot (control +0x160).
; In:  W7 = result slot virtual address (must be 0xFFFD0160), W5 = kind
;      (1 load-ok, 2 load-failed, 3 init-created, 4 init-failed,
;       5 exec-succeeded, 6 exec-failed), W0 = PID, W1 = ImageID,
;      W2 = reason, W3 = RequestID, W4 = termination code, W8 = continuation.
; Out: W9 = 0 published, 5 invalid slot, kind or token exhaustion,
;      6 slot busy (an unacknowledged result is still there).
; The valid token is the last store. The ack word (+0x18) belongs to the
; result reader and is never written. Preserves W0-W4, W8, K0, K1, UPTR, KPTR
; and SP; clobbers W5-W7, W9 and the comparison flags. Uses no stack.
result_publish:
  ; MV sign-extends #0xFFFD; the shift drops it: W9 = 0xFFFD0160.
  MV W9, #0xFFFD
  MV W6, #16
  SHL W9, W9, W6
  MV W6, #0x160
  ADD W9, W9, W6          ; W9 = result slot virtual (physical 0x3FFD0160)
  CMP W7, W9
  BEQ #2
  JUMP result_publish_invalid

  MV W9, #1
  CMP W5, W9
  BLT result_publish_invalid   ; kind 0
  MV W9, #6
  CMP W5, W9
  BGT result_publish_invalid   ; kind above exec-failed

  MV W9, #0x14
  ADD W6, W7, W9
  LOAD W6, W6                  ; W6 = current valid token
  MV W9, #0x18
  ADD W9, W7, W9
  LOAD W9, W9                  ; W9 = ack token
  CMP W6, W9
  BEQ #2
  JUMP result_publish_busy     ; never overwrite an unconsumed result

  MV W9, #-1
  CMP W6, W9
  BEQ result_publish_invalid  ; wraparound would reuse the "never published" 0

  STORE W5, W7                ; +0x00 kind
  MV W9, #4
  ADD W6, W7, W9
  STORE W2, W6                ; +0x04 reason
  ADD W6, W6, W9
  STORE W0, W6                ; +0x08 PID
  ADD W6, W6, W9
  STORE W1, W6                ; +0x0C ImageID
  ADD W6, W6, W9
  STORE W3, W6                ; +0x10 RequestID
  MV W9, #0x1C
  ADD W6, W7, W9
  STORE W4, W6                ; +0x1C termination code
  MV W9, #0x14
  ADD W6, W7, W9
  LOAD W6, W6
  MV W9, #1
  ADD W6, W6, W9
  MV W9, #0x14
  ADD W9, W7, W9
  STORE W6, W9                ; +0x14 valid token: the publication, last store
  MV W9, #0
  JMPR W8

  result_publish_invalid:
    MV W9, #5
    JMPR W8
  result_publish_busy:
    MV W9, #6
    JMPR W8

; ---------------------------------------------------------------------------
; exec(image_id): syscall ID 5, preparation phase (F2-14, zesh#30).
;
; Replaces the caller's program with the loaded image named by image_id; the
; caller keeps its PID, PCB and family. This phase validates the image,
; publishes exec-started, releases the old pages and maps zeroed new pages,
; then stops at exec_pages_prepared. Every failure goes to exec_fail. F2-18
; continues from exec_pages_prepared (copy and resume), F2-22 from exec_fail.
;
; In:  from syscall_int with W9 = 5: kernel mode, MMU on, interrupts off, the
;      caller's context saved in pcb_v[running_pid]. The ImageID is the saved
;      W8 (PCB +52), because exception_supervisor reuses the live W8.
;
; Frame: SP = kernel_stack_pointer - 32 for the rest of the handler. Helpers
; restore SP and map_page uses no stack, so each field is at a fixed offset:
;   SP+0x00 PID                        SP+0x10 pages needed, 1-16
;   SP+0x04 ImageID                    SP+0x14 pages prepared (next page id)
;   SP+0x08 PCB kernel virtual address SP+0x18 stage, 0 while running
;   SP+0x0C payload length, 0 before acceptance   SP+0x1C reason
; Stages: 1 validation (reason = validator result 1, 2 or 5),
;         2 start-publication (reason = publisher result 5 or 6),
;         3 release (reason 5), 4 allocation (reason 3).
; ---------------------------------------------------------------------------
exec:
  MV K0, #0xC000
  MV W1, #16
  SHL K0, K0, W1          ; K0 = kernel boundary 0xC0000000

  MV W1, #0x4010          ; #0x4010 running_pid
  ADD W1, K0, W1
  LOAD W0, W1             ; W0 = PID

  MV W2, #0x30
  MV W3, #16
  SHL W2, W2, W3
  MV W3, #0x50
  ADD W2, W2, W3          ; W2 = pcb_size 0x300050
  MUL W4, W0, W2
  MV W3, #0x4024          ; #0x4024 pcb_vector
  ADD W3, K0, W3
  ADD W4, W3, W4          ; W4 = pcb_v[PID] virtual address

  MV W1, #52
  ADD W1, W4, W1
  LOAD W1, W1             ; W1 = saved W8 = ImageID

  MV W2, #0x4018          ; #0x4018 kernel_stack_pointer
  ADD W2, K0, W2
  LOAD SP, W2             ; SP = kernel stack (the caller's SP is saved in its PCB)
  MV W2, #32
  SUB SP, SP, W2          ; SP = frame base 0xFFFCFFE0

  STORE W0, SP            ; +0x00 PID
  MV W2, #4
  ADD W3, SP, W2
  STORE W1, W3            ; +0x04 ImageID
  ADD W3, W3, W2
  STORE W4, W3            ; +0x08 PCB VA
  MV W5, #0
  ADD W3, W3, W2
  STORE W5, W3            ; +0x0C length = 0
  ADD W3, W3, W2
  STORE W5, W3            ; +0x10 pages needed = 0
  ADD W3, W3, W2
  STORE W5, W3            ; +0x14 pages prepared = 0
  ADD W3, W3, W2
  STORE W5, W3            ; +0x18 stage = 0
  ADD W3, W3, W2
  STORE W5, W3            ; +0x1C reason = 0

  ; 2. Validate before any destructive effect. image_validate and
  ;    event_publish preserve W0-W4, K0 and SP: W0 = PID, W1 = ImageID and
  ;    W4 = PCB VA stay valid through step 3.
  MV W9, #0
  ADD W9, W1, W9          ; W9 = ImageID
  MV W5, #4
  ADD W8, PC, W5          ; W8 = return address
  JUMP image_validate
  MV W5, #0
  CMP W9, W5
  BEQ exec_validated
  MV W2, #0
  ADD W2, W9, W2          ; W2 = validator result (1, 2 or 5)
  MV W3, #1               ; stage 1: validation
  JUMP exec_fail_store

  exec_validated:
  MV W5, #0x0C
  ADD W5, SP, W5
  STORE W7, W5            ; +0x0C payload length
  MV W6, #0xFFF
  ADD W6, W7, W6
  MV W5, #-12
  SHL W6, W6, W5          ; W6 = pages needed = (length + 0xFFF) >> 12, 1-16
  MV W5, #0x10
  ADD W5, SP, W5
  STORE W6, W5            ; +0x10 pages needed

  ; 3. Publish exec-started before anything is destroyed.
  MV W2, #0               ; reason 0 (none)
  MV W3, #0               ; RequestID 0 (none): syscall exec has no RequestID
  MV W5, #3               ; kind 3: exec-started
  ; MV sign-extends #0xFFFD; the shift drops it: W7 = 0xFFFD0180.
  MV W7, #0xFFFD
  MV W6, #16
  SHL W7, W7, W6
  MV W6, #0x180
  ADD W7, W7, W6          ; W7 = event slot virtual (physical 0x3FFD0180)
  MV W6, #4
  ADD W8, PC, W6          ; W8 = return address
  JUMP event_publish
  MV W5, #0
  CMP W9, W5
  BEQ exec_started
  MV W2, #0
  ADD W2, W9, W2          ; W2 = publisher result (5 or 6)
  MV W3, #2               ; stage 2: start-publication
  JUMP exec_fail_store

  exec_started:
  ; 4. Select the caller's own table, even though schedule normally left it
  ;    there: map_page writes the PTEs and pages_used through UPTR, so no page
  ;    write happens under a UPTR this handler did not choose.
  MV W5, #80
  ADD W5, W4, W5          ; W5 = pcb_v[PID].page_table virtual address
  SUB UPTR, W5, K0        ; UPTR = its physical address

  ; 5. Release the old pages without terminating the caller: no kill, no
  ;    schedule. page_release preserves W0-W4, K0 and SP.
  MV W7, #0
  ADD W7, W4, W7          ; W7 = PCB VA
  MV W6, #80
  ADD W6, W7, W6          ; W6 = page table VA (W7 + 80)
  MV W5, #4
  ADD W8, PC, W5          ; W8 = return address
  JUMP page_release
  MV W5, #0
  CMP W9, W5
  BEQ exec_released
  MV W2, #5               ; reason 5: invalid-layout
  MV W3, #3               ; stage 3: release
  JUMP exec_fail_store

  exec_released:
  ; 6. Allocate and zero the new pages one at a time, from virtual page 0.
  ;    map_page clobbers W0-W7, K0 and K1, so each iteration reloads its
  ;    values from the frame.
  exec_map_loop:
  MV W5, #0x14
  ADD W5, SP, W5
  LOAD W9, W5             ; W9 = pages prepared = next page ID
  MV W6, #0x10
  ADD W6, SP, W6
  LOAD W6, W6             ; W6 = pages needed
  CMP W9, W6
  BEQ exec_map_done
  MV W5, #4
  ADD W8, PC, W5          ; W8 = return address
  JUMP map_page
  MV W5, #0
  CMP W9, W5              ; check the result before using the page
  BEQ exec_map_ok
  MV W2, #3               ; reason 3: no-frames
  MV W3, #4               ; stage 4: allocation
  JUMP exec_fail_store

  exec_map_ok:
  MV K0, #0xC000
  MV W5, #16
  SHL K0, K0, W5          ; K0 = 0xC0000000 again
  MV W5, #0x14
  ADD W5, SP, W5
  LOAD W6, W5             ; W6 = page ID just mapped
  MV W0, #12
  SHL W0, W6, W0          ; W0 = its user virtual address
  MV W1, #4096
  ADD W1, W0, W1          ; W1 = end of the page
  MV W2, #0
  MV W3, #4
  ; Zero through the user VA: the MMU translates it with the caller's UPTR,
  ; the only way the kernel reaches a frame at or above 0x40000.
  exec_zero_loop:
    STORE W2, W0
    ADD W0, W0, W3
    STORE W2, W0
    ADD W0, W0, W3
    STORE W2, W0
    ADD W0, W0, W3
    STORE W2, W0
    ADD W0, W0, W3
    CMP W0, W1
    BLT exec_zero_loop
  MV W7, #1
  ADD W6, W6, W7
  STORE W6, W5            ; +0x14 pages prepared += 1
  JUMP exec_map_loop

  exec_map_done:
  ; 7. Every page is mapped and zeroed: load the exec_pages_prepared
  ;    registers. K0 is 0xC0000000 (set by exec_map_ok, or kept by
  ;    page_release before the first iteration).
  LOAD W0, SP             ; W0 = PID
  MV W6, #4
  ADD W5, SP, W6
  LOAD W1, W5             ; W1 = ImageID
  ADD W5, W5, W6
  LOAD W4, W5             ; W4 = PCB VA
  ADD W5, W5, W6
  LOAD W2, W5             ; W2 = payload length
  ADD W5, W5, W6
  ADD W5, W5, W6
  LOAD W3, W5             ; W3 = pages prepared
  JUMP exec_pages_prepared


; exec_fail_store: shared failure path. In: W2 = reason, W3 = stage, SP =
; frame base. Records stage and reason in the frame, then loads the exec_fail
; registers from it.
exec_fail_store:
  MV K0, #0xC000
  MV W5, #16
  SHL K0, K0, W5          ; K0 = 0xC0000000 (map_page clobbers it)
  MV W5, #0x18
  ADD W5, SP, W5
  STORE W3, W5            ; +0x18 stage
  MV W6, #4
  ADD W5, W5, W6
  STORE W2, W5            ; +0x1C reason
  LOAD W0, SP             ; W0 = PID
  ADD W5, SP, W6
  LOAD W1, W5             ; W1 = ImageID
  MV W5, #0x14
  ADD W5, SP, W5
  LOAD W4, W5             ; W4 = pages prepared
  JUMP exec_fail


; exec_pages_prepared: every page of the new image is mapped and zeroed.
; F2-18 replaces this self-jump (JUMP #0) with the copy and the resume.
;   W0 = PID, W1 = ImageID, W2 = payload length,
;   W3 = pages prepared (= pages needed), W4 = PCB VA,
;   SP = frame base, UPTR = caller's table, K0 = 0xC0000000, interrupts off.
; Until F2-18 the CPU stays here: a SYSCALL #5 halts the kernel.
exec_pages_prepared:
  JUMP exec_pages_prepared


; exec_fail: exec failed at the stage in W3. F2-22 replaces this self-jump
; (JUMP #0) with exec-failed publication and the caller's termination.
;   W0 = PID, W1 = ImageID, W2 = reason or publisher result, W3 = stage,
;   W4 = pages prepared, SP = frame base, K0 = 0xC0000000, interrupts off.
; UPTR is the caller's table from stage 3 on and unchanged from the trap
; before. exec-started was published for stages 3 and 4, not for 1 and 2.
; Stages 1-3 leave the caller's memory unchanged; stage 4 leaves the old pages
; released and W4 new pages mapped, zeroed and counted.
; Until F2-22 the CPU stays here: a SYSCALL #5 halts the kernel.
exec_fail:
  JUMP exec_fail
