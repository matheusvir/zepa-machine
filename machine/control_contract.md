# Front 2 shared layout and control contract (v1)

This document and the declarations in `kernel_layout.go` and
`control_contract.go` are definitions only. They do not implement a loader,
image store, init/exec service, handler, or operational stub. The physical
layout below is in use: the Go host and debugger (F2-05) and the ASM kernel
(F2-06) address it. The host control FIFO and the capture of the result and
event mailboxes are implemented in `control.go` (F2-13); see "Host control
FIFO and result store" below. The rest of the control-map protocol beyond the
kernel status record is still a definition only. This contract is scoped to
F2-01 issue #17; it does not replace the project's syscall/argv source of
truth.

## Physical layout and identities

Physical regions are half-open intervals. Reserved gaps remain reserved and
are not part of any payload.

| Region | Physical range |
|---|---|
| Kernel code | `[0x00000000, 0x00004000)` |
| Nine global words | `[0x00004000, 0x00004024)` |
| 256-entry PCB vector | `[0x00004024, 0x30009024)` |
| Kernel page table (KPTR) | `[0x30009024, 0x30109024)` |
| Bitmap | `[0x30109024, 0x30129024)` |
| Kernel stack | `[0x3FFC0000, 0x3FFD0000)` |
| Control map | `[0x3FFD0000, 0x3FFE0000)` |
| Protected image window | `[0x3FFE0000, 0x3FFF0000)` |
| Transfer/staging buffer | `[0x3FFF0000, 0x40000000)` |

All kernel virtual mappings add `0xC0000000` to a mapped physical address.
Thus the physical stack end maps to virtual `0xFFFD0000`. That virtual value
does not imply physical backing at or above 4 GiB. `0x40000000` is the
1-GiB physical layout end. The runner's backing range is currently at least
1 GiB + 4 KiB and at most 4 GiB; every consumer must check actual physical
backing before indexing. The 256 PCBs have stride `0x300050`; PID indexes
this vector, never an image. PCB relative offsets stay unchanged: parent 0,
child 4, previous sibling 8, next sibling 12, status address 16, W0–W9
20–56, PC 60, SP 64, SR 68, flags 72, pages-used 76, page table 80.

The nine global words, in order, are max-processes, time-slice, buffer-size,
memory-size, running PID, clock count, kernel SP, scratch0, scratch1, at
`0x4000` through `0x4020` in four-byte increments. Every consumer that used
the predecessor addresses has migrated:

| Consumer | Status |
|---|---|
| `sackOS/kernel.asm` | Migrated (F2-06). Globals `0x4000..0x4020`, PCB base `0x4024`, KPTR `0x30009024`, bitmap `0x30109024`; the KPTR and bitmap constructions use a `+1` high half because `MV` sign-extends the low half `0x9024`. Kernel SP top is the constant `0xFFFD0000`, independent of `BUFFER_SIZE`. Setup publishes the status record last. |
| `machine/debug.go` | Migrated (F2-05). Reads globals, PCBs, KPTR and bitmap through `GlobalAddress`/`PCBAddress` and the layout constants; PCB stride/field offsets are unchanged. |
| `main_kernel.go` | Migrated (F2-05). Initializes max-processes, time-slice and buffer-size at `0x4000`, `0x4004`, `0x4008`; still accepts physical backing from 1 GiB + 4 KiB through 4 GiB. |
| `sackOS/abstract_implementation.md` | Migrated (F2-06). Documents this layout, the kernel stack reservation and the readiness rule. |

