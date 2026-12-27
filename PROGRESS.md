# HF Model Manager • handoff

**Milestone 6 ready for review.** Based on merged main 7a64503. Updates now has scheduled and manual checks, branch policies, exact selection diffs, changed-only staging, a staged byte total, reminders and confirmed swaps with recovery. The top bar offers Auto, Light and Dark on every page. The unprotected interface still defaults to port 18473. Keep it on a trusted network.

**Next task only is milestone 7.** Add restore from the catalog to the UI, scheduled verification, targeted repair and notifications. Keep repairs behind the same client shutdown confirmation. General settings, authentication, token entry and the Hermes API remain milestone 8. No blocking questions.

## Milestone 6 checks and findings

- Go 1.26.12 from ~/.local/bin on Linux amd64. Passed `go test ./...`, `go test -race ./...`, `go vet ./...`, `go build ./...`, a CGO-disabled binary build, module verification, JavaScript syntax checks and whitespace checks. 90 top-level tests. Combined statement coverage across repository packages was 82.8%. Ran the command on loopback with disposable paths. Checked the unprotected banner, CSP, Host rules and safe refusal of ordinary directories without writes.
- A virtual clock covered two weeks of downtime, one catch-up, model spacing, disabled checks, persisted 429 cooldowns and a successful response with zero budget remaining. Mock Hub requests were restricted to API paths during checks. Linux inotify saw zero opens or reads on the watched library root, owner and model directories. Both the manual check and its results worked while the temporary share was moved away. An earlier version of the test renamed the marker itself, which correctly invalidated the session by changing its ctime. Kept the guard intact and moved the containing directory for the test.
- Covered per-ref tracking, commit and tag skips, pinning, ignore followed by a different SHA, re-split GGUF groups, ambiguous picks, new shards, indexes, explicit extras and Diffusers variants. Checked shared bytes stayed untouched, a revision-only swap fetched no payload and a new component subdirectory stayed invisible until confirmation.
- Reopened the SQLite catalog after simulated interruptions immediately before and after each of seven rename operations. All 28 forward and rollback cases passed. Also tested a second interruption during rollback, transaction failure, interrupted cleanup, a foreign destination, discard, bulk success and a middle EXDEV failure. An open Linux reader could still read the old content. A controlled free-space reading triggered the delayed-space warning without giving other jobs credit for removed bytes.
- Chromium and Playwright exercised setup through download, scheduling, checks, staging, bulk approval and an injected failure at catalog commit. Reloaded the red recovery view, confirmed shutdown again and finished the swap. The HTTP test rejected unchecked, stale and reused approvals. Auto followed OS changes, manual selection survived reload and blocked storage still allowed theme changes. No browser errors or external requests and zero requests in a 2.4-second idle observation.
- Both palettes have a WCAG AA regression test for text and status badges. The lowest rendered text ratios measured in Chromium were 5.49 to 1 in Light and 5.43 to 1 in Dark. See [the desktop and mobile screenshots](docs/review/milestone-6) for local fixture data. Sparse fixtures may display logical sizes larger than allocated bytes.
- All Hub traffic used mocks. No public model transfers, blocked domains or unresolved test failures. Real Samba handles, large btrfs swaps, physical power loss and client behavior remain Unraid hardware checks. A rollback can leave empty newly created directories. No automatic deletion of unfamiliar directories or files.

## Milestone 5 checks and findings

