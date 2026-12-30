# Unraid 7 acceptance checklist

Run this on disposable shares in a maintenance window. Use one manager, a private test network and a browser with HTTPS for credentials. Keep real libraries disconnected. Back up the template and private appdata separately. Never remove a pool, reformat a disk, cut power or change permissions on a production share to provoke a failure.

Record the image digest, Unraid version, server time zone, client versions, test commit IDs, file sizes and pass or fail for each step. Keep the record private. Do not capture secrets, signed URLs, personal paths or account information in evidence.

## Publish and install

1. **Publish a release.** In GitHub open **Releases → Draft a new release → Choose a tag**. Select an existing version tag at the reviewed commit or enter `v0.1.0`, choose **Create new tag** and target **main**. Verify the commit includes the release workflow. Enter the title and notes, leave **This is a pre-release** unchecked for a stable build and click **Publish release**. Open **Actions → Publish container** and check the package tags.

   **Expected** — Exactly one `release` run builds Linux amd64 from the tagged commit. The version with and without `v`, `sha-<first seven commit characters>` and `latest` share one image digest. For a release marked as a pre-release, expect the same single run and both version tags and the commit tag, with `latest` unchanged or absent. A tag push alone starts no run. The [manual fallback](README.md#publishing-the-image) produces only manual and commit tags.

2. **Allow anonymous pulls.** For a first publication, review the package contents and confirm that permanent public visibility is intended. Open **Packages → hf-model-manager → Package settings → Danger Zone → Change visibility → Public** and confirm. Check the package in a signed-out browser.

   **Expected** — The visibility badge says Public and the selected tag is visible without signing in. The installation below pulls without a registry password.

3. **Separate the pools.** In **Main** check the local SSD btrfs RAID 0 pool and a second, physically independent pool. Under **Settings → Global Share Settings** enable **Permit exclusive shares**. Create a disposable `models` share on the SSD pool with secondary storage None, NFS off and SMB Private. Grant test users Read-only. Keep the manager’s private appdata directory on the other pool with no mover destination on the SSD pool.

   **Expected** — **Shares → models** shows Exclusive access Yes. The primary pools and devices differ. Each host directory exists and the container user can write there. Clients cannot browse appdata. The models share is initially empty.

4. **Install the template.** Download the raw [XML](unraid/my-hf-model-manager.xml). In **Main → Boot Device → Flash** browse to `config/plugins/dockerMan/templates-user` and upload `my-hf-model-manager.xml`. Enable Docker. Choose **Docker → Add Container → Template → User templates → hf-model-manager**. Check the exact image tag, bridge port 18473, TZ, PUID, PGID and UMASK. Map the exclusive share to `/models` and the private directory to `/data`, both read/write. Use the direct appdata pool path if the user-share layer masks the device. Apply and choose **WebUI**.

   **Expected** — One container starts without privileged mode. The LAN IP link opens the setup page. The unprotected banner is visible. A same-device or missing bind produces a storage warning and no library marker. Correct the mapping before proceeding.

5. **Initialize.** Inspect the path, device, mount identity and capacity. Reload once without confirming, check the still-empty share, then select **Initialize library** and confirm the verified mount.

   **Expected** — No marker before consent. Afterwards exactly one `.hfmm-root` exists, the catalog is on the other pool and the empty Library survives a container restart without asking to initialize again.

6. **Secure the UI.** In **Settings → Password and token** save a unique password of at least 12 characters. Sign out, try an incorrect password once, then sign in correctly. Check Auto, Light and Dark and reload.

   **Expected** — The unprotected banner clears. A signed-out browser needs the password, the wrong password is rejected and the correct password restores access. The theme survives reload and Auto follows the operating system.

## Real Hub and client access

7. **Public download without a token.** Open `hf-internal-testing/tiny-random-gpt2`. Enter revision `71034c5d8bde858ff824298bdedc65515b97d2b9` and use the raw files view to select only `model.safetensors`. Review without starting, then start the download.

   **Expected** — Review lists one new file, 453,864 bytes, zero reuse, current free space and the configured margin. No model appears until publication. Downloads ends at Complete. The installed file’s SHA-256 is `8111d5afb0715dbf5a31396d31432cb56370ba23f6650a035ea0fc8a20b4e500`. Library records the full commit, revision folder and manifest. This one-file test checks integrity. It lacks the companion files for inference.

8. **Test token and gated access.** Before saving credentials, open a gated repository that requires approval even to access a protected file. Attempt that file. Obtain the required access in the Hub browser. In Settings enter a read token, choose **Test token**, check the account and role, then **Save token**. Reload and download a small protected file at the same revision.

   **Expected** — The anonymous attempt gives access guidance and publishes no protected file. Testing shows the expected account and role. The saved value is absent after reload. With approved access the file reaches Complete and matches the selected commit. A pending grant leaves the file unavailable.

9. **Several GGUF quants.** Choose a compatible, small GGUF repository with two complete quants and enough space to load one. Select both, inspect the estimates and record the filenames. Start the download. From Library use **Add files** to review another choice.

   **Expected** — The two groups have separate hints and labelled memory estimates. Every required shard appears once and optional extras start clear. Both quants share one owner/model folder. Add files uses the installed commit and does not charge again for identical companions.

10. **macOS read-only access.** In Finder choose **Go → Connect to Server** and enter `smb://<server>/models`. As the read-only client copy one installed GGUF to local temporary storage. Try creating an empty test folder on the share.

    **Expected** — The copy has the installed size and digest. Creation is unavailable or denied and the server folder is unchanged.

11. **Windows read-only access.** In Explorer open `\\<server>\models` using the restricted account. Copy the same GGUF locally, compare SHA-256 and try creating a temporary text file on the share.

    **Expected** — The digest matches the catalog. The write is unavailable or denied and no server file appears.

12. **Linux read-only access.** Open `smb://<server>/models` in the file manager with that account. For a runtime needing a local path mount the share with CIFS read-only. Read and hash the same file and try to create a test folder.

    **Expected** — Reads succeed with the same digest. The write fails and creates no directory. All three clients see the same server filenames. Remove only the disposable local copies.

13. **LM Studio.** Point its model directory at the mounted SMB share, refresh discovery, choose a supported GGUF and load it. Generate a short reply, unload it and disable automatic reloads. Check the download destination.

    **Expected** — The model appears under its owner and model name and loads from the share. Generation works without a second model download. LM Studio cannot download into this share. Record any discovery failure separately from direct file opening.

14. **Partial Diffusers install.** Choose a repository with several components and variants. Pick one component and one available variant. Compare the preview with the repository tree, then download. Review adding another component.

    **Expected** — Only the selected weights, required dependencies and selected extras arrive. The shared `model_index.json` appears once and is reused on addition. Other components and variants are absent. A subset need not run as a complete pipeline.

15. **Branch isolation.** Install a small file from main and a different branch of the same repository. Use a test repository with known different branch heads. Also inspect the fixed SHA from step 7 in Updates.

    **Expected** — Main uses `owner/model`. The other branch uses `owner/model--rev-<sanitized-ref>-<short-digest>` and records its own SHA. Each branch tracks its own ref. The fixed commit is skipped during checks.

## Automation and service interruptions

Use a test repository you control for steps 16–21. Install a branch at commit A with a known small, loadable selection. Prepare later commits that change one selected weight, add and remove a selected shard, keep a companion unchanged and modify a file outside the selection. Record the before and after hashes and sizes. Use files with known, distinct contents.

16. **LAN notifications.** Subscribe to a private test topic on a LAN ntfy server. Under **Settings → Notifications → Configure and test** enter `http://<private-IP>:<port>` and the topic. Use no token for this isolated test. Save and click **Send test** once.

    **Expected** — The UI warns about cleartext LAN traffic. One test arrives with no credentials in it. A public HTTP hostname is rejected. Reopen settings and confirm that saved secret fields are blank.

17. **Scheduled update check.** Enable daily checks a few minutes ahead, using the displayed server clock. Publish commit B. Wait until after the chosen time and reopen Updates. Click **Check now** twice. For another run stop the container across the scheduled time, then start it again.

    **Expected** — Last checked advances, the next run is in the future and B triggers one notification. Rechecking the same SHA sends no duplicate. A missed run executes once shortly after restart. The installed files still match A.

18. **Ignore and pin.** Ignore B and check again. Publish C and check, then choose **Pin installed commit**, check again and select **Track** for the original branch.

    **Expected** — B stays ignored. C is offered once. Pin retains A and prevents further checks on that model. Resuming tracking and checking again offers C. The revision folder stays on its own ref.

19. **Stage without publication.** Inspect C’s diff, choose **Stage update** and compare visible files to A over SMB. Try **Delete model**. Discard the staged work, then stage it again.

    **Expected** — Download and peak extra bytes equal the sum of changed and new selected file sizes. Net change subtracts old replaced and removed sizes. Excluded changes are separately listed. Only hidden staged payloads appear. Clients still see A. Deletion directs you to resolve staging first. Discard preserves A, clears staged bytes and removes only those hidden parts.

20. **Swap with an open SMB reader.** Unload the model everywhere, stop all runtimes and disable auto-reload. On an isolated test client keep only a passive, read-only handle to the old weight. For example run the following on a client with Python 3.11 or newer. Enter the SMB file path. Wait at the prompt. In Updates review **Swap staged**, check the list, confirm all runtimes are unloaded and complete the swap. Check free space and the new file through a second open. Then press Enter on the test client.

    ```python
    import hashlib
    with open(input("Mounted weight path? "), "rb") as old:
        input("Press Enter after the test swap completes. ")
        print(hashlib.file_digest(old, "sha256").hexdigest())
    ```

    **Expected** — With Python 3.11 or newer and an SMB server retaining the open handle, the old handle returns A’s hash and a new open returns C’s. The manifest and catalog record C. While blocks remain held, the UI uses measured free space and warns about delayed reclamation. After closing the reader refresh Library and compare with the pool. Snapshots, compression and allocation rounding can affect the change. Record a denied rename or invalidated handle as a client compatibility finding. Keep clients closed until maintenance is resolved.

21. **Interrupted swap.** Stage another change with many selected files on this disposable instance. Confirm shutdown and start the swap. While renames are in progress restart the test container. A normal restart may let it finish. If necessary use an isolated test container with a forced stop during the rename phase, then start it again. Do not interrupt the host.

    **Expected** — A captured partial swap is flagged in red after restart. Additions and deletion are blocked. Choose **Resume swap** or **Roll back**, confirm shutdown again and verify every file and the manifest against the chosen complete revision. Finish cleanup if offered. Only then does the alert clear. A completed swap before the stop is an inconclusive interruption test. Repeat with a larger set.

22. **Controlled array stop mid-download.** Schedule downtime for all services using the array. Start one large, resumable file. Wait for at least 128 MiB transferred and record its SHA, loaded bytes and free space. Pause, resume, then use **Main → Stop** during transfer. Start the array, confirm both pools and start the container. Resume the job if paused. Keep power connected.

    **Expected** — Pause stops progress after syncing. No visible partial model appears. The restarted job uses the same revision and a verified checkpoint, discarding any unsynced tail. It reaches Complete once with the expected hash and no orphan part. A missing or changed share prevents writes. This tests a controlled restart. Sudden power loss remains unverified.

23. **Scheduled verification and repair.** In Recovery confirm verification starts disabled. On a disposable multi-file installation only, stop the manager and use local administrative access to truncate one test file and remove another listed file. Restart. Set a low read limit and schedule verification a few minutes ahead. Observe it, pause and resume. Open the failed model, review repair, stage, confirm shutdown and **Swap repair**. Verify again.

    **Expected** — The scheduled run starts at the displayed server time. Progress pauses. Size changed and missing are reported separately. Healthy models pass. One failure notification arrives for the occurrence. Only the two affected files are staged at the installed SHA. After the swap all digests pass.

24. **Remote API.** Create a Read key in Settings. On a different trusted machine use the [API setup](API.md#curl-setup) with the server address. Run `hfmm_curl "$HFMM_BASE/models"` and `hfmm_curl "$HFMM_BASE/jobs"`. Try a POST to `/downloads` with `{}`. Repeat the documented delete preview with a Manage key with only Allow swaps enabled. Revoke the test keys.

    **Expected** — Read returns 200 JSON with matching folders and jobs. The two unauthorized POSTs return 403 and change nothing. Keys are shown only on creation and last use advances. After revocation each key returns 401.

25. **Delete model.** Keep at least two other healthy models for recovery. Stop the manager, put `notes.txt` in one disposable model folder through local administrative access, then restart. Review deletion from model details and cancel. Open it again from Library. Check the installed commit, every remaining managed path, the manifest, summed sizes and retained file. Unload on all clients, tick the box and confirm.

    **Expected** — Cancel changes nothing. Confirm stays disabled until checked. After deletion only `notes.txt` remains there and is reported. Other models and the library marker are unchanged. The deleted model is absent from Library and restore plans. A second test without extras removes the empty model folder. Free space matches the pool reading. If interrupted, the red warning persists across restart until a freshly confirmed **Resume deletion** completes.

26. **Password recovery.** Isolate the WebUI. In the Unraid Docker template set `RESET_PASSWORD=1` and Apply. Save a new password. Restart once with the variable still set. Clear the variable and Apply again.

    **Expected** — The first restart opens the UI with reset instructions. The second restart still requires the new password and warns to clear the variable. Clearing it removes the warning and rearms recovery. The previous password fails.

## Independent recovery and performance

27. **Restore after simulated pool loss.** Record all models, exact choices, paths, SHA and digests, then stop the container and back up appdata. Keep the original share untouched. Change only `/models` to a spare empty exclusive share on a different device from appdata. Start, check capacity and identity and confirm **Initialize replacement library**. Preview restore. Deselect one model, queue the rest, then restore the remaining model.

    **Expected** — A new marker ID is generated. Available models start checked. The total adjusts against actual free space. Each selected model restores at its recorded commit with the same picks and digests, even when the branch moved. The unchecked model remains pending until selected. An unavailable commit is identified and never silently replaced with a newer revision.

28. **Rebuild after simulated appdata loss.** Stop the manager and preserve both directories from step 27. Keep the replacement share mounted. Point `/data` at a fresh empty private directory on the independent appdata pool. Restrict network access before starting. Compare the ID in **Adopt existing library** with that share’s marker. Confirm adoption with hashing. Repeat on a disposable copy with one listed file missing to exercise **Repair / adopt**.

    **Expected** — The existing marker stays unchanged. Valid models reappear with recorded revisions, picks and sizes. The broken model alone is skipped with a reason. After reviewing and approving repair, only the missing file downloads and the repaired model joins the catalog. A fresh catalog does not recover passwords, API keys, tokens or schedules from model manifests. Set access controls again before reopening the network.

29. **Five-minute idle baseline.** Disable optional schedules, finish all work and allow a minute to settle. Record image, library size, active workers and host conditions. Sample container CPU and memory once per second for 300 seconds with no UI, then another 300 seconds with Library open and the browser Network panel cleared. Record steady and peak RAM, mean and peak CPU, and cgroup anonymous versus file memory where available.

    **Expected** — Two independent 300-second records. The idle page makes zero further requests and holds no progress stream. No recurring job or health check runs. Investigate sustained CPU activity before accepting the result.

30. **Single-stream benchmark.** On the actual Unraid connection choose one fresh large public weight at a fixed SHA, with no competing jobs, model loads or verification. Review just that file. Record its exact bytes, time from start to Complete, free space, CPU and peak memory. Calculate decimal MB/s as bytes divided by elapsed seconds divided by 1,000,000. Repeat on fresh test installs under comparable conditions and record the median, route and any retries. Run verification separately and record resource use again.

    **Expected** — Each successful run uses one stream for that file and publishes the full matching digest. The record separates end-to-end speed from verification cost. No parallel-range mode is active. Compare with the available WAN and pool throughput before deciding whether to implement the deferred opt-in feature. No cloud speed is a pass threshold.

31. **Close out.** Stop the test instance, revoke test credentials and remove test notification subscriptions. Restore a matched pair of original paths and the saved settings before starting any production instance.

    **Expected** — The original marker and catalog agree, authentication is enforced, no staged or interrupted work is unresolved and the test shares are disconnected. Retain backups until recovery has been checked.