The kernel does not yet validate the host bootstrap (magic, version, ready);
no issue owns that check. Until the host writes its bootstrap (F2-16),
`ReadControlObservation` classifies the control map after kernel setup as
`malformed` ("bootstrap is uninitialized while other records are
populated"), because the kernel status record is populated while the host
bootstrap is still zero. Before setup it reports `uninitialized`.

`PhysicalAddress`, `VirtualAddress`, `ImageID`, `RequestID`, and
`PublicationToken` are distinct named uint32 types. Zero is unset/invalid for
ImageID, RequestID, and PublicationToken. ImageID is opaque, session-unique,
never recycled, and is not a PID. RequestID correlates one logical operation.
A PublicationToken identifies one publication in one slot and is the only
valid acknowledgment value for that publication. Equal integer values do
not make the named identity types interchangeable.

## Image staging, publication, and lifetime

The host assembles the image and transfers its bytes through the existing
buffer/host-input path. A queued load has not been admitted and performs no
source read, assembly, validation, transfer, or storage work. Once admitted,
the load expires the prior ImageID immediately, before source read/assembly,
validation, or storage; a later failure therefore leaves no logically valid
image. The 64-KiB buffer is staging/transfer memory only. ZEPA's load owner
validates the transferred bytes and copies a successful image into the one
protected RAM window `[0x3FFE0000,0x3FFF0000)`. There is one 4-byte
little-endian payload-length prefix followed by at most 65,532 payload
bytes; 65,533 is invalid. The descriptor length must equal this prefix. A
pure bounds/consistency check is declared for consumers; it does not assemble
or store images.

The load owner copies all bytes and initializes descriptor metadata before
publishing its nonzero metadata-notification token; it then publishes
lifecycle `Valid=1` as the final commit store. The designated notification
reader observes an outstanding token when it is nonzero and differs from ack;
it may acknowledge stale metadata even if `Valid=0`, without acquiring an
image. New init/exec readers instead require `Valid=1` regardless of whether
the notification token has already been acknowledged. Descriptor ack means only
“metadata consumed”; it does not change descriptor `Valid`, release image
bytes, or alone permit image-window overwrite. Logical validity is distinct
from byte lifetime:
admission expires the old ImageID immediately by storing `Valid=0`, without
resetting descriptor valid/ack tokens. This precedes source read/assembly,
validation, or storage; a queued/unadmitted attempt does nothing. Failure
leaves `Valid=0` and no valid ImageID. An independent reader that pinned the
image before admission may finish on unchanged bytes, but no write may
overwrite them until all such references end. New init/exec operations reject
the expired ID. If no prior reference remains, the single image window can be
reused immediately.

For successful commit, after waiting for any prior descriptor metadata
publication to be acknowledged and any pinned image reader to release, the
producer copies the complete length-prefixed image, prepares the descriptor
fields, and publishes a fresh nonzero descriptor publication token. It then
stores lifecycle `Valid=1` as the final commit store under the common
synchronization mechanism. Descriptor acknowledgment only advances the
metadata publication slot; it never sets or clears lifecycle `Valid`, nor
authorizes overwrite while image references remain. Every admitted load
attempt consumes a fresh nonzero, never-recycled generation value, including
failures. Descriptor `Generation` records only the latest successful image;
failed attempts may leave gaps and do not change this field. No multi-image
RAM store is defined here.

## Control map and wire records

The control map begins at physical `0x3FFD0000`; kernel virtual users add the
mapping offset. The v1 map is little-endian uint32 words, and every listed
offset is relative to the control base. Host bootstrap metadata occupies
`[+0x000,+0x100)` (256 bytes): magic `0x46324331` at `+0x00` (bytes
`31 43 32 46`), version 1 at `+0x04`, capabilities (zero) at `+0x08`, host
bootstrap-ready at `+0x0C`, control physical base at `+0x10`, image physical
base at `+0x14`, buffer physical base at `+0x18`, and effective executable
length at `+0x1C`. The 56 words from `+0x20` through `+0xFF` are reserved zero.
Host prepares metadata and executable bytes before Boot, clears its ready
field before changes, and publishes that ready word last. The kernel rejects
an unready host bootstrap, unknown magic, or unsupported version.

Executable bootstrap bytes occupy the separate range `[+0x200,+0x300)`
(256-byte maximum). Effective length must be nonzero, no greater than 256,
and a multiple of 4 bytes, matching the ZEPA fetch step (`PC += 4`); unused
bytes are zero. `[+0x1A0,+0x200)` is a reserved, zero-filled 96-byte gap, not
executable payload. The five mailbox records end at `+0x1A0`;
`ControlUsedBytes` is `0x300` including the executable bytes.

Host bootstrap-ready at `control+0x00C` is distinct from kernel status-ready
at `control+0x108`. The host prepares its metadata and executable bootstrap
before Boot and publishes host readiness. Only kernel initialization after
its ASM setup writes `status.ready=1`, last in the status record; host code
does not assert this readiness. Before kernel setup, protocol status is
uninitialized/unready. Neither ready word substitutes for descriptor
lifecycle `Valid` or a mailbox publication token.

Five independent word-aligned structures follow:

| Offset / size | Owner and word fields (offset relative to structure) |
|---|---|
| `+0x100 / 0x20` status | kernel writes after ASM setup: version `+0x00` (1), phase `+0x04`, ready `+0x08` (publish last), reserved `+0x0C..+0x1F` |
| `+0x120 / 0x20` descriptor | ZEPA loader publishes; controller/handler reader consumes: ImageID `+0x00`, payload length `+0x04`, physical image base `+0x08`, generation `+0x0C`, metadata valid token `+0x10`, metadata ack token `+0x14`, lifecycle Valid (`0`/`1`) `+0x18`, reserved zero `+0x1C` |
| `+0x140 / 0x20` request | host ingress (`Submit`) publishes; kernel controller consumes: kind `+0x00`, ImageID `+0x04`, PID `+0x08`, v1 flags=0 `+0x0C`, valid token `+0x10`, ack token `+0x14`, RequestID `+0x18`, reserved `+0x1C` |
| `+0x160 / 0x20` result | controller publishes; designated result reader consumes: kind `+0x00`, reason `+0x04`, PID `+0x08`, ImageID `+0x0C`, RequestID `+0x10`, valid token `+0x14`, ack token `+0x18`, termination code `+0x1C` |
| `+0x180 / 0x20` event | event producer publishes; designated event reader consumes: kind `+0x00`, reason `+0x04`, PID `+0x08`, ImageID `+0x0C`, RequestID `+0x10`, valid token `+0x14`, ack token `+0x18`, reserved `+0x1C` |

The bootstrap metadata, reserved gap, executable bytes, and every mailbox
slot are distinct; no ranges are overlaid. For every mailbox slot, one
producer owns its payload and valid token, and one designated consumer owns
its ack token. The producer waits until token-valid equals token-ack (or both
are zero), writes slot payload under common host/VM serialization or an
equivalent release/acquire synchronization mechanism, then publishes a new
nonzero token-valid. Readers consume a publication only when token-valid is
nonzero and differs from ack. The descriptor's lifecycle `Valid` is an
additional independent gate: image validators require `Valid=1` even if its
publication token has already been acknowledged. Ack does not make an invalid
descriptor valid. Descriptor metadata reuse waits for acknowledgment of the
previous descriptor publication; image-byte overwrite separately waits for
all pinned readers. Readiness, lifecycle `Valid`, and publication tokens are
independent. Token counters are unique per slot for one negotiated session
and are never reused. Exhaustion ends the session or requires a newly
negotiated epoch; wraparound is not a valid reuse strategy. The contract
defines no implicit ack on read.

Init/exec validation also requires host bootstrap-ready=1, kernel
`status.ready=1` (kernel setup is complete), and descriptor lifecycle
`Valid=1`. It must require `Valid=1` even after the descriptor notification
token has already been acknowledged, and verify nonzero/matching ImageID,
supported version, payload length and alignment/capacity, equality with the
little-endian window length prefix, and valid source mapping. An admitted
load first writes `Valid=0` without resetting valid/ack tokens and consumes a
fresh generation; it waits for descriptor metadata ack before reusing those
fields and for pinned byte references before any overwrite. On failure,
`Valid` remains zero and descriptor `Generation` still names the last
successful image. On success, after copying the full image/prefix and writing
descriptor ImageID, length, base, successful generation, reserved zero, and
a new notification token, the producer writes `Valid=1` last under the common
synchronization mechanism. Token ack never writes lifecycle `Valid`. The
generation allocator is a future owner responsibility: every admitted load,
including a failure, consumes a fresh nonzero value; only successful values
are copied into descriptor `Generation`, so gaps are expected.

## Ownership, operation order, and backpressure

* Host reads/assembles/transfers bytes only after a load is admitted, submits
  host-originated operations, and reads only designated result/event
  streams. ZEPA validates and commits bytes to the protected single image
  window, publishes/owns image identity and lifetime, and publishes the
  descriptor. Control ingress serializes host requests and allocates
  RequestIDs; kernel control consumes the request slot. Process handlers
  produce operation outcomes. The designated result and event readers
  record/handle their records, then explicitly ack their own slot tokens.
* RequestID is allocated before a request is published. Host `Submit` returns
  that already-published request's ID. Only host-originated operations carry
  a RequestID. Request ack means accepted, not completed.
* `SYSCALL #5` runs exec synchronously in the caller's trap handler: it
  takes no request slot, does not pass through admission, and publishes its
  events and result with RequestID 0 ("none"). There is no host transaction
  to close, and records are correlated by PID, ImageID and capture order:
  exec runs inside one trap handler with interrupts off from `exec-started`
  to its terminal record, so a PID has at most one exec in flight. Host
  RequestIDs start at 1, so an exec record never ends a host transaction.
  Request kind exec (3) stays reserved; no v1 ingress publishes it. This
  follows xv6 `exec()` and Linux `execve`, which are synchronous and
  identified by PID (the `sched_process_exec` tracepoint carries the PID,
  not an operation ID). One logical operation is admitted at a time; the next is
  admitted only after terminal result recording and ack and after event
  handling/backpressure permits it.
* Result is independently published and persists by RequestID (and the
  identifying PID/ImageID fields) through its acknowledgment, even if a PCB
  has been removed. Event acknowledgment is independent of result
  acknowledgment. Exec publishes `exec-started` and exactly one terminal
  event, each with its own event PublicationToken.
* There is one event slot and at most one bounded pending event outside the
  slot (`MaxPendingEvents=1`); this is not a general queue promise. If an
  event cannot drain, the producer retains only this bounded pending state,
  never spins in a kernel handler, and stops admission until the event slot
  drains. A terminal result can be recorded without waiting for event ack.
* Diagnostic reason values are none=0, invalid-image=1,
  image-unavailable=2, no-frames=3, no-pcb=4, invalid-layout=5. Request
  kinds are load=1, init=2, exec=3; result kinds are load-ok=1,
  load-failed=2, init-created=3, init-failed=4, exec-succeeded=5,
  exec-failed=6; event kinds are init-created=1, init-failed=2,
  exec-started=3, exec-succeeded=4, exec-failed=5. Phases are
  uninitialized=0, ready=1, loading=2, initializing=3, executing=4,
  failed=5. Zero is reserved for “none” in enum fields. Termination code 3
  remains insufficient frames and code 4 is invalid reference/image; do not
  redefine existing codes 1–2 or any other syscall meaning.

### Host control FIFO and result store (F2-13)

`control.go` implements the host side of the ordering rules above. Its
design follows io_uring: a submission FIFO, a completion store, and explicit
acknowledgment by the reader.

* **Submission.** `Submit` validates the request (registered kind, flags 0,
  no preset RequestID or tokens), allocates the next RequestID, and appends
  it to a FIFO of `ControlQueueCapacity` (8) entries. It never blocks: a
  full FIFO returns `ErrControlQueueFull`. RequestIDs start at 1 and are
  never recycled; exhaustion returns `ErrControlRequestIDsExhausted`.
* **Admission.** The CPU owner admits the head of the FIFO at a safe point
  when the host bootstrap is published, `status.ready=1`, no guest operation
  phase is active, the result and event slots are drained, no transaction is
  in service, and the host store has room for one operation's records (one
  result, two events). The admitted request is the single control
  transaction in service. Its `ControlOperation.Start` runs under the machine
  mutex; off-lock work (assembly) reports back with
  `ControlTransaction.Continue`, which runs at a later instruction boundary
  outside a handler and with the result slot drained. The transaction ends
  only when a result carrying its RequestID is captured.
