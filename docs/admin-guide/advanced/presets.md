# Preset Jobs and Job Workflows

## Overview

KrakenHashes provides two powerful features for standardizing and automating password cracking strategies:

- **Preset Jobs**: Pre-configured job templates that define specific attack strategies
- **Job Workflows**: Ordered sequences of preset jobs that execute systematically

These features allow administrators to create reusable attack strategies that can be consistently applied across different hashlists, ensuring thorough and efficient password recovery.

## Preset Jobs

### What are Preset Jobs?

Preset jobs are templates that encapsulate all the parameters needed for a specific password cracking attack. Think of them as recipes that define:
- Which wordlists to use
- Which rules to apply
- What attack mode to employ
- How much priority the job should have
- Various execution parameters

### Creating a Preset Job

To create a new preset job:

1. Navigate to **Admin** > **Preset Jobs**
2. Click the **"Create Preset Job"** button

<screenshot: Preset Jobs list page with Create button highlighted>

3. Fill in the preset job details:

#### Basic Information
- **Name**: A unique, descriptive name (e.g., "Common Passwords with Rules")
- **Attack Mode**: Select the hashcat attack mode (see Attack Modes section below)
- **Priority**: Set execution priority (0-1000, higher = more important)
- **Binary Version**: Select a version pattern (e.g., `default`, `7.x`, `7.1.x`, `7.1.2`). Use `default` for maximum agent compatibility, or specific patterns to require certain hashcat versions. See [Binary Version Patterns](../../reference/architecture/binary-version-patterns.md) for pattern syntax and compatibility rules.

<screenshot: Preset job form showing basic fields>

#### Attack-Specific Configuration
Based on the selected attack mode, different fields will appear:

- **Wordlists**: Select one or more wordlists (depending on attack mode)
- **Rules**: Select rule files to apply transformations
- **Mask**: Define patterns for brute force attacks (e.g., `?d?d?d?d` for 4 digits)

<screenshot: Attack mode dropdown with dynamic fields appearing>

#### Advanced Options
- **Chunk Size**: Time allocation per work unit (default: 900 seconds)
- **Small Job**: Check if this is a quick-running job
- **Allow High Priority Override**: Enable this job to interrupt lower priority running jobs (see details below)
- **Status Updates**: Enable real-time progress reporting

### Cracking Engine

A preset job stores the **cracking engine** — **hashcat** (default) or
[John the Ripper](../../user-guide/john-engine.md) — as part of the template, and every workflow
step built from that preset inherits it. A single workflow can therefore interleave hashcat and John
steps.

