# sackOS Abstract Implementation

## setup
```
store memory_size at 0x400C

UPTR = pcb_v[0].page_table (0x4074)
KPTR = 0x30009024

allocate the first frame to the first page
allocate all kernel frames to high pages

ESR = 32 //enable MMU
EPC = next instruction
MRET

jump to high addresses
unmap low pages

populate the first 1GB worth of frames of the bitmap (frames [0, 0x40000) at 0x30109024)
running_pid = -1

SP = kernel_stack_pointer = 0xFFFD0000 // constant kernel stack top, not derived from BUFFER_SIZE

// control status record at 0x3FFD0100 (virtual 0xFFFD0100)
status.version = 1
status.phase = 1 // ready
status.ready = 1 // last store of setup

ESA = EXCEPTION_SUPERVISOR_ADDRESS
EPC = LOOP ADDRESS
ESR = 48 //will enable interruptions and MMU
MRET //go to infinite loop, waiting for exceptions
```

### Readiness rule
Setup publishes kernel readiness in the F2-01 control status record (control `+0x100`, physical `0x3FFD0100`): version `1` at `+0x00`, phase ready (`1`) at `+0x04`, and then ready `1` at `+0x08`. The reserved words `+0x0C..+0x1F` stay zero.

The `ready = 1` store is the last store setup performs. KPTR, the kernel mapping, the first-GiB bitmap reservation, `running_pid`, `memory_size` and `kernel_stack_pointer` already hold their final values, and no instruction between it and setup's final `MRET` stores to memory. A consumer that sees `ready = 1` can rely on all of them.

Setup publishes its status whether or not the host bootstrap is present. It does not read or validate the host bootstrap, and it does not write the bootstrap, descriptor, request, result or event records. Only the kernel writes phase and ready.

# Interruption handlers

## exception_supervisor()
```
Save W0 and W1 into scratch space
if ecr == clock_int:
  clock_int()

if running_pid != -1
  Save all registers on pcb_v[running_pid] //remember W0 and W1 in scratch space
Jump to the specific handler based on the ECR
```

## clock_int() 
```
clock_interrupt_count++
if clock_interrupt_count < TIME_SLICE:
  load W0 and W1 back from scratch space
  MRET

clock_interrupt_count = 0

if running_pid == -1:
  load W0 and W1 back from scratch space
  MRET

Save all registers on pcb_v[running_pid] //remember W0 and W1 in scratch space

schedule()
```

## input_int()
```
if control.request.valid_token != control.request.ack_token
   and control.request.kind == init:
  init_root(control.request)
else:
  run the legacy input path using the transfer buffer
  // RequestInput and typed RequestInit remain separate ingress paths.
  schedule()
```

## init_root(request)
```
read ImageID and RequestID; acknowledge the consumed request token
set control.status.phase = initializing

validate ImageID with image_validate()
validate bootstrap metadata and executable length
if validation fails:
  publish init-failed result and event with PID = -1
  restore control.status.phase = ready
  schedule()

find an unmapped PCB below MAX_PROCESSES (at most PCBCount)
if no PCB exists:
  publish init-failed with reason no-pcb and PID = -1
  restore control.status.phase = ready
  schedule()

page_release(PCB)                 // verify and clear residual user mappings
if the page table is inconsistent:
  publish init-failed with reason invalid-layout and PID = -1
  restore control.status.phase = ready
  schedule()

keep PCB.flags.is_mapped = 0      // reservation is not schedulable
initialize root links to -1 and clear saved registers
set UPTR = PCB.page_table
if map_page(0) fails:
  publish init-failed with reason no-frames and PID = -1
  restore control.status.phase = ready
  schedule()

zero user virtual page 0
copy bootstrap bytes from control + 0x200 to user virtual address 0
set PCB.W8 = full 32-bit ImageID
set PCB.PC = 0, PCB.SP = 3GB, PCB.SR = 56
set PCB.flags = mapped | ready  // final state store, after the copy
restore control.status.phase = ready
publish init-created event, then init-created result
schedule()                        // MRET enters the intermediate process
```

## kill_int()
```
pid = buffer
if pid >= MAX_PROCESSES or pcb_v[pid].is_mapped = 0 or pcb_v[pid].is_zombie = 1:
  schedule()

pcb_v[pid].w9 = 2
kill(pid)
```

## syscall_int()
```
Jumps to specific handler based on W9:
  0 fork, 1 wait, 2 exit, 3 getPID, 4 rele, 5 exec,
  6 console_read, 7 console_write
any other ID:
  pcb_v[running_pid].w9 = -1
  schedule()
```

## fault_int()
```
pcb_v[running_pid].w9 = 1
kill(running_pid)
```

## page_fault_exc()
```
  if efa >= kernelBoundary and esr not in kernel mode:
    pcb_v[running_pid].w9 = 3
    kill(running_pid)

  page_id calculated based on efa
  x = map_page(page_id)
  if x != 0:
    pcb_v[running_pid].w9 = 3
    kill(running_pid)

  clear page with all 0
  
  restore CPU context of running_pid
  MRET //make sure to make EPC point to the instruction before what it currently is
```