* **Capture.** The designated reader of the result and event slots is the
  CPU owner. After every instruction it copies each slot whose valid token
  differs from its ack into the host store and writes the ack, so a slot is
  free before the next instruction. The copy does not reference the PCB, so
  it survives PCB removal and PID reuse.
* **Two acknowledgment layers.** The slot ack in RAM is written by capture
  and means "stored on the host". Host consumers (the TUI) read and
  acknowledge the host copy through `ReadResult`/`AckResult` and
  `ReadEvent`/`AckEvent`: the oldest record is returned until it is
  acknowledged by its `ValidToken`, and reading never acknowledges. Results
  and events are independent streams; a terminal result may be read before
  the event that preceded it.
* **Backpressure.** The store holds one full FIFO of records
  (`ControlResultStoreCapacity` 8, `ControlEventStoreCapacity` 16), and
  admission reserves room for one operation's records. Exec results and
  events do not pass through admission and may use that room first. A record
  that does not fit stays unacknowledged in its slot: for an event,
  `event_publish` returns 6 (slot busy) and the kernel keeps its bounded
  pending event as described above; a pending continuation waits for the
  result slot to drain. Every host ack wakes the CPU owner, which captures
  the waiting record even while the CPU is stopped. No record is dropped.
* **Lock order.** The machine mutex, then the control mutex. Code holding the
  control mutex never takes the machine mutex, and no lock is held while
  waiting for the CPU, a reader, or off-lock work.

