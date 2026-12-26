# HF Model Manager • handoff

**Milestone 2 complete for review.** Started from merged milestone 1 (eea6a2c). Recorded the six approved design revisions before code. Initialized the Go module and added internal/hub using the standard library. Search supports all, GGUF, MLX and safetensors. Refs, commit resolution, recursive trees, configs and shard indexes feed exact path selections for GGUF, Transformers, MLX, LoRA, GPTQ, AWQ and Diffusers. Selections carry the revision, digests and deduplicated byte total.

**Next task only: milestone 3.** Implement the durable downloader, confirmed library initialization, mount checks, resumable sibling files, hash verification and publication. Use the installed Go 1.26 toolchain. Test against a mock Hub and disposable share, including restart and storage disappearance. Measure stream throughput as described in DESIGN.md, staying below 1 GB total. Do not build parallel ranged downloads without Louis’s approval. No blocking questions.

## Decision log

- Standard library HTTP and httptest keep Hub discovery independent of a downloader and external dependencies.
- Accept cursors only on the same origin and endpoint, then reconstruct the query to preserve the pinned commit and filters.
- Return typed HTTP errors with retry headers so the durable queue can schedule retries without sleeping inside discovery.
- Reject invalid tree hashes. Keep incomplete shard sets and invalid indexes visible with UnavailableReason and reject those choices in Select so unrelated models remain selectable.
- For Transformers, MLX, GPTQ and AWQ, always include same-directory loading assets (configuration, tokenizer, processor and generation JSON, tokenizer.model, *.tiktoken, vocab.*, merges.txt, *.jinja, chat_template.json, params.json and *.py) and each selected weight index. Keep media, archives and imatrix companions optional at any size. Include other companions through 64 MiB and list larger files as unticked OptionalExtras with sizes. Skip parsing config.json above the 8 MiB metadata limit while keeping it in the selection. Identify media by filename extension and MIME mapping without fetching contents. Pass chosen extras as explicit paths to Select. Exclude other weights and weight indexes. Display Python sources as ordinary files and never execute them.
- Follow up to four same-origin model API redirects while preserving the operation, revision and pagination query. Store Selection.Revision.Repo in the catalog so renamed models use the current Hub ID.
- Share TrustedDeliveryURL with the milestone 3 downloader so metadata and payloads use the same HTTPS LFS/Xet host rules. Strip bearer credentials and referrers on delivery redirects and retain the 8 MiB metadata cap.
- Prefer matching safetensors exports within Diffusers variants to avoid selecting duplicate weights.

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

Milestone 2 verified /home/agent/.local/bin/go 1.26.12 on linux/amd64. go test ./..., go vet ./..., go build ./... and go test -cover ./... passed (19 top-level tests, 93.3% statement coverage). PR #2 review fixes verified with mocked mixed Q4/Q8 sets, malformed and incomplete indexes, independent Diffusers variants, directory-specific companion files and allowed, oversized and rejected delivery redirects. Additional mocked tests cover an automatically selected 11 MiB tokenizer.json, optional 450 MiB demo.mp4 and 30 MiB imatrix.dat, 100 MiB loading assets, small media and the inclusive 64 MiB size boundary, explicit opt-in, repository renames across paginated trees, redirect loops, changed revisions and foreign origins. Used a local Go build cache. Mock HTTP covers filters, refs, pinning, redirects, pagination, exact picks, shard errors, 401/403 gates and 429 hints. Live checks were limited to public API shapes and config redirect headers. No model payload fetched or blocked domain encountered.

Limits for later work: estimates exclude KV cache and runtime costs. Unknown parameter counts remain unset (zero) when the Hub omits totals. Automatic choices use recognized filenames and component conventions. Review raw file picks for nonstandard layouts. No downloader, UI or automatic retries yet.

Milestone 1 checked 28 research links checked successfully (GitHub source files via raw URLs). Live public filtered search, tree and HEAD redirect passed. No model payload downloaded. No required domain blocked. There was no test suite in milestone 1. Documentation whitespace checked with git diff --cached --check. Docker build/run capability untested, check before Docker-dependent work. Verify real SMB ownership, nested GGUF discovery, client shutdown procedure, storage margin, crash recovery and idle/active measurements on target hardware. No access to Louis's LAN here.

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