## console_int()
Cause 6, raised at a safe point after the host enqueued console input or set
EOF. The dispatch for it (`console_dispatch`) is appended at the end of the
kernel so no existing label moves; an unknown cause still panics there.
```
pending = con_in_pending()           // one CON_IN_HEAD snapshot
flags = con_in_flags()
if pending > 1024: schedule()        // corrupt counters wake nobody
reads = count of LF in the pending bytes
if pending > 0 and the last pending byte != LF: reads++   // partial line
if flags.EOF: reads++                // one read returns 0
for pid in 0 .. MAX_PROCESSES-1 while reads > 0:
  if pcb_v[pid].flags & 0x3F == 0x31:  // mapped, not zombie, not is_waiting,
                                       // blocked, console_wait
    pcb_v[pid].console_wait = 0
    pcb_v[pid].scheduler_state = ready
    reads--
schedule()
```
At most one reader is woken per read that can return without blocking.
Wait-blocked, zombie, unmapped, ready and running PCBs are never written, and
the console frame is only read. A woken reader restarts `read` (see
`con_block_reader`), so a reader that finds its input already taken blocks
again; a reader marked ready but not yet run still counts as served, which can
only wake one reader too many, never strand one.

## con_block_reader()
Called by `read` (F1-06) when `con_in_pending() == 0` and `CON_IN_FLAGS.EOF`
is clear, after `exception_supervisor` saved the context. Never returns.
```
pcb_v[running_pid].pc -= 4               // back to the SYSCALL: read restarts
pcb_v[running_pid].scheduler_state = blocked
pcb_v[running_pid].console_wait = 1      // PCB flags bit 5
schedule()
```
`is_waiting` (bit 2) belongs to `wait` and is left alone. Only `console_int`
clears `console_wait`; a PCB slot reused by `fork`/`input` gets fresh flags.

# Syscall handlers

## fork() - ID 0
```
for pid in range(0, MAX_PROCESSES):
  if pcb_v[pid].is_mapped = 0:
    //initialize the PCB
    pcb_v[pid].is_mapped = 1
    pcb_v[pid].is_zombie = 0
    pcb_v[pid].is_waiting = 0
    pcb_v[pid].scheduler_state = ready
    pcb_v[pid].parent_pid = running_pid
    pcb_v[pid].child = -1
    pcb_v[pid].next_sibling = -1
    pcb_v[pid].prev_sibling = -1
    pcb_v[pid].status_addr = -1
    pcb_v[pid].pages_used = 0
    
    
    pcb_v[running_pid].w9 = pid
    pcb_v[pid].w9 = -2

    pcb_v[pid].next_sibling = pcb_v[running_pid].child
    if pcb_v[running_pid].child != -1:
      pcb_v[pcb_v[running_pid].child].prev_sibling = pid
    pcb_v[running_pid].child = pid

    //All other registers are copied from pcb_v[running_pid] 
    load pid UPTR
    for pte in pcb_v[running_pid].page_table:
      if pte.Valid:
        // chante the uptr to the child one
        x = map_page(pageId)
        if x != 0:
          kill(pid)
        copy the page content from pte.page to the child page (switch between parent PTR and child PTR to copy)
      
    schedule()

pcb_v[running_pid].w9 = -1
schedule()
```

## wait(status_addr) - ID 1
```
if status_addr >= 0xC0000000 || status_addr page is not valid:
  fault_int()

if pcb_v[running_pid].child == -1:
  pcb_v[running_pid].w9 = -1
  schedule()
else:
  curr_child = pcb_v[running_pid].child
  do:
    if pcb_v[curr_child].is_zombie:
      pcb_v[curr_child].is_mapped = 0
      pcb_v[running_pid].w9 = curr_child
      running_pid_virtual_memory[status_addr] = pcb_v[curr_child].w9

      if pcb_v[running_pid].child = curr_child:
        pcb_v[running_pid].child = pcb_v[curr_child].next_sibling
      else:
        pcb_v[pcb_v[curr_child].prev_sibling].next_sibling = pcb_v[curr_child].next_sibling

      if pcb_v[curr_child].next_sibling != -1:
        pcb_v[pcb_v[curr_child].next_sibling].prev_sibling = pcb_v[curr_child].prev_sibling
      
      schedule()

    else:
      curr_child = pcb_v[curr_child].next_sibling

  while curr_child != -1

  pcb_v[running_pid].status_addr = status_addr
  pcb_v[running_pid].scheduler_state = blocked
  pcb_v[running_pid].is_waiting = 1
  schedule()
```

## exit(status_code) - ID 2
```
pcb_v[running_pid].w9 = status_code
kill(running_pid)
```

## getPID() - ID 3
```
pcb[running_pid].w9 = running_pid
schedule() 
```

## rele() - ID 4
```
schedule()
```

## exec(image_id) - ID 5
**image_id is the caller's saved W8 (pcb_v[running_pid] + 52)**

Replaces the calling process's program with the loaded image named by
`image_id`; the process keeps its PID, PCB, family links and flags. F2-14
implements the preparation phase below. It ends at one of two labeled
continuations: `exec_pages_prepared`, where F2-18 copies the image and resumes
the process, and `exec_fail`, where F2-22 publishes `exec-failed` and
terminates the caller.

The ImageID comes from the PCB, not from the live W8: `exception_supervisor`
saves W0-W9 into the PCB and then uses W8 as scratch. W9 still holds the ID
when `syscall_int` dispatches.