### Concrete load → init → exec-failed trace (contract example only)

The following sample IDs make the publication and acknowledgment order
explicit; the numbers are illustrative session values, not allocated by
these definitions. A single operation is in flight at a time. For brevity,
`valid/ack` shows the token words in the named slot, and each next token is
new for its own slot.

1. **Load request 41.** The request producer allocates RequestID 41 before
   publishing a load request (ImageID is still zero); for example
   request-slot `valid=11, ack=10`. Kernel control accepts it and acknowledges
   token 11. This is the load's admission; any previous ImageID expires here,
   before source read or assembly. Host then transfers the 128-byte payload
   through the staging buffer. ZEPA validates the bytes, copies the
   length-prefixed payload into the protected image window, assigns ImageID
   7, and then publishes its descriptor last (descriptor `valid=8, ack=7`,
   length=128, generation=1). The designated descriptor reader consumes the
   metadata and explicitly writes descriptor `ack=8`. This ack confirms
   metadata consumption only: it does not release the image window or permit
   overwrite. The load result is published as `load-ok`, RequestID 41,
   ImageID 7 (result `valid=21, ack=20`) and is recorded/acked as token 21.
   Only after this terminal result ack may init be admitted.
2. **Init request 42.** The producer publishes init for ImageID 7 with
   RequestID 42 (request `valid=12, ack=11`); the controller accepts and
   acknowledges token 12. Its `init-created` result for PID 8 and ImageID 7
   is published at result `valid=22, ack=21`; the designated reader records
   it and acknowledges token 22. The init-created event is independently
   published and handled/acked (for example event `valid=2, ack=1`, then
   `ack=2`). Only after the result is acknowledged and event handling has
   drained may another host operation be admitted.
