# HF Model Manager • handoff

**Milestone 1 complete for review, 2026-12-25.** Started from main 22c7d5d. Removed the test.md placeholder for review. Created AGENTS.md first, reviewed current upstream implementations and official docs, recorded findings in RESEARCH.md and proposed behavior in DESIGN.md. No application code, container build or publication this task.

**Next task only: milestone 2.** Provision and verify Go 1.26 first (/usr/bin/go here rejected go version). Initialize the module and implement Hub search, branch/ref resolution, commit-pinned listing, analysis and selection with mocked HTTP tests. Start by reading AGENTS.md, this file and DESIGN.md. Stop after updating this log for Louis. No outstanding questions blocking that work.

## Decision log

- Benchmark single versus concurrent streams under 1 GB in milestone 3 before proposing parallel ranges. Out-of-order writes complicate btrfs compression and resume. Implementation requires separate approval.
- Dashboard staged bytes, configurable day reminders, per-model and global discard and one Swap all staged confirmation limit wasted space and repeated approvals.
- Initialize library previews mount identity and capacity and requires confirmation on the same separate mount to avoid manual marker placement and accidental writes.
- Use `<model>--rev-<sanitized ref>-<short digest>` to distinguish revisions in LM Studio.
- Explain app-only deletion and no LM Studio downloads in milestone 9 because clients have read-only SMB access.
- Default to 18473 to reduce conflicts with services on 8080.

- Go, embedded UI and sleeping workers with SSE keep one process and eliminate idle polling.
- Pure Go SQLite on separate appdata retains exact plans after total SSD loss and journals cross-pool transitions.
- Plain HTTPS via Xet bridge avoids SDK caches and separate download tooling.
- Freeze one commit and explicit paths per plan to prevent mixed versions and broad filter matches.
- Use Git blob SHA-1 or payload SHA-256 by storage type to match published identities.
- Treat Hub metadata as untrusted and model cards as text to avoid remote execution or tracking.
- Explicit type-specific controls and labeled estimates keep partial selections and hardware costs visible.
- Publisher/model layout and revision siblings preserve LM Studio depth and isolate branch files.
- Paired marker, mount validation and descriptor-relative paths protect the container and foreign files.
- Sequential sibling parts, durable offsets and file-level concurrency avoid duplicate payloads and support restart.
- Skip fallocate to preserve compression behavior and budget real free space plus a margin.
- Local manifests aid inspection while the database drives checks, restore and scheduled verification.
- Stage deltas, require a client shutdown confirmation and journal renames because Samba cannot guard local swaps.
- Private token file, hashed UI/API credentials and origin checks separate browser and Hermes access.
- Optional redacted notifications and built-in timers remove dependence on external scripts.
- Unraid XML with explicit IDs, mask and timezone supports SMB ownership and GUI setup.
- Manual or v* tag publication keeps ordinary merges from shipping images.

## Validation and open hardware checks

28 research links checked successfully (GitHub source files via raw URLs). Live public filtered search, tree and HEAD redirect passed. No model payload downloaded. No required domain blocked. No executable test suite exists yet. Documentation whitespace checked with git diff --cached --check. Docker build/run capability untested, check before Docker-dependent work. Verify real SMB ownership, nested GGUF discovery, client shutdown procedure, storage margin, crash recovery and idle/active measurements on target hardware. No access to Louis's LAN here.

## Remaining sequence and acceptance checks

3. Durable downloader, marker, resume, verification and single writes.
4. Catalog and manifests.
5. Web search, analyzer, pickers, dry run, downloads and library.
6. Scheduler, diffs, ignore/pin and safe swap.
7. Catalog restore, scheduled verify, repair and notifications.
8. Settings, auth, Hermes REST and API.md.
9. Dockerfile, Unraid template, GHCR workflow and GUI/client README including private pulls.
10. Audit all host and feature requirements, full tests, CPU/RAM measurements and numbered TEST-CHECKLIST.md with exact expected results for Unraid install, Mac/Windows SMB, LM Studio, open clients, power cuts, restoration and image build.

Use mock Hub and temporary share. Cover multiple GGUF quants, partial Diffusers, branch isolation, gated errors, rate limiting, changed-only updates, ignore/pin, interrupted updates, restart and missing-share resume, open-reader swap, restore and corrupt-file detection. Add small public ungated live transfers when downloader exists (under 1 GB total).