- The engine selector only appears when an operator has
  [enabled the John engine](../resource-management/binaries.md#enabling-the-john-engine); otherwise
  presets are hashcat, exactly as before.
- For a **John** preset, a **compute preference** (`auto` / `cpu` / `opencl`) is stored alongside the
  engine. All three resolve to **CPU** this release — John's OpenCL/GPU path is not yet wired — so
  the value is kept for forward compatibility only.
- The engine must be supported by the hash type the preset is run against, and the **attack modes**
  offered change with the engine: John supports **wordlist (with or without rules)** and **mask**
  only. Combinator, hybrid, and association are hashcat-only.
- **Rules** are engine-specific: a John preset selects **John-type** rules, a hashcat preset
  **Hashcat-type** rules. The rule picker filters to the chosen engine automatically.

See [Choosing a cracking engine](../../user-guide/jobs-workflows.md#choosing-a-cracking-engine) for
the user-facing walkthrough.

### Creating a Preset from a Cloned Job

Instead of rebuilding a known-good attack by hand, you can save the configuration of a past job as a
reusable preset. Any job can be cloned, and in clone mode the dialog offers two outcomes:

- **New Job**: recreate the job against a hashlist (the default, available to all users).
- **Preset**: save the job's attack configuration as a named preset (admin only).

To save a cloned job as a preset:

1. Open the **Clone** action on a job, from either the Jobs list row action or the job's detail page.
2. Switch to the **Preset** tab. This tab is shown to administrators only.
3. Review and adjust the prefilled attack configuration. The same fields as a hand-built preset are
   editable here.
4. Enter a **Preset Name**. It is defaulted from the source job name and is required.
5. Click **Save Preset**. On success you are taken to the Preset Jobs list, and the new preset is
   immediately usable on any hashlist.

<screenshot: Clone dialog with the Preset tab selected and a preset name entered>

**What carries over**

The attack configuration is copied verbatim: attack mode, mask, wordlists, rules, increment settings,
custom charsets, hex charset, engine and engine options, and binary version. The source hashlist,
client, priority, and agent limits are not part of a reusable preset; a preset is bound to a hashlist
only when it is run.

**What cannot be saved**

Some job resources are specific to a single hashlist and cannot live in a reusable preset:

- **Association attacks (mode 9)** cannot be saved. The association wordlist is tied to one hashlist,
  so the Preset tab blocks the save with an explanation.
- **Client wordlists, client potfiles, and pre-filtered (ephemeral) wordlists** are dropped. Each
  dropped resource is listed in a warning after the preset is saved, and the Preset tab shows an
  advance notice when the source job uses any of them.
- If removing those resources would leave the attack with nothing to run, for example a straight
  attack whose only wordlist was client-specific, the save is rejected.

**Duplicate detection**

Before creating the preset, the server compares it against existing presets on the fields that
define an attack: attack mode, mask, the wordlist and rule sets (order-insensitive), increment
settings, charsets, hex charset, engine and engine options, and binary version. Name, priority,
agent limits, chunk size, hash type, and scheduling fields are ignored. If an equivalent preset
already exists, the save is rejected and the matching preset is named, so you reuse it rather than
create a near-duplicate.

### High Priority Override Feature

The **Allow High Priority Override** option gives a preset job special privileges in the scheduling system:

#### What It Does
When enabled, this preset job can interrupt lower priority jobs that are currently running, but only when:
1. No agents are available for assignment
2. This job has a higher priority than running jobs — and a priority above 0, since a priority-0 job
   never preempts anything
3. The system-wide "Job Interruption Enabled" setting is active

#### When to Use It
Enable high priority override for jobs that:
- Respond to security incidents or breaches
- Have strict compliance or legal deadlines
- Support time-sensitive investigations
- Require immediate results for critical business decisions

#### How Interruption Works
1. **Automatic Process**: The system picks the newest running task at the lowest priority — the one
   with the least invested progress to give up
2. **Graceful Interruption**: The agent receives a stop command and reports its final position
3. **Truncate and Re-queue**: If the agent got far enough to report a restore point, the stopped task
   is closed out as **completed** for the keyspace it actually finished (it does *not* go back to
   "pending"), and the unfinished remainder returns to the job's queue as undispatched work
4. **Or Release Outright**: If it made no progress at all, there is nothing to keep — the task row is
   **deleted** and its whole range re-opens, unless it had already produced cracks, in which case it
   ends **`cancelled`** so the crack attribution survives. No scheduler-v2 stop recovery marks a task
   `failed` — that status is mostly for failures the agent itself reports, plus the one server-side
   case where an unreliable agent burns through `max_chunk_retry_attempts`
5. **Automatic Resumption**: The re-opened range is dispatched again — often to a different agent — as
   soon as one is free
6. **No Work Lost**: Completed keyspace is permanently recorded, so nothing is re-run

See [Job Priority — Job Interruption Behavior](job-priority.md#job-interruption-behavior) for the
full model.

#### Best Practices
- **Use Sparingly**: Reserve this feature for truly critical jobs
- **Set Appropriate Priority**: Jobs with override should have priority 70+ to justify interruption
- **Monitor Impact**: Track how often jobs are interrupted to ensure system efficiency
- **Document Usage**: Maintain clear policies about when to enable this feature

#### Example Scenarios

**Emergency Incident Response**:
- Priority: 95
- Allow High Priority Override: ✓ Yes
- Justification: Active security breach requires immediate password analysis

**Routine Security Audit**:
- Priority: 50
- Allow High Priority Override: ✗ No
- Justification: Standard assessment with flexible timeline

**Compliance Deadline Today**:
- Priority: 85
- Allow High Priority Override: ✓ Yes
- Justification: Regulatory requirement with penalty for non-compliance

### Attack Modes

KrakenHashes supports six different attack modes:

#### 1. Straight Attack (Mode 0)
The most common dictionary attack with optional rule transformations.
- **Requirements**: 1 wordlist, 0 or more rules
- **Example**: Using `rockyou.txt` with `best64.rule`

#### 2. Combination Attack (Mode 1)
Combines words from two different wordlists.
- **Requirements**: Exactly 2 wordlists, no rules
- **Example**: Combining `firstnames.txt` with `years.txt` to get "John2023"

<screenshot: Combination mode showing two wordlist dropdowns>

#### 3. Brute Force Attack (Mode 3)
Generates passwords based on mask patterns.
- **Requirements**: Mask pattern only, no wordlists
- **Common Masks**:
  - `?d?d?d?d` - 4 digits (0000-9999)
  - `?l?l?l?l?l?l` - 6 lowercase letters
  - `?u?l?l?l?d?d` - Capital + 3 lowercase + 2 digits

<screenshot: Mask field with pattern examples>

##### Increment Mode (Optional)

!!! note "hashcat engine only"
    Mask increment is a hashcat feature. It is **not available when the engine is John** this
    release — the engine selector hides the control for John, and the API rejects a John preset
    (or custom job) that sets an increment mode.

Enable increment mode for brute force attacks to automatically test mask patterns of increasing lengths:

- **Increment Mode**: Toggle to enable (`increment` or `increment_inverse`)
- **Increment Min**: Minimum mask length to start with (default: 1)
- **Increment Max**: Maximum mask length to end with (default: mask length)

**Example**: Mask `?d?d?d?d` with min=2, max=4 tests:

1. `?d?d` (00-99)
2. `?d?d?d` (000-999)
3. `?d?d?d?d` (0000-9999)

**Increment Inverse**: Starts from longest mask and works down to shortest. Useful when longer passwords are more likely.

!!! tip "When to Use Increment Mode"
    - **PIN Discovery**: Testing 4-8 digit PINs with a single preset job
    - **Length Exploration**: When password length policies are unknown
    - **Exhaustive Searches**: Covering all lengths up to a maximum systematically

!!! note "Technical Details"
    KrakenHashes decomposes increment mode jobs into discrete "layers" (one per mask length) for efficient distributed processing. Each layer is scheduled and tracked independently, allowing multiple agents to work on different layers in parallel. See [Increment Mode Architecture](../../reference/architecture/increment-mode.md) for implementation details.

#### 4. Hybrid Wordlist + Mask (Mode 6)
Appends mask-generated characters to dictionary words.
- **Requirements**: 1 wordlist and mask pattern
- **Example**: `passwords.txt` + `?d?d?d` = "password123"

#### 5. Hybrid Mask + Wordlist (Mode 7)
Prepends mask-generated characters to dictionary words.
- **Requirements**: 1 wordlist and mask pattern
- **Example**: `?d?d?d` + `passwords.txt` = "123password"

#### 6. Association Attack (Mode 9)
*Currently not implemented*

### Managing Preset Jobs

#### Viewing Preset Jobs
The preset jobs list shows:
- Name and attack mode
- Wordlist and rule counts
- Priority level
- Binary version
- Action buttons (Edit/Delete)

![Preset Job Management](../../assets/images/screenshots/preset_jobs_management.png)
*Preset Job Management interface showing three configured preset jobs with their attack modes, priorities, agent limits, and resource assignments*

#### Editing Preset Jobs
1. Click the **Edit** button on any preset job
2. Modify the desired fields
3. Click **Update Preset Job**

#### Deleting Preset Jobs
- Click the **Delete** button
- Confirm the deletion
- Note: You cannot delete preset jobs that are used in workflows

## Job Workflows

### What are Job Workflows?

Job workflows are ordered sequences of preset jobs that execute one after another. They allow you to:
- Create comprehensive attack strategies
- Ensure consistent methodology
- Prioritize efficient attacks first
- Automate complex multi-stage attacks

### Creating a Job Workflow

1. Navigate to **Admin** > **Job Workflows**
2. Click **"Create Job Workflow"**

![Job Workflows](../../assets/images/screenshots/workflows_management.png)
*Job Workflows interface displaying a workflow with multiple jobs, priority indicators, and interruption capabilities*

3. Enter a workflow name (e.g., "Standard Password Audit")
4. Add preset jobs to the workflow:
   - Type in the search box to find preset jobs
   - Click on a preset job to add it as a step
   - Added jobs appear in the steps list below

<screenshot: Workflow form with autocomplete search and steps list>

5. Arrange the execution order:
   - Steps are automatically sorted by priority (highest first)
   - Within the same priority, they execute in the order added

6. Click **Create Job Workflow**

### Understanding Workflow Execution

When a workflow runs:
1. All preset jobs are queued in priority order
2. Higher priority jobs execute first
3. Jobs with the same priority run in sequence
4. Each job completes before the next begins

### Managing Workflows

#### Viewing Workflows
The workflow list displays:
- Workflow name
- Number of steps
- Creation date
- Action buttons

<screenshot: Workflow list showing multiple workflows>

#### Workflow Details
Click on a workflow name to see:
- Complete list of preset jobs in order
- Priority of each step
- Wordlists and rules for each step

<screenshot: Detailed workflow view>

#### Editing Workflows
1. Click **Edit** on any workflow
2. Add or remove preset jobs
3. Reorder steps as needed
4. Click **Update Job Workflow**

Note: When updating a workflow, all existing steps are replaced with the new configuration.

## Best Practices

### Preset Job Design

1. **Start Simple**: Begin with common, fast attacks
   - Straight attack with common passwords
   - Small, targeted wordlists with effective rules

2. **Progressive Complexity**: Order jobs from fast/likely to slow/exhaustive
   - Priority 100: Common passwords
   - Priority 80: Leaked password lists
   - Priority 60: Hybrid attacks
   - Priority 40: Targeted brute force
   - Priority 20: Exhaustive searches

3. **Naming Conventions**: Use descriptive names that indicate:
   - Attack type
   - Target pattern
   - Approximate runtime

### Workflow Strategy

1. **Standard Workflows**: Create templates for common scenarios
   - "Quick Audit" - Fast, high-probability attacks
   - "Comprehensive Audit" - Thorough multi-day approach
   - "Compliance Check" - Specific policy violations

2. **Resource Management**:
   - Group small jobs together
   - Save intensive attacks for last
   - Use chunk sizes appropriate to job complexity

3. **Monitoring**: Enable status updates for long-running jobs

## Examples

### Example 1: Quick Security Audit Workflow

Create these preset jobs:
1. **"Top 1000 Passwords"** (Priority: 100)
   - Mode: Straight
   - Wordlist: top1000.txt
   - No rules

2. **"Common with Basic Rules"** (Priority: 90)
   - Mode: Straight
   - Wordlist: common-passwords.txt
   - Rules: basic.rule

3. **"4-6 Digit PINs"** (Priority: 80)
   - Mode: Brute Force
   - Mask: `?d?d?d?d?d?d`
   - Increment Mode: enabled
   - Increment Min: 4
   - Increment Max: 6

### Example 2: Targeted Corporate Audit

1. **"Corporate Dictionary"** (Priority: 100)
   - Mode: Straight
   - Wordlist: corporate-terms.txt
   - Rules: best64.rule

2. **"Names + Years"** (Priority: 90)
   - Mode: Combination
   - Wordlist 1: employee-names.txt
   - Wordlist 2: years-2020-2024.txt

3. **"Corporate + Numbers"** (Priority: 80)
   - Mode: Hybrid (Wordlist + Mask)
   - Wordlist: corporate-terms.txt
   - Mask: ?d?d?d

## Troubleshooting

### Common Issues

1. **"Wordlist not found"**: Ensure wordlists are uploaded before creating preset jobs
2. **"Invalid mask pattern"**: Check mask syntax (?d=digit, ?l=lowercase, ?u=uppercase, ?s=special, ?a=all printable, ?b=all bytes 0x00-0xff, ?h/?H=hex, ?1-?4=custom). Note: `?1-?4` custom charsets apply to the **hashcat** engine only. John mask jobs do not receive custom charset definitions, so for John use the built-in classes (`?l ?u ?d ?s ?a ?b ?h ?H`); also note John's `?b` is 255 values (NUL excluded) versus hashcat's 256.
3. **"Priority exceeds maximum"**: Check system settings for max priority value

### Performance Tips

- Use smaller, targeted wordlists for initial attempts
- Apply rules selectively - more isn't always better
- Set appropriate chunk sizes (larger for simple attacks, smaller for complex)
- Monitor system resources when running multiple workflows

## Future Enhancements

The preset jobs and workflows system is designed to integrate with:
- Automated job distribution to agents
- Real-time progress monitoring
- Success rate analytics
- Dynamic workflow optimization

As KrakenHashes evolves, these features will provide the foundation for intelligent, adaptive password auditing strategies.