The handler runs in exception context: kernel mode, MMU on, interrupts off.
It never calls `kill` or `schedule` and never returns to user mode in this
phase.

### Frame
The handler loads SP from `kernel_stack_pointer` (the caller's SP is already
saved in its PCB) and reserves 8 words. SP stays at that frame base,
`0xFFFCFFE0`, for the rest of the handler: every helper restores SP and
`map_page` uses no stack. Every field is at a fixed offset, and the handler
reloads what it needs after each helper call, because `map_page` clobbers
W0-W7, K0 and K1.

| Offset | Field | Written |
|---|---|---|
| `+0x00` | PID (`running_pid`) | entry |
| `+0x04` | ImageID (saved W8) | entry |
| `+0x08` | PCB kernel virtual address | entry |
| `+0x0C` | payload length, 0 before acceptance | after validation |
| `+0x10` | pages needed, `(length + 0xFFF) >> 12` (1-16), 0 before acceptance | after validation |
| `+0x14` | pages prepared, also the next page ID | entry (0), after each prepared page |
| `+0x18` | stage, 0 while running | at a failure |
| `+0x1C` | reason or publisher result | at a failure |

`image_validate` (20 bytes) and `page_release` (48 bytes) push below the
frame, well inside the 64 KiB stack reservation.

### Steps
```
// 1. entry
pid = running_pid
pcb = &pcb_v[pid]
SP = kernel_stack_pointer - 32
frame = {pid, pcb.w8, pcb, 0, 0, 0, 0, 0}

// 2. validate before any destructive effect
x = image_validate(frame.image_id)            // W7 = length on acceptance
if x != 0: fail(stage 1, reason x)            // 1, 2 or 5
frame.length = length
frame.needed = (length + 0xFFF) >> 12

// 3. publish the start before anything is destroyed
x = event_publish(slot 0xFFFD0180, kind 3 exec-started,
                  pid, image_id, reason 0, request_id 0)
if x != 0: fail(stage 2, reason x)            // 5 or 6

// 4. work on the caller's own table
UPTR = physical(&pcb.page_table)              // pcb - 0xC0000000 + 80

// 5. release the old image, without kill or schedule
x = page_release(pcb, &pcb.page_table)
if x != 0: fail(stage 3, reason 5)

// 6. allocate and zero the new pages, one at a time, from virtual page 0
while frame.prepared < frame.needed:
  page = frame.prepared
  x = map_page(page)                          // checked before anything else
  if x != 0: fail(stage 4, reason 3)          // no frame: earlier pages stay mapped
  K0 = 0xC0000000                             // map_page clobbers W0-W7, K0, K1
  for va in [page * 4096, page * 4096 + 4096) step 16:
    user[va], user[va+4], user[va+8], user[va+12] = 0   // through UPTR
  frame.prepared = page + 1

// 7. checkpoint
W0, W1, W2, W3, W4 = pid, image_id, length, frame.prepared, pcb
jump exec_pages_prepared
```
Step 4 sets UPTR unconditionally, although `schedule` normally left the
caller's table there. `page_release` does not use UPTR, but `map_page` writes
the PTE and `pages_used` (`UPTR - 4`) through it, and step 6 zeroes the new
pages through their user virtual addresses, which the MMU also translates
through UPTR. Setting it explicitly keeps one rule: no page write ever happens
under a UPTR the handler did not choose.

Step 5 is the only destructive step that can fail without touching memory:
`page_release`'s read-only preflight rejects inconsistent accounting before
its first write, so a stage 3 failure leaves PTEs, bitmap bits and
`pages_used` as they were. The caller's PID, family links, flags and saved
context are never written: `page_release` only clears PTEs and bitmap bits and
decrements `pages_used`.

Step 6 zeroes each page right after `map_page` returns it, before the next
allocation. A frame shortage then leaves only clean pages mapped, and their
accounting is consistent (valid PTE, bitmap bit set, counted in `pages_used`),
so F2-22's cleanup through `page_release` passes the preflight. Zeroing goes
through the page's user virtual address: the kernel identity-maps only the
first GiB, and every user frame is at or above `0x40000`, so the caller's UPTR
is the only mapping that reaches it.

The phase never reads the image payload (the validator reads only the window's
length prefix), never writes image bytes, never resets the saved context and
never publishes `exec-succeeded` or `exec-failed`.

RequestID 0 means "none": RequestIDs belong to host-originated operations
(`Submit` in `machine/control.go`). Syscall exec runs synchronously in this
trap handler, takes no request slot, and its records are correlated by PID,
ImageID and capture order (`machine/control_contract.md`).

`fail(stage, reason)` is `exec_fail_store`: it stores stage and reason in the
frame, sets K0 = `0xC0000000`, loads the `exec_fail` registers from the frame
and jumps to `exec_fail`.

### Failure stages
| Stage | Meaning | Reason (W2) | Caller memory |
|---|---|---|---|
| 1 validation | `image_validate` rejected the ImageID | the validator's 1, 2 or 5 | unchanged |
| 2 start-publication | `event_publish` refused `exec-started` | the publisher's 5 or 6 (not a DiagnosticReason) | unchanged |
| 3 release | `page_release` returned 5 | 5 (invalid-layout) | unchanged (preflight) |
| 4 allocation | `map_page` returned 1 | 3 (no-frames) | old pages released; W4 new pages mapped, zeroed and counted |

