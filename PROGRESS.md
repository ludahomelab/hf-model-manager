# HF Model Manager • handoff

**Milestone 3 complete for review.** Based on merged main 23cb4b4. Added the Linux library guard, durable file-backed job queue, sequential resumable transfers, space checks and recoverable no-replace publication in internal/download. See DESIGN.md for the package lifecycle. No app UI, Docker deployment or automatic replacement of installed models in this milestone.

**Next task only: milestone 4.** Implement the separate SQLite catalog and per-model manifests. Implement download.Store, migrate any job snapshots, persist library pairing under /data, and coordinate catalog state with publication recovery. Keep the last installed selection separate from pending work. When adding a component, variant or quant, skip existing installed files whose destination and digest (including algorithm) match the catalog. Exclude reused files from space reservations and publication but keep them in the merged manifest. Test shared configs and preserve conflicts for unmanaged or mismatched files. No blocking questions.

## Milestone 3 checks and findings

- Go 1.26.12 on Linux amd64. The ordinary suite has 46 top-level tests (27 downloader, 19 Hub). go test ./..., go vet ./... and go build ./... passed. The full race suite and the opt-in live Xet test with race detection passed after PR review. Statement coverage was 81.8% for download and 93.3% for hub.
- PR #3 review tests use Go’s virtual clock to simulate a two-minute outage after six bytes, recover automatically by range, enforce a configurable retry deadline across restart, and expire a job without retrying early during a long 429 cooldown. The mount test simulates adding 1 TiB and verifies the session stays valid.
- Reproduced a second outage failing after the first deadline elapsed. The regression test now checks the persisted reset at byte six, a fresh retry window on the later outage and successful automatic range resume. A separate test verifies that creating an empty part and failing a checkpoint save preserve the old retry window, while a successful save preserves any active cooldown.
- Mock cases include restart with an unsynced tail and a corrupted prefix, lost and restored share, replaced marker, mount change, 200/416 and wrong or correct 206 ranges, wrong digest, Git blob SHA-1, 429, credential stripping, symlinks, path collisions, concurrent reservations, ENOSPC at sync and rename, EXDEV, pause before a regular checkpoint, transfer versus publication cancellation, foreign parts, no-overwrite conflicts and recovery after rename.
- The real mount guard rejects the ordinary temporary directory. Only package-internal test helpers substitute a temporary directory description for the mountpoint check and use the internal queue constructor for same-device fixtures. The public initializer and session opener always inspect Linux mountinfo. No environment variable, flag or template setting disables this. The Cloud process lacks mount privileges. Actual Unraid bind mounts, btrfs allocation behavior, SMB readers and physical power-loss recovery still need hardware checks.
- Development caught incompatible O_NONBLOCK and O_PATH flags during live publication and an overly broad retry rule that treated filesystem errors as network failures. Fixed both and reran the affected checks.

### Live Hub verification and transfer budget