3. **Exec by PID 8.** PID 8's bootstrap issues `SYSCALL #5` with ImageID 7
   in W8. Exec runs in that trap handler and takes no request slot or
   RequestID. While the handler holds its image reference, image 7 remains
   immutable. It publishes `exec-started` with RequestID 0 and event
   `valid=3, ack=2`; the event reader has not yet acknowledged token 3.
   Exec then fails for insufficient frames: the durable result is
    `exec-failed`, reason `no-frames` (3), PID 8, ImageID 7, RequestID 0,
    termination code 3, published independently as result
    `valid=23, ack=22`. If failure cleanup removes PID 8's PCB, this result
    remains identifiable by PID 8, ImageID 7 and its order after
    `exec-started`; it does not depend on the PCB. The result reader records and acknowledges token 23 even while the
    started event remains unacknowledged.
4. The terminal `exec-failed` event cannot overwrite the unacknowledged
   `exec-started` event. Its one bounded pending-event entry is retained
   outside the slot; the result publication and result ack above do not wait
   for that event. No handler spins, and no next request is admitted. When
   the event reader handles/acks started token 3, the producer drains the
   pending terminal event into the slot (`valid=4, ack=3`). The reader then
   handles and acknowledges terminal token 4 (`ack=4`). Only after the
   terminal result has been recorded and acked **and** event backpressure has
   drained can another operation be admitted. The image reference is released when the operation/readers no
   longer hold it; descriptor ack alone never authorized replacement.

This trace specifies contract ordering and ownership only. It does not claim
that any loader, controller, event queue, service, or runtime behavior is
implemented.

### Replacement admission, failure, and pinned-reader trace (contract example only)

Assume ImageID A is currently valid. An init or exec operation on A is active,
and the host queues load B. While B is queued/unadmitted, A remains valid and
the active operation may continue using it. The queued load does not begin
reading or assembling B's source. B cannot be admitted until the active
operation has a recorded and acknowledged terminal result and any required
event backpressure has drained.