Stage 0 is never reported, so a zeroed frame word is never mistaken for a
failure. Stage 2 keeps the raw publisher result, so that F2-22 can tell a busy
slot (6) from invalid input (5) when it decides how to keep its one pending
event.

### `exec_pages_prepared` contract
| Register | Value |
|---|---|
| W0 | PID |
| W1 | ImageID |
| W2 | payload length |
| W3 | pages prepared (equals pages needed) |
| W4 | PCB kernel virtual address |

In addition SP = frame base, UPTR = the caller's table, K0 = `0xC0000000`
and interrupts are off. Virtual pages 0 to W3 - 1 are mapped, zeroed and
counted; every other PTE of the caller is invalid. The event slot holds
`exec-started`, and the caller's saved registers, PC, SP and SR are still the
ones saved at the trap. The frame holds the same values.

Until F2-18 replaces it, `exec_pages_prepared` is a labeled self-jump.

### `exec_fail` contract
| Register | Value |
|---|---|
| W0 | PID |
| W1 | ImageID |
| W2 | reason or publisher result |
| W3 | stage |
| W4 | pages prepared |

In addition SP = frame base, K0 = `0xC0000000` and interrupts are off. UPTR
is the caller's table from stage 3 on and unchanged from the trap before
that. `exec-started` was published for stages 3 and 4, not for 1 and 2. The
frame holds the same values.

Until F2-22 replaces it, `exec_fail` is a labeled self-jump, like
`kill_cleanup_panic`. Since F2-16 the host publishes the bootstrap with
Ready = 1, but no image descriptor is published until F2-17, so validation
stops at check 7 and a production `SYSCALL #5` halts the kernel at
`exec_fail` with stage 1, reason 2 (image-unavailable). Interrupts stay off
there, so TUI `kill` and `input` requests stay pending.

### Cost
Measured by `TestKernelExecPreparation` and `TestKernelExecRelease` on the
1 GiB + 8 pages full tier, from the user `SYSCALL` to the continuation:

| Path | Instructions |
|---|---|
| validation or start-publication failure | 231-370 |
| release failure (stage 3) | 3,146,386 |
| 1-page image to `exec_pages_prepared` | 3,247,556 |
| 2-page image to `exec_pages_prepared` | 3,348,527 |
| shortage after 1 page (stage 4) | 3,345,940 |

`page_release`'s read-only pass over the whole table costs about 3.1 million
instructions. Each `map_page` costs about 98,000 more, because its bitmap scan
starts at frame 0 and walks the 0x40000 reserved frames; zeroing a page costs
about 2,600.

# Helper functions

## kill(pid)
**pid is on W9 (unchanged entry contract)**

Cleanup runs first, before any lifecycle effect. W0 keeps the pid across the
helper call, because W9 becomes the helper result.
```
SP = kernel_stack_pointer   // the interrupted SP is already saved in the PCB
x = page_release(&pcb_v[pid], &pcb_v[pid].page_table)
if x != 0:
  kill_cleanup_panic        // W9 = 5, W0 = pid; nothing released or changed
W9 = pid

parent = pcb_v[pid].parent_pid
if parent != -1:
  if pcb_v[parent].is_waiting:
    pcb_v[parent].is_waiting = 0
    pcb_v[parent].scheduler_state = ready
    pcb_v[parent].w9 = pid
    memory[pcb_v[parent].status_addr] = pcb_v[pid].w9

    if pcb_v[parent].child = pid:
      pcb_v[parent].child = pcb_v[pid].next_sibling

    if pcb_v[pid].prev_sibling != -1:
      pcb_v[pcb_v[pid].prev_sibling].next_sibling = pcb_v[pid].next_sibling

    if pcb_v[pid].next_sibling != -1:
      pcb_v[pcb_v[pid].next_sibling].prev_sibling = pcb_v[pid].prev_sibling

    pcb_v[pid].is_mapped = 0
  
  else:
    pcb_v[pid].is_zombie = 1

else:
  pcb_v[pid].is_mapped = 0

curr_child = pcb_v[pid].child
while curr_child != -1:
  pcb_v[curr_child].parent_pid = -1
  pcb_v[curr_child].prev_sibling = -1
  next = pcb_v[curr_child].next_sibling
  pcb_v[curr_child].next_sibling = -1
  curr_child = next

schedule()
```

`kill_cleanup_panic` is a labeled self-jump reached only from this branch.
W9 = 5 means the kernel's page accounting is already corrupt (a kernel bug or
an external RAM write), so the kernel stops instead of scheduling. kill runs
in exception context with interrupts disabled, so the CPU stays at the label
until the machine is restarted. The target's PTEs, bitmap bits, pages_used,
flags, family links and the parent's status/readiness are left unchanged for
inspection.

## page_release(pcb, page_table)
**W7 = target PCB kernel virtual address**
**W6 = target page-table kernel virtual address (must be W7 + 80)**
**return address is on W8 (return with JMPR W8)**
**return on W9: 0 if every user page was released, 5 if invalid layout, count or frame**