A pinned request for [tiny-random-gpt2](https://huggingface.co/hf-internal-testing/tiny-random-gpt2/tree/71034c5d8bde858ff824298bdedc65515b97d2b9) followed an HTTPS 302 to us.aws.cdn.hf.co for the Xet-backed model.safetensors. All 453,864 published bytes independently hashed to the tree lfs.oid `8111d5afb0715dbf5a31396d31432cb56370ba23f6650a035ea0fc8a20b4e500`. Reproduce only when network access and budget permit with `go test -tags hub_live -count=1 -run TestLiveXet -v ./internal/download`.

One-off Cloud measurement for [DistilBERT](https://huggingface.co/distilbert/distilbert-base-uncased/tree/12040accade4e8a0f71eabdb258fecc2e7e948be), model.safetensors, 267,954,768 bytes. Wall time includes HTTPS resolution, reading and hashing in memory. Decimal MB/s. One run each, sequential first, through the Cloud proxy. Cache and route effects may influence results. This measures delivery throughput, not Unraid disk writes.

| Mode | Time | MB/s | Verification |
|---|---:|---:|---|
| Single stream | 25.116 s | 10.67 | Whole SHA-256 matched lfs.oid |
| Four concurrent ranges | 6.156 s | 43.53 | Four exact 206 responses, each 66,988,692 bytes and matching its single-stream quarter hash |

Total public model data was 538,178,856 bytes including both large passes and five tiny transfers (initial publication error plus four successful runs). Small metadata requests were also well within the 1 GB budget. No token required and no domain blocked.

**Approved and deferred until after milestone 10.** Parallel ranges will be opt-in and off by default. Measure single-stream speed on the Unraid node first. The 4.08× cloud speedup was a single proxy-mediated comparison. Out-of-order writes may fragment extents and reduce btrfs compression. Safe resume needs durable per-range state and ordered verification. The benchmark was separate from the app. Production still uses one stream per file.

## Decision log

- Replace three retries with a persistent per-job deadline starting at the first transient network, 5xx or 429 failure. Options.RetryWindow defaults to one hour per outage. Reset Attempts, RetryAt, RetryUntil and expired RateLimitUntil in the same save as the first advancing offset so a later interruption gets a fresh budget. Jittered exponential waits cap at two minutes unless the server specifies a longer delay. Only 429 cooldowns apply to other jobs.
- Compare mount ID, device, source, filesystem, root and inode. Exclude capacity and availability so pool expansion preserves the session.
- Plan catalog-based reuse in milestone 4 so adding picks to an existing model leaves shared files untouched.

- Use a Store interface with atomic JSON snapshots now so restart recovery is testable before the milestone 4 SQLite schema exists.
- Use x/sys for descriptor-relative Linux operations, mount identities and no-replace rename. Use x/text for Unicode case and normalization collision checks.
- Pin each session and latch identity loss so a replacement mount cannot receive writes from an interrupted job.
- Persist ownership by inode and birth time. Refuse unrecognized parts rather than deleting other files.
- Reserve remaining durable bytes under the queue lock to avoid double-booking disk space. Keep ENOSPC separate from HTTP retry policy.
- Persist publication intent before renames, then recover forward by identity and digest because several filesystem renames cannot form a single transaction.

- Standard library HTTP and httptest keep Hub discovery independent of a downloader and external dependencies.
- Accept cursors only on the same origin and endpoint, then reconstruct the query to preserve the pinned commit and filters.
- Return typed HTTP errors with retry headers so the durable queue can schedule retries without sleeping inside discovery.
- Reject invalid tree hashes. Keep incomplete shard sets and invalid indexes visible with UnavailableReason and reject those choices in Select so unrelated models remain selectable.
- For Transformers, MLX, GPTQ and AWQ, always include same-directory loading assets (configuration, tokenizer, processor and generation JSON, tokenizer.model, *.tiktoken, vocab.*, merges.txt, *.jinja, chat_template.json, params.json and *.py) and each selected weight index. Keep media, archives and imatrix companions optional at any size. Include other companions through 64 MiB and list larger files as unticked OptionalExtras with sizes. Skip parsing config.json above the 8 MiB metadata limit while keeping it in the selection. Identify media by filename extension and MIME mapping without fetching contents. Pass chosen extras as explicit paths to Select. Exclude other weights and weight indexes. Display Python sources as ordinary files and never execute them.
- Follow up to four same-origin model API redirects while preserving the operation, revision and pagination query. Store Selection.Revision.Repo in the catalog so renamed models use the current Hub ID.
- Share TrustedDeliveryURL with the milestone 3 downloader so metadata and payloads use the same HTTPS LFS/Xet host rules. Strip bearer credentials and referrers on delivery redirects and retain the 8 MiB metadata cap.
- Prefer matching safetensors exports within Diffusers variants to avoid selecting duplicate weights.

- Defer approved parallel ranges until after milestone 10 so Louis can benchmark the deployed app first. Keep the feature disabled by default.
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

Limits for later work: estimates exclude KV cache and runtime costs. Unknown parameter counts remain unset (zero) when the Hub omits totals. Automatic choices use recognized filenames and component conventions. Review raw file picks for nonstandard layouts. Downloader and retry work followed in milestone 3. UI pending.

Milestone 1 checked 28 research links successfully (GitHub source files via raw URLs). Live public filtered search, tree and HEAD redirect passed. No model payload downloaded. No required domain blocked. There was no test suite in milestone 1. Documentation whitespace checked with git diff --cached --check. Docker build/run capability untested, check before Docker-dependent work. Verify real SMB ownership, nested GGUF discovery, client shutdown procedure, storage margin, crash recovery and idle/active measurements on target hardware. No access to Louis's LAN here.

## Remaining sequence and acceptance checks

4. Catalog, manifests and matching-digest reuse for additions.
5. Web search, analyzer, pickers, dry run, downloads and library.
6. Scheduler, diffs, ignore/pin and safe swap.
7. Catalog restore, scheduled verify, repair and notifications.
8. Settings, auth, Hermes REST and API.md.
9. Dockerfile, Unraid template, GHCR workflow and GUI/client README including private pulls.
10. Audit all host and feature requirements, full tests, CPU/RAM measurements and numbered TEST-CHECKLIST.md with exact expected results for Unraid install, Mac/Windows SMB, LM Studio, open clients, power cuts, restoration and image build.

Use mock Hub and temporary share. Cover multiple GGUF quants, partial Diffusers, branch isolation, gated errors, rate limiting, changed-only updates, ignore/pin, interrupted updates, restart and missing-share resume, open-reader swap, restore and corrupt-file detection. Keep public ungated live transfers under 1 GB total.