At B admission, A's ImageID expires immediately, before reading or assembling
B, validation, transfer, or storage. From this point, a newly admitted
init(A) or exec(A) is rejected, even though bytes for A may still physically
remain. An independent reader that pinned A before B was admitted may finish
on those unchanged bytes; descriptor acknowledgment did not release that
reference. If no such reader remains, the single image window is reusable
immediately. If a reader remains, B may validate but cannot overwrite the
window until that reader releases its reference.

If admitted load B fails at source read, assembly, validation, or storage,
its load-failed result is recorded and acknowledged, and there is no valid
ImageID—not A and not B. After the active load's terminal result/event gates
allow another operation, an init(A) request or an exec(A) trap is rejected
as unavailable. If a prior reader still pins A's bytes, those bytes remain
immutable until it finishes, but they are not available as a valid image; no
multi-image store is implied. A failure before the pinned reader releases
must leave A's bytes unchanged; storage/reuse cannot begin until release.
Once that reader releases the bytes (or immediately if there was no reader),
a later admitted successful load may reuse the window. It copies the new
image completely, then publishes fresh, session-unique ImageID C in the
descriptor. The descriptor reader's ack for C confirms metadata consumption
only and does not authorize a later overwrite while C has references.

This is a definitions-only ordering example, not implemented load behavior.

## ASM helper ABI proposal

These are proposed helper conventions, not implemented helpers. They follow
the existing `map_page` return linkage: W8 carries the return address and
the helper returns with `JMPR W8`. Nested calls must save and restore W8.

| Helper | Inputs | Result in W9 |
|---|---|---|
| page release | W7 = PCB kernel virtual address; W6 = page-table virtual address | 0 success, 3 insufficient frames, or 5 invalid layout |
| image validation (`image_validate`) | W9 = requested ImageID | 0 accepted with W7 = payload length; 1 invalid-image, 2 image-unavailable or 5 invalid-layout |
| event publication (`event_publish`) | W7 = event-slot kernel virtual address (`0xFFFD0180`); W5 = event kind; W0 = PID; W1 = ImageID; W2 = reason; W3 = RequestID | 0 published with W6 = new valid token; 5 invalid slot, kind or token exhaustion; 6 slot busy |

All of these preserve W8, W0–W4, UPTR, KPTR, SP, and PCB parent/child/previous
sibling/next sibling fields. All may clobber W5–W7, W9, and status flags.
Helpers validate pointers before stores and synchronize publication.

F2-10 implemented the validation and publication helpers in
`sackOS/kernel.asm`. `sackOS/abstract_implementation.md` documents them. They refine the earlier
single event row as follows:

- Validation is a separate, read-only helper. Its W9 results are
  DiagnosticReason values: reference problems (zero, mismatched or expired
  ImageID, host or kernel not ready) return 2, image content problems
  (base, length, alignment, capacity, length prefix) return 1, and protocol
  or layout problems (backing, magic, version, an unmapped or misdirected
  window page) return 5. Window mappings are checked in the KPTR before the
  window is read.
- The publisher allocates the token itself as the slot's valid token plus
  one, so callers keep no counter. It takes the record fields in W0–W3,
  which it only reads, and stores the valid token last. It never stores the
  ack word.
- Result 6 (slot busy) is a helper result, not a DiagnosticReason. The
  publisher writes nothing and does not wait. The caller must handle it:
  keep its one bounded pending event and stop admission until the reader
  acknowledges the slot.

These
register conventions do not add syscall or argv semantics. The scoped exec
boundary remains `SYSCALL #5` with ImageID in W8; the existing syscall
instruction places its immediate in W9. Front 1's contract remains the
authority for all other syscall and argv details.

## General ordering and lifetime references

The ordering and reference-lifetime rationale follows general principles
described in the [Linux kernel memory-barrier documentation](https://docs.kernel.org/core-api/wrappers/memory-barriers.html)
and [Linux `kref` documentation](https://docs.kernel.org/core-api/kref.html).
These references are conceptual guidance only: ZEPA's numeric offsets,
readiness fields, tokens, and publication ABI are original to this contract,
not Linux ABI or a claim of Linux runtime behavior.