Returning helper: it never calls kill or schedule and does not depend on
running_pid or on the active UPTR, so it can clean a nonrunning or partially
built process.

Execution preconditions: kernel mode, MMU enabled, interrupts disabled,
SP pointing to a mapped kernel stack with at least 48 free bytes below it, and
no concurrent writer to the target table or the bitmap.

Preserved: W0-W4, W8, K0, K1, UPTR, KPTR, SP, ECR, ESA, ESR, EPC, EFA and the
SR bits other than the comparison flags. Clobbered: W5, W6, W7, W9 and the
comparison flags. Process identity, family links, flags, saved registers,
status memory and scheduling state are never written.

Stack: the prologue pushes W0-W4, K0, K1 and reserves 5 local words (48 bytes
in total, descending); every return pops the same 48 bytes.

Traversal: both phases walk the table in blocks of 4 PTEs from both ends (low
block [low, low+3], high block [high-3, high]). Because the table has
0xC0000 = 8 * 0x18000 entries, the two blocks never overlap and the pointers
cross exactly, so every PTE is visited at most once per phase. A block is
skipped when the OR of its 4 PTEs has no valid bit; otherwise its entries are
handled one by one. Phase 1 always walks the whole table; phase 2 stops as soon
as the remaining count is 0.
```
if pcb is not the exact base of a slot < min(MAX_PROCESSES, 256)
   or page_table != pcb + 80:
  return 5

// phase 1: read-only preflight, low and high blocks over all 0xC0000 PTEs
valid = 0
low = 0, high = 0xBFFFF
while low <= high:              // unsigned; blocks never overlap, stop on crossing
  if any pte[low..low+3] is valid: check each of them
  if any pte[high-3..high] is valid: check each of them
  low += 4, high -= 4

check(i): if pte[i] is valid:
  valid++
  frame = pte[i].frame
  if frame >= frame_count (memory_size / 4KB, 0 means 4GB): return 5
  if frame < 0x40000 (reserved, covers every kernel mapping): return 5
  if bitmap[frame] == 0 (already free): return 5

if valid != pages_used: return 5     // both directions, also 0 with valid PTEs

// phase 2: release, same bounded block traversal, stopped when pages_used == 0
while low <= high and pages_used != 0: ...
release(i): if pte[i] is valid:
  if pages_used == 0: return 5       // unexpected after preflight, no underflow
  bitmap[frame] &= ~(1 << bit)        // clears only this bit
  pte[i] = 0
  pages_used = pages_used - 1        // persisted at pcb + 76

if pages_used != 0: return 5
return 0
```
A detected failure in phase 1 leaves PTEs, bitmap and pages_used unchanged.
Duplicate frames are not detected, neither inside the target table nor
shared with another process: the allocator never creates them (map_page only
hands out free frames and fork copies user pages), and releasing the same
frame twice inside one table is harmless (the AND clear is idempotent and the
count check still applies). This follows xv6 (`kernel/vm.c:uvmunmap`), which
trusts the allocator and only panics on an unmapped entry.

Cost: phase 1 reads the whole 0xC0000-entry table (about 3.1 million
instructions), independently of the number of pages. Phase 2 stops at the last
valid PTE, so it only reaches the middle of the table when a page lives there
(about 3.4 million more in that worst case).

## image_validate(image_id)
**W9 = requested ImageID**
**return address is on W8 (return with JMPR W8)**
**return on W9: 0 accepted (W7 = payload length), 1 invalid-image, 2 image-unavailable, 5 invalid-layout**

Read-only check, shared by init (F2-15/F2-19) and exec (F2-14/F2-18/F2-22),
that an ImageID names the current, well-formed, fully mapped image in the
protected window `[0x3FFE0000, 0x3FFF0000)`. Callers call it, and do not copy it, before reading
image bytes or destroying any process state. The reasons are F2-01
DiagnosticReason values.

The exec trap delivers the ImageID in W8 (F2-01), but W8 carries this
helper's continuation, so the caller first moves it to W9.

Execution preconditions: kernel mode, MMU enabled, interrupts disabled,
SP pointing to a mapped kernel stack with at least 20 free bytes below it, and
no concurrent writer to the control map or the KPTR.

Preserved: W0-W4, W8, K0, K1, UPTR, KPTR, SP, ECR, ESA, ESR, EPC, EFA and the
SR bits other than the comparison flags. Clobbered: W5, W6, W7, W9 and the
comparison flags. W7 holds the payload length only on acceptance.

Stack: the prologue pushes W0-W4 (20 bytes, descending). Every return pops the
same 20 bytes. These pushes are the only stores the helper makes. It never writes the
descriptor (Valid or tokens), the bootstrap, the status record, any mailbox
slot or the window, so validating any number of times leaves a valid image
valid and unchanged.

