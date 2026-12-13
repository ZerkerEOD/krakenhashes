# The John the Ripper Engine

KrakenHashes can crack with **John the Ripper (jumbo)** as well as hashcat. The two are
**co-equal engines**: when you create a job, preset, or workflow step you pick the engine for
that attack, and the system schedules, distributes, and tracks it the same way regardless of which
one you chose.

!!! info "John turns on when a binary is added"
    John has **no separate on/off switch**. The engine becomes available as soon as your operator
    registers a verified John binary; until then the engine selector and all John-specific options
    stay hidden and the API rejects John jobs — KrakenHashes behaves exactly as a hashcat-only
    system. If you don't see an engine selector when creating a job, no John binary has been
    registered on your deployment. See
    [Adding John binaries](../admin-guide/resource-management/binaries.md#adding-john-the-ripper-binaries).

## Why two engines?

hashcat and John the Ripper have different strengths and, between them, cover more hash formats
than either does alone. Some formats are supported by both tools; a few are supported only by John.
Rather than force every attack through one tool, KrakenHashes lets you choose the right engine per
attack:

- Keep using hashcat for everything you do today — it remains the default.
- Reach for John when a hash type is only supported there, or when you prefer John's handling of a
  particular format.

The engine is a property of the individual attack, so a single hashlist can be worked by hashcat
jobs and John jobs at the same time, and a workflow can mix steps of each engine.

## Picking an engine

You choose the engine wherever an attack is defined:

- **Custom jobs** — the engine selector appears in the create-job dialog. See
  [Choosing a cracking engine](jobs-workflows.md#choosing-a-cracking-engine).
- **Preset jobs** — the engine is part of the preset template.
- **Workflow steps** — each step carries its preset's engine, so one workflow can interleave
  hashcat and John steps.

The engine you pick must be **supported by the hashlist's hash type**. Each hash type records which
engines it works with:

- **Shared types** support both hashcat and John.
- **John-only types** support John exclusively (these use reserved IDs at or above 1,000,000).

If you select an engine the hash type does not support, the job is rejected with an explanation.
See the [Hash Types reference](../reference/hash-types.md#engine-support) for how engine support is
recorded per type.

## What John can do this release

| Capability | John support |
|------------|--------------|
| Wordlist attack | :material-check: Yes |
| Wordlist + rules | :material-check: Yes (John-type rules only) |
| Mask attack | :material-check: Yes |
| Mask increment (increment / increment_inverse) | :material-close: hashcat only |
| Combinator, hybrid, association | :material-close: hashcat only |
| Loopback, wordlist filtering, multiple/compressed wordlists | :material-close: hashcat only |

When John is selected, only the attack modes it supports are offered; the others are hidden for John
and rejected by the API. Attack modes that are hashcat-only stay available as normal when you choose
hashcat.

!!! note "Rules are engine-specific"
    John jobs use **John-type** rule files only, and hashcat jobs use **hashcat-type** rule files
    only — the two libraries never mix. See
    [John rules](wordlists-rules.md#john-the-ripper-rules) for the format and upload rules.

## Compute: CPU (OpenCL planned)

**This release runs John on the CPU.** Each job still carries a **compute preference**, but every
value currently resolves to CPU — OpenCL is not available yet.

| Preference | Behavior this release |
|------------|-----------------------|
| **Auto** (default) | Resolves to CPU |
| **CPU** | CPU candidate generation |
| **OpenCL** | Accepted, but currently runs on CPU (OpenCL not yet wired) |

OpenCL support — per-agent John OpenCL devices, OpenCL formats, and auto-selecting a GPU when one is
available — is planned for a later release. hashcat and John benchmarks are kept separate per engine
and compute type, so the two engines' speeds never overwrite each other.

## Distribution across agents

John jobs are split across your agents from the start, just like hashcat jobs. Instead of a keyspace
range, a John chunk is a **node range** passed to John as `--node=MIN-MAX/TOTAL`, which tells each
agent to work its slice of the candidate stream.

!!! warning "John chunks are atomic"
    Because John's node split interleaves candidates by line number, a partial chunk does not cover a
    contiguous prefix of work. A John chunk therefore either completes or **reopens whole** — a
    stopped, interrupted, or failed chunk is re-run from the beginning on the next agent. No partial
    progress is carried over within a chunk. Completed chunks are never re-run.

Even though chunks are atomic, a John job still finishes cleanly: the scheduler **reserves the final
node** of the keyspace so the last slice of work always has an agent available to complete it, rather
than being stranded when agents free up in the wrong order.

Progress on the Job Details page is driven by the percentage John reports in its status line, so a
John job's progress bar and time estimates behave like any other job's.

For the full technical model, see
[John Engine Architecture](../reference/architecture/john-engine.md).

## Capability gating

Not every agent can run every John job. Agents **advertise which engines they support**, and the
scheduler only ever hands a John task to an agent that advertises John. An older, hashcat-only agent
— one that predates John support, or a build without a John binary — is never assigned a John task,
so it can never try to run a John job as hashcat by mistake.

Agents also report **which John formats their build supports** and its **version**. If a hash type
needs a format an agent's John build doesn't provide, or needs a newer John version than the agent
has, the scheduler skips that agent for that job (and records why in the agent idle reasons). This
check **fails open**: an agent that hasn't reported its formats yet still receives John work, so
rolling out or upgrading agents never strands jobs.

This means you can roll John out gradually: add John binaries and bring John-capable agents online
while your existing hashcat agents keep working unchanged.

## Related pages

- [Choosing a cracking engine](jobs-workflows.md#choosing-a-cracking-engine) — picking the engine
  and per-engine options when creating a job
- [John rules](wordlists-rules.md#john-the-ripper-rules) — John rule libraries and upload rules
- [Hash Types reference](../reference/hash-types.md#engine-support) — the John columns and the
  John-only ID range
- [Managing Binaries](../admin-guide/resource-management/binaries.md#adding-john-the-ripper-binaries)
  — adding John binaries and enabling the engine (administrators)
- [John Engine Architecture](../reference/architecture/john-engine.md) — node ranges, atomic chunks,
  compute resolution, and converters