- Go 1.26.12 from ~/.local/bin on Linux amd64. Passed `go test ./...`, `go test -race ./...`, `go vet ./...`, `go build ./...`, CGO-disabled binary build, `go mod verify`, JavaScript syntax checks and whitespace checks. 72 top-level tests across download, hub and web. Combined Go statement coverage across the repository packages was 83.5% using the module path as the coverage filter.
- PR #5 follow-up passed with fresh ordinary and race runs. A hostile Host with a matching Origin, a valid CSRF token and a forwarded localhost header received the same plain 403 on the shell, assets, JSON, POST, SSE, OPTIONS and unknown paths. Verified IPv4, bracketed IPv6, localhost and configured names. Malformed IPs and ports, bare IPv6, bracketed IPv4 and IPv6 zones were rejected. Invalid configuration failed closed. Also exercised the flag and Host handling with the running command on disposable paths.
- Reproduced the bridge regression before the fix. The unassigned LAN Host `192.168.50.20:18473` returned 403. After the fix, a non-root Docker test container at `172.17.0.2` served the shell and assets with that Host through a published loopback port. SSE and POST reached the expected storage error on the empty fixture. A hostile hostname with matching Origin still received 403, including on POST with a valid CSRF token. The first disposable image inherited an owner-only executable from umask 0077. Setting the test binary to 0555 fixed startup. No external domains needed. The actual Unraid WebUI remains a hardware check.
- Chromium checked the active tab from Search and from Library → Add files through Review download and Edit selection. The earlier review capture showed the Library path. Refreshed both paths, the desktop and mobile picker and a failed download. Checked that the missing-part and access-denied messages give next steps and that technical details open on demand. The final browser pass had no errors, external requests or idle traffic over 2.4 seconds. The follow-up used only local fixtures. No blocked domains or outstanding test failures.
- Tested missing counts, inconsistent shard totals and diagnostics for range and hash failures. Verified that an access failure and its technical detail survive a queue restart in SQLite and clear on successful resume.
- The handler integration tests in internal/download/web_test.go use a loopback TLS Hub, the real server, SQLite, a temporary library and real download workers. Only a test constructor simulates mount identity. Covered search pagination and filters, 403/429, branches, unavailable choices, literal card text, a read-only plan, insufficient space, one-use approval, verified publication, pinned additions and a changed reuse set. Tested confirmation mismatch, marker replacement, adoption with skipped entries, SSE completion, live controls, CSRF, CSP and review expiry.
- Ran `go run ./cmd/hf-model-manager` with an explicit loopback bind and port and disposable paths. Confirmed the banner, CSP, assets and storage retry response. Ordinary directories were rejected and both remained empty.
- Chromium 156 and Playwright exercised the rendered interface with a local fixture, including setup, adoption, filtered search, blocked markup, selected totals, component variants, dry run and a throttled 32 MiB transfer with pause and range resume. No external browser requests or browser errors in the final pass. Zero requests in a 2.4-second observation after completion. The initial browser check used a string evaluation that CSP blocked. Switched the check to a text locator and retained the policy. Screenshots in docs/review/milestone-5 show mock models on desktop and mobile. Sparse model fixtures can have logical sizes greater than allocated space.
- Checked the public Hub with read-only metadata requests for HuggingFaceTB/SmolLM2-135M-Instruct. Search returned 50 results, refs one branch, analysis 25 files and two choices, and the card 6,772 bytes. No public model payload transferred or required domain blocked. Unraid mounts, real SMB clients, power loss and hardware idle/active measurements remain to be verified.

## Milestone 4 checks and findings

- Go 1.26.12 on Linux amd64. Passed `go test ./...`, `go test -race ./...`, `go vet ./...`, `go build ./...`, tests and build with CGO_ENABLED=0, `go mod verify` and whitespace checks. 42 top-level downloader/catalog tests and 19 Hub tests. Statement coverage was 82.4% for download and 93.3% for hub.
- Ran the existing queue suite against real SQLite in temporary directories. Checked WAL, FULL, foreign keys, the single writer and queue, stored pairing after restart, refusal of wrong markers and devices, future schema rejection and rollback of a malformed JSON import. Tested legacy completed installs sharing a folder with a paused job. Part indexes survived migration and the job resumed offline.
- Simulated a failed final SQLite statement after file and manifest publication. Model and file rows rolled back together and reopening completed the durable intent without HTTP. Verified merged Transformers, Diffusers and GGUF selections, retained extras and policy, zero duplicate transfers, space accounting, pending work isolation, missing files and conflicts with foreign files, changed digests, same-size corruption and foreign manifests.
- Removed access to the original pool and restored a non-main selection from SQLite onto empty replacement storage. Rebuilt an empty catalog from surviving manifests with and without hashing. Verified that missing or wrong-size files, digest failures, wrong library IDs, invalid manifests, path tampering and symlinks skip only the affected model. The good model remains available for restore. Injected SQLite failure still rolls back pairing and installed rows. Restored a standalone online backup while the source WAL held commits, verified later commits were excluded and passed SQLite integrity_check.
- PR #4 review tests used Linux inotify to confirm that two 5 GiB sparse GGUF files received no open or read events during a size-only rebuild, preflight, enqueue and publication of another pick. Removing one put its full size back in the plan. The existing same-size tampering test still rejects a mismatched shared file.
- Backup tests checked the v1 to v2 upgrade, default retention of seven, a persisted setting of two, canceled backup behavior and creation order. Edited snapshots, replacements, symlinks, hard links, matching untracked names and pre-upgrade backups survived cleanup.
- During development the first sidecar check passed a creation mode to an O_PATH open, causing Linux EINVAL. Fixed the mode and reran the suite. Tests use private constructors for temporary same-device fixtures. Production still requires independent mounts. Mock HTTP only, no public model transfers or blocked domains. No main package or Docker work this milestone. Real Unraid pool replacement, power cuts, SMB and performance checks remain on the hardware checklist.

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

