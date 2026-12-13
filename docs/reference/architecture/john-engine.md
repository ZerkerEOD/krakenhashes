# John the Ripper Engine Architecture

This document describes how KrakenHashes runs **John the Ripper (jumbo)** as a second cracking
engine alongside hashcat. For the user-facing overview, see
[The John the Ripper Engine](../../user-guide/john-engine.md).

## Overview

John is a **co-equal engine**: the engine is chosen per job, preset, or workflow step, and the
scheduler, dispatcher, progress tracking, and crack handling are engine-aware. hashcat remains the
default and its behavior is unchanged. John has **no on/off toggle**: it becomes available as soon as
an operator registers a verified John binary (see [Enablement](#enablement)).

## The engine field

Each job and preset carries two engine-related values:

| Field | Purpose |
|-------|---------|
| `engine` | `hashcat` (default) or `john`; reuses the existing `binary_type` enum |
| `engine_options` (JSONB) | Engine-specific options — for John, the compute preference (`auto` / `cpu` / `opencl`) |

Scheduler units read these through the existing job JOIN. The engine and the resolved John format
are added to the task assignment and benchmark request payloads so agents know which engine and
format to run.

## Hash types and engine support

Hash types record engine support in the existing `hash_types` table:

| Column | Meaning |
|--------|---------|
| `john_format` | John's format name for this type (e.g. the `--format=` value) |
| `john_opencl_format` | Optional OpenCL format name, when John offers one |
| `hashcat_supported` | Whether hashcat can crack this type (default `true`) |
| `john_input_kind` | Converter id for building John input (default `verbatim`) |
| `john_min_version` | Optional minimum John build version this type's format needs (`NULL` = no floor) |

John-only types take IDs from a **reserved range at or above 1,000,000** with
`hashcat_supported = false`. Job creation rejects an engine a hash type does not support. See the
[Hash Types reference](../hash-types.md#engine-support) for the column details.

## Virtual nodes and distribution

John jobs are distributed across agents using John's node mechanism rather than a candidate
offset/limit:

- A John unit's `base_keyspace` is a **node count** (`TOTAL`).
- A chunk is a node range `[a, b)` dispatched as `--node=a+1-b/TOTAL`.
- The existing interval math (`firstGap`, undispatched-keyspace checks, coverage gates) is
  unit-agnostic and is reused unchanged — a node range tiles `[0, TOTAL)` exactly like a keyspace
  range does.

`TOTAL` is fixed at creation from estimated candidates divided by `(reference speed × chunk
duration)`, with headroom and clamping. Chunk sizing then yields the number of nodes per chunk from
each agent's measured speed.

### Effective keyspace

Effective keyspace is computed in Go with **no John execution on the server**:

- Wordlist attack: `wordlist_lines × rule_count`
- Mask attack: mask cardinality (`calculateMaskKeyspace`)

It is marked **accurate at creation** (following the association-attack / mode-9 template), so the
forced-benchmark gate does not stall the job. John jobs are skipped in the wordlist-update base
rewrite and in pending-keyspace repair, next to the existing association-attack skips.

### Atomic chunks

John's node split interleaves candidates by line number (`line_number % node_count`), so a partial
chunk covers no contiguous prefix of work. Consequences:

- The agent never advances `keyspace_processed` within a John chunk.
- A stopped or failed chunk **reopens whole** and is re-run from the start on the next agent.
- Progress display uses the percent from John's status line via an engine branch in the progress
  ingest; the agent also reports `effective_progress` so the chunk-overrun guard sees activity.
- **Terminal-node reservation:** a multi-node John chunk is never dispatched ending exactly at
  `TOTAL`. A john-jumbo `--node=a-b/TOTAL` range whose upper bound equals `TOTAL` and that carries
  real work can hang instead of exiting cleanly. The dispatcher caps such a chunk at `TOTAL-1` and
  dispatches the final node as its own single-node chunk, so a larger John job always completes its
  last chunk.
- Because John reports **0% keyspace progress until a chunk finishes**, the chunk-overrun guard does
  not charge a John chunk a benchmark failure for lack of keyspace progress (doing so would wrongly
  blocklist the only agent). It still acts as a stall backstop via the ordinary task-retry budget.

A known cost of this model: in wordlist mode every chunk reads the whole wordlist while skipping the
other nodes' lines.

See [Chunking System](chunking.md) and [Scheduler v2 Overview](scheduler-v2-overview.md) for the
shared interval and dispatch machinery, and [Association Attack](association-attack.md) for the
accurate-at-creation keyspace pattern this reuses.

## Compute resolution

**This release runs John on CPU only.** The `john_compute` option (`auto` / `cpu` / `opencl`) is
accepted and stored, but every value currently resolves to **CPU**: OpenCL is not wired yet (no hash
type ships a `john_opencl_format`, agents do not report John OpenCL devices, and the benchmark scope
is fixed to `cpu`). Selecting `opencl` or `auto` therefore behaves exactly like `cpu`.

Planned (not functional this release): `auto` would select OpenCL when the hash type has a
`john_opencl_format` **and** the agent has an enabled John OpenCL device; `opencl` would force it
where supported. Agents would report John's OpenCL device list (`--list=opencl-devices`) mapped onto
the existing PCI-keyed physical devices as a **John device id** beside the hashcat device id.

Benchmark tables and the progress EWMA carry `engine` and `compute` in their keys, so John and
hashcat speeds for the same hash type never overwrite each other.

## Capability gating

Agents advertise a `capabilities` set in their status (absent means hashcat-only), stored on the
agent row following the `file_map_ready` pattern. The scheduler wraps the compatibility function
with an engine check (the same shape as the cloud-isolation wrapper), which preemption and
idle-reason diagnostics pick up automatically.

This is what prevents an old or hashcat-only agent from ever being assigned a John task and trying
to run it as `hashcat -m 0`.

### John format and version matrix

Agents additionally probe their John build and report its **version** (`john_version`) and the
**formats it supports** (`john_formats`, parsed from `john --list=formats`). A hash type may declare a
`john_min_version`. A second scheduler layer gates a John unit off an agent when there is **positive
evidence of incompatibility**:

- the agent reports a non-empty format list that does **not** contain the hash type's `john_format`, or
- the hash type sets a `john_min_version` and the agent's reported version is cleanly older.

The matrix **fails open**: an agent that has not yet reported formats (an older agent, or a probe that
returned nothing), a hash type with no `john_min_version`, and any version string that cannot be
parsed on either side all ALLOW the job. The gate therefore never strands work on incomplete data,
and when it does skip an agent the reason surfaces in the idle-reason diagnostics.

## Rules

- John jobs attach only `rule_type = john` files; hashcat jobs only hashcat-type files.
- A John rule file is the **body of a single rule section**. The agent writes a per-task John config
  with one section that `include`s the uploaded body.
- Upload **rejects** files that contain `[section]` headers, because the body must not redeclare a
  section.
- A John-aware rule counter is used (hashcat's counter miscounts John syntax); the resulting count
  is an **estimate**.

See [Rules Management — John the Ripper rules](../../admin-guide/resource-management/rules.md#john-the-ripper-rule-format-and-upload)
for the operator-facing rules.

## Binaries

The admin flow is identical to hashcat (URL or direct upload). Because upstream publishes no Linux
John release, KrakenHashes publishes John packages from CI so a direct download link exists.

- Supported archive formats include `.zip` alongside hashcat's `.7z`.
- **Package layout rule:** after stripping a single top-level directory, the executable is found at
  `run/john[.exe]` or `john[.exe]`. (Upstream Windows archives already satisfy this.)
- Agents gain per-engine executable discovery and `.zip` extraction. Binary resolution,
  `/api/binary/patterns`, and defaults are type-filtered, and agents get a separate
  `john_binary_version` pattern.
- The backend **skips server-side extraction** for John archives (the server never runs John).

See [Binary Version Patterns](binary-version-patterns.md) for the pattern-matching model, which is
shared with hashcat.

## Cracks and input conversion

The backend builds John's input file from the same hashlist snapshot used elsewhere:

- Each line is `<tag>:<john ciphertext>`, with the tag placed in John's login field, plus a
  tag-to-`hash_value` map.
- Converters for multi-field types (NetNTLM, `hash:salt`, pwdump, …) live in one backend package and
  are selected by the hash type's `john_input_kind`.

The John executor resolves cracks with `john --show` against its per-task pot file and writes them
as `hash:plain` lines to the existing `outfile/<task>.txt`. Because the output format matches the
hashcat path, crack batching, retransmit, the delete handshake, and backend matching on exact
`hash_value` are all reused unchanged.

## Enablement

John has **no on/off switch**. The engine is available exactly when an operator has registered at
least one **active, verified John binary**; removing the last John binary makes it unavailable again.
This single source of truth (a live count of active, verified John binaries) backs both:

- the `GET /api/engines` endpoint (which the frontend reads to decide whether to show the engine
  selector and John options), and
- the server-side validation that accepts or rejects John jobs.

With no John binary registered, `/api/engines` reports John unavailable, the UI renders exactly as a
hashcat-only system, and any John job is rejected by the API with a 400. Registering a verified John
binary turns the UI and the API on together with no restart — the check is evaluated live on every
request. Per job, an agent must *additionally* advertise the `john` capability and satisfy the
[format/version matrix](#john-format-and-version-matrix). See
[Enabling the John engine](../../admin-guide/resource-management/binaries.md#enabling-the-john-engine).

## Related documentation

- [The John the Ripper Engine](../../user-guide/john-engine.md) — user-facing overview
- [Choosing a cracking engine](../../user-guide/jobs-workflows.md#choosing-a-cracking-engine)
- [Hash Types reference](../hash-types.md#engine-support)
- [Chunking System](chunking.md) and [Scheduler v2 Overview](scheduler-v2-overview.md)
- [Association Attack](association-attack.md) — the accurate-at-creation keyspace template
- [Binary Version Patterns](binary-version-patterns.md)