The checks run in this order; the first failure returns. Each check reads
only words that earlier checks made safe to read. `control` is the control
map at kernel virtual `0xFFFD0000`.
```
// 1. backing reaches the layout end
if memory_size != 0 (0 means 4GB) and memory_size < 0x40000000:  return 5
// 2. protocol
if control.bootstrap.magic != 0x46324331:                         return 5
if control.bootstrap.version != 1:                                return 5
// 3. host ready (published by the host, F2-16)
if control.bootstrap.ready != 1:                                  return 2
// 4. kernel status protocol
if control.status.version != 1:                                   return 5
// 5. kernel ready (published at the end of setup)
if control.status.ready != 1:                                     return 2
// 6-8. reference
if image_id == 0:                                                 return 2
if control.descriptor.valid != 1:          // tokens are ignored  return 2
if control.descriptor.image_id != image_id:                       return 2
// 9-10. content
if control.descriptor.base != 0x3FFE0000:                         return 1
length = control.descriptor.length
if length == 0 or length % 4 != 0 or length > 65532:              return 1
// 11. source mappings, read from KPTR words only
pages = (4 + length + 0xFFF) >> 12          // 1..16
for i in 0 .. pages-1:
  pte = kernel_page_table[0x3FFE0 + i]       // read at KPTR + 0xC0000000
  if pte & 0x1FFFFF != valid_bit | (0x3FFE0 + i):                 return 5
// 12. the window is read only now
if window[0] (little-endian length prefix) != length:            return 1
W7 = length
return 0
```
The protocol words (checks 1, 2 and 4) come before readiness (checks 3 and 5) and the reference checks. Readiness only means
something under a known protocol, so a broken protocol reports invalid-layout
rather than "not ready". Check 11 is what stops a missing mapping from turning
into a page fault inside the calling handler: the kernel has no nested
exception handling, so the window is never loaded until every page the image
covers is known to map to its own frame. Pages past the image are not checked.
The validator ignores the descriptor tokens on purpose: in F2-01, a descriptor ack
only confirms that the metadata was consumed, and readers require Valid = 1 either way.

Since F2-16 the host publishes the bootstrap (magic, version, Ready = 1)
before boot, and setup publishes the kernel status, so checks 1-6 pass on a
production boot with at least 1 GiB of backing. Until F2-17 publishes an image
descriptor, every validation stops at check 7 and returns 2.

Cost: 336 instructions in the worst case (a 65532-byte image, 16 mapping
iterations), measured by `TestKernelImageValidate`.

## event_publish(kind, pid, image_id, reason, request_id)
**W7 = event slot kernel virtual address (must be 0xFFFD0180)**
**W5 = kind: 1 init-created, 2 init-failed, 3 exec-started, 4 exec-succeeded, 5 exec-failed**
**W0 = PID, W1 = ImageID, W2 = reason, W3 = RequestID**
**return address is on W8 (return with JMPR W8)**
**return on W9: 0 published (W6 = new valid token), 5 invalid input or token exhaustion, 6 slot busy**

Publishes one lifecycle event into the F2-01 event slot (control `+0x180`)
as a complete record. The designated reader consumes it from RAM, so the
diagnostics never depend on W9 or on Go-side state.

Execution preconditions: kernel mode, MMU enabled, interrupts disabled, and
no concurrent writer to the event slot. The helper uses no stack.

Preserved: W0-W4, W8, K0, K1, UPTR, KPTR, SP, ECR, ESA, ESR, EPC, EFA and the
SR bits other than the comparison flags. W0-W3 are inputs that are only read,
so the caller keeps them after the call. Clobbered: W5, W6, W7, W9 and the
comparison flags. W6 holds the token only on success.
```
if slot != 0xFFFD0180 or kind < 1 or kind > 5:   return 5
if slot.valid != slot.ack:                        return 6   // unconsumed event
next = slot.valid + 1
if next == 0:                                     return 5   // no wraparound reuse
slot.kind = kind
slot.reason = reason
slot.pid = pid
slot.image_id = image_id
slot.request_id = request_id
slot.reserved = 0
slot.valid = next                                // the publication: last store
W6 = next
return 0
```
Every check comes before the first store, so results 5 and 6 leave the slot
unchanged. Until the final store, valid still equals ack, and the reader
does not consume a slot in that state. The host captures events only between
instructions, so it sees either the old state or the complete new record. The
ack word (`+0x18`) belongs to the reader and is never written. Apart from the
slot, the helper stores nothing.

Result 6 is a helper result, not a DiagnosticReason. The publisher never
waits for the reader, because a handler must not spin, and it never overwrites an
unconsumed event. A caller that gets 6 must keep its one bounded pending
event itself and stop admitting new operations until the reader acknowledges
the slot (F2-01, `MaxPendingEvents = 1`). For example, in the exec-started then
exec-failed sequence, exec-failed is the pending event.

Cost: 45 instructions on success, 24 on a busy slot, measured by
`TestKernelEventPublish`.

## Console ring primitives (F1-05)
**return address is on W8 (return with JMPR W8); result on W9**

Kernel side of the console block (`#48` §3.2) at kernel virtual `0xF012A000`.
Both rings hold 1024 bytes with monotonic 32-bit `head`/`tail` counters: the
byte index is `counter & 0x3FF`, empty is `head == tail`, full is
`head - tail == 1024`. The TUI produces `CON_IN` and consumes `CON_OUT`
through the machine accessors. A producer stores the bytes before it advances
`head`; a consumer copies the bytes before it advances `tail`. There is no
second queue. `read`/`write` (F1-06, F1-07) and the console wake call these;
they do not copy them.