- Keep the schedule off by default to avoid unsolicited Hub requests. Use a sleeping timer, calendar days in server time and one catch-up after startup. Persist the cooldown and next folder so rate limits do not repeatedly restart the batch.
- Use SQLite schema v3 for the schedule and candidate plans, separate from installed manifests. Compare pinned API trees using saved choices and exact picks. Defer index content checks to staging to keep checks independent of the share and Hub payloads.
- Reuse the durable queue for changed files. Keep verified parts hidden and protect staged jobs from ordinary cancel, resume and publication. Use the model root for a new subdirectory’s part so staging makes no visible directory. Sync both parents when moving it at swap time.
- Require one fresh confirmation for the reviewed set. Journal both directions in the job snapshot. Keep originals until the catalog commits, then retry only owned cleanup. Stop a bulk swap on failure. Use measured free space even after unlink because SMB clients can retain old inodes.
- Use a seven-day in-app reminder by default. Persist the staging time and use a browser deadline so reminders need no polling. Keep the theme local to each browser and apply it with an external blocking script before first paint to preserve CSP.

- Check Host before dispatch on every route. Allow any well-formed IPv4 literal or bracketed IPv6 literal without a zone. IP literals bypass DNS and the Unraid LAN address can be absent from Docker bridge interfaces, so no interface lookup is needed. Restrict names to localhost and exact entries in `-allowed-hosts` even with a matching Origin. Never resolve request names or trust forwarding headers.
- Carry the picker’s Search or Library tab through review. Keep structured missing-part counts and job cause codes separate from the diagnostic text so the UI can show a plain next step without parsing error strings. Existing job snapshots without a code still get guidance based on state.
- Use Go's embedded filesystem and small browser modules for a single self-contained deployment. Serve cards as text, deny external resources with CSP and reject cross-origin browser writes. These safeguards do not authenticate users.
- Hold immutable review tickets in bounded memory so preflight writes nothing. A ticket expires after 30 minutes, is consumed once and cannot authorize different destinations or newly missing files. Persist the approved job through the existing Store.
- Recheck the exact mount and marker snapshot on confirmation. An unpaired marker requires explicit adoption. Add files analyzes the catalog SHA directly so an upstream branch advance cannot change a local addition.
- Stream queue invalidations only to active download views. The server coalesces updates and stops on the final snapshot. Idle pages have no background polling.

- Use modernc.org/sqlite with one connection, a private appdata directory lock, WAL, FULL synchronous commits and foreign keys. Versioned migrations run in a transaction. SQLite online backup includes committed WAL contents in a standalone database.
- Schema v2 persists backup retention with a default of seven. Apply changes on the next successful backup. Use the catalog creation sequence and verify file identity, modification time and size before cleanup. Never select deletion candidates by filename pattern or assume ownership of pre-upgrade backups.
- Retire the JSON writer. Import snapshots once from /data and /data/jobs by default, with an explicit relative directory option because the old backend had no mandatory path. Keep originals inert. Preserve older selections as exact explicit paths because choice IDs were absent. Verify and group completed jobs before publishing their manifest.
- Keep installed rows separate from job snapshots. Publish the synced manifest last and retain the publishing intent through the SQLite completion transaction. Replay closes the gap between two independent filesystems.
- Merge additions only at the installed commit to keep restore reproducible. Hash previously installed files only when requested by the new pick. Persist the distinction through publication and recovery. Check other retained files by identity and size so adding a quant avoids reading unrelated weights. Scheduled verification in milestone 7 handles same-size corruption in those files. Preserve all earlier picks and exclude reused files from downloads and space reservations.
- Confirm replacement storage explicitly and isolate previous jobs under their old library ID. Rebuild into an empty catalog with mandatory size checks and optional full hashes. Report damaged models individually to preserve valid installs. Storage identity and database failures remain fatal. Manifest recovery restores installed picks alone. Use an independent copy of a closed online backup for job history and custom branch policies.

- Replace three retries with a persistent per-job deadline starting at the first transient network, 5xx or 429 failure. Options.RetryWindow defaults to one hour per outage. Reset Attempts, RetryAt, RetryUntil and expired RateLimitUntil in the same save as the first advancing offset so a later interruption gets a fresh budget. Jittered exponential waits cap at two minutes unless the server specifies a longer delay. Only 429 cooldowns apply to other jobs.
- Compare mount ID, device, source, filesystem, root and inode. Exclude capacity and availability so pool expansion preserves the session.

- Milestone 3 used a Store interface with atomic JSON snapshots to test restart recovery before the SQLite schema existed.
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

7. Restore UI using the catalog APIs, scheduled verify, repair and notifications.
8. Settings, auth, Hermes REST and API.md.
9. Dockerfile, Unraid template, GHCR workflow and GUI/client README including private pulls.
10. Audit all host and feature requirements, full tests, CPU/RAM measurements and numbered TEST-CHECKLIST.md with exact expected results for Unraid install, Mac/Windows SMB, LM Studio, open clients, power cuts, restoration and image build.

Use mock Hub and temporary share. Cover multiple GGUF quants, partial Diffusers, branch isolation, gated errors, rate limiting, changed-only updates, ignore/pin, interrupted updates, restart and missing-share resume, open-reader swap, restore and corrupt-file detection. Keep public ungated live transfers under 1 GB total.