Execution preconditions: kernel mode, MMU enabled, interrupts disabled, and
for `con_in_pop`/`con_out_push` SP on a mapped kernel stack with at least 20
free bytes and a caller buffer that is mapped for the whole count (the kernel
has no nested exception handling).

Preserved: W0-W4, W8, K0, K1, UPTR, KPTR, SP, ECR, ESA, ESR, EPC, EFA and the
SR bits other than the comparison flags. Clobbered: W5, W6, W7, W9 and the
comparison flags.

| Helper | In | Out (W9) | Stores |
|---|---|---|---|
| `con_in_pending` | — | `CON_IN_HEAD - CON_IN_TAIL` | none |
| `con_in_flags` | — | `CON_IN_FLAGS` (bit 0 `EOF`, bit 1 `DATA`, bit 2 `ATTACHED`) | none |
| `con_in_pop` | W7 = destination, W6 = max | bytes copied | the bytes, then `CON_IN_TAIL` |
| `con_out_free` | — | `1024 - (CON_OUT_HEAD - CON_OUT_TAIL)`, 0 if the counters claim more than 1024 used | none |
| `con_out_push` | W7 = source, W6 = length | length, or `-3` (`ENOSPC`) | the bytes, then `CON_OUT_HEAD`; on `-3` only `CON_OUT_FLAGS` |

```
con_in_pop(dst, max):
  head = CON_IN_HEAD                 // read once
  n = 0
  while n < max and tail + n != head:
    b = CON_IN_BUF[(tail + n) & 0x3FF]
    dst[n] = b; n++
    if b == LF: break                // one line per call, LF included
  if n != 0: CON_IN_TAIL = tail + n  // after the last byte
  return n

con_out_push(src, length):
  used = CON_OUT_HEAD - CON_OUT_TAIL
  if used > 1024 or length > 1024 - used:
    CON_OUT_FLAGS |= OVERFLOW        // diagnostic; the kernel never clears it
    return -3                        // nothing copied, head unchanged
  for i in 0 .. length-1: CON_OUT_BUF[(head + i) & 0x3FF] = src[i]
  if length != 0: CON_OUT_HEAD = head + length   // the publication: last store
  return length
```
`con_in_pop` leaves bytes the TUI publishes during the call for the next
call, and a call that copies nothing stores nothing (max 0 is not EOF; EOF is
`con_in_pending == 0` with `EOF` set). The 512-byte `MAX_XFER` cap, the
`EINVAL`/`EFAULT` checks and the buffer header belong to the syscalls.
`con_out_free` and `con_out_push` treat a tail that moved past head as a full
ring, so a host bug can never make the kernel overwrite undrained output.
`CON_IN_FLAGS` is TUI-owned and the kernel never writes it.

Cost: `con_in_pop` 43 instructions plus about 18 per byte (1024 bytes: 18480);
`con_out_push` 52 plus about 13 per byte, 45-48 on a refusal. Measured by
`TestKernelConsoleRings`.

## schedule()
```
clock_interrupt_count = 0

if running_pid >= MAX_PROCESSES:
  running_pid = 0

if pcb_v[running_pid].scheduler_state = running:
  pcb_v[running_pid].scheduler_state = ready

limit_pid = running_pid+1
if limit_pid = MAX_PROCESSES:
  limit_pid = 0

curr_pid = limit_pid

do:
  if pcb_v[curr_pid].is_mapped = 1 and pcb_v[curr_pid].is_zombie = 0 and pcb_v[curr_pid].scheduler_state = ready:
    pcb_v[curr_pid].scheduler_state = running
    running_pid = curr_pid
    load every register of pcb_v[running_pid] into the cpu 
    UPTR = pcb_v[running_pid].page_table address
    mret
  
  curr_pid++
  if curr_pid == MAX_PROCESSES:
    curr_pid = 0

while curr_pid != limit_pid

running_pid = -1
EPC = LOOP ADDRESS
ESR = 48 //will enable interruptions
MRET //go to infinite loop, waiting for exceptions
```

## map_page(page_id)
**page_id is on W9**
**return address is on W8**
**return on W9, 0 if successful, 1 otherwise**
```
search the bitmap for a free frame, map the PTE of page_id to the free frame, set valid = 1
if it is an user page:
  update pages_used (using address before uptr)

if there is no free frame:
  if efa >= kernelBoundary:
    panic
  w9 = 1

w9 = 0
jump back to return address
```


# Data Structures
- Each Page has the fixed size of 4KB
- PTE has 32bit 
- The virtual memory is divided in 3GB(3/4) to the user and 1GB(1/4) for the kernel
- There will be at most MAX_PROCESSES process stored on memory
- Each PID will be defined as a 4 byte unsigned integer

### Constants (set by the OS developer) (32 bits)

- **MAX_PROCESSES**: maximum number of processes (normally defaulted to 256 processes)
- **TIME_SLICE**: defined as the amount of clock interrupts to trigger the scheduler
- **BUFFER_SIZE**: size of the input buffer 

### Singular values (32 bits)
- **memory_size**: how much memory is there available
- **running_pid**: PID of the current running process, or -1 if no process is running
- **clock_interrupt_count**: number of clock interruptions since last scheduler call
- **kernel_stack_pointer**: top of the kernel stack, set once by setup to the constant `0xFFFD0000`
- **scratch_space_0**: aux address to temporarily save W0 on interruptions
- **scratch_space_1**: aux address to temporarily save W1 on interruptions

### PCB
- **parent_pid**: 4 bytes [0]
- **child**: 4 bytes [4]
- **prev_sibling**: 4 bytes [8]
- **next_sibling**: 4 bytes [12]
- **status_addr**: 4 bytes [16]
- **registers**: 13 registers, 4 bytes each, 52 bytes total
  - **W0** [20]
  - **W1** [24]
  - **W2** [28]
  - **W3** [32]
  - **W4** [36]
  - **W5** [40]
  - **W6** [44]
  - **W7** [48]
  - **W8** [52]
  - **W9** [56]
  - **PC** [60]
  - **SP** [64]
  - **SR** [68]
- **flags**: (1 byte) [72]
  - **is_mapped**: 1 bit [0] (informs if this position in the PCB vector correspond to a process)
  - **is_zombie**: 1 bit [1]
  - **is_waiting**: 1 bit [2]
  - **scheduler_state (running, ready, blocked)**: 2 bits [3:4]
  **Pages_Used**: 4 bytes [76]
  **PAGE TABLE**: (3 MB) [80]
  - 3*2^18 PTEs, each PTE has 4 bytes
- **total_size**: 3MB + 80 bytes = 3145808 bytes 

### Kernel Page Table

2^18 PTEs = 2^18*4 bytes = 2^20 bytes

### Bitmap

Array that will tell whether a page frame is being used or not [2^20 bits = 128 KB]

### Queue

Similar to the Xv6 scheduler, the PCB vector is the queue itself, with the scheduler iterating it continuously until it finds a ready process.

# Addresses
These are the F2-01 shared physical addresses (`machine/kernel_layout.go`); the Go host and the debugger use the same values.
The kernel code is about 6 KB and has a 16 KB reservation, physical `[0x0000, 0x4000)`. No kernel data lives below `0x4000`.
Take caution when using these addresses: kernel virtual addresses are the physical ones offset by the user memory size (3 GB, `0xC0000000`).

### Constants (set by the OS developer) (32 bits)
- **MAX_PROCESSES**: 0x4000
- **TIME_SLICE**: 0x4004
- **BUFFER_SIZE**: 0x4008

### Singular values (32 bits)
- **memory_size**: 0x400C
- **running_pid**: 0x4010
- **clock_interrupt_count**: 0x4014
- **kernel_stack_pointer**: 0x4018
- **scratch_space_0**: 0x401C
- **scratch_space_1**: 0x4020

### Data Structures
- **pcb_vector**: 0x4024 (PCB `pid` at `0x4024 + pid * 0x300050`)
- **kernel_page_table**: 0x30009024 (`0x100000` bytes; maps kernel page `0xC0000 + i` to frame `i` for `i` in `[0, 0x40000)`)
- **bitmap**: 0x30109024 (frame `f` at word `0x30109024 + (f / 32) * 4`, bit `f % 32`)
- **console_frame**: physical `[0x3012A000, 0x3012B000)`, virtual `0xF012A000` (4 KiB; frame `0x3012A`, bitmap word `0x3010F048` mask `0x00000400`; 1024-byte rings per `#48` §3.2)
- **kernel stack**: physical `[0x3FFC0000, 0x3FFD0000)`, virtual `[0xFFFC0000, 0xFFFD0000)`, 64 KB

### Kernel stack
Setup sets `SP` and `kernel_stack_pointer` to the top of the reservation, virtual `0xFFFD0000` (physical `0x3FFD0000`).
The top is a constant: it does not depend on `BUFFER_SIZE`, which only locates the transfer buffer (`0 - BUFFER_SIZE`, physical `0x3FFF0000` for the 64 KB buffer).
The stack grows down, away from the control map (`0x3FFD0000`), the image window (`0x3FFE0000`) and the transfer buffer above it.
Handlers that push load `SP` from `kernel_stack_pointer` and pop everything before they reach the scheduler.
The measured maximum depth is 24 bytes (6 words) in `fork` and 16 bytes (4 words) in `input_int`. There is no overflow guard; 64 KB leaves ample room.

### Building the addresses in assembly
Globals and the PCB base fit a 16-bit `MV` immediate (`#0x4000`..`#0x4024`) and are added to the kernel offset.
The kernel page table and bitmap are built as `MV #high; SHL 16; MV #low; ADD`.
`MV` sign-extends its immediate, so the low half `#0x9024` loads `0xFFFF9024` (`-0x6FDC`).
Each construction therefore uses a high half one larger than the address suggests:

| Address | High | Low | Result |
|---|---|---|---|
| `0x30009024` (KPTR) | `#0x3001` | `#0x9024` | `0x30010000 - 0x6FDC = 0x30009024` |
| `0x30109024` (bitmap) | `#0x3011` | `#0x9024` | `0x30110000 - 0x6FDC = 0x30109024` |
| `0x3010F048` (console bitmap word) | `#0x3011` | `#0xF048` | `0x30110000 - 0x0FB8 = 0x3010F048` |
| `0x3012A000` (console frame) | `#0x3013` | `#0xA000` | `0x30130000 - 0x6000 = 0x3012A000` |

Any other low half in `[0x8000, 0xFFFF]` needs the same `+1` on the high half.
