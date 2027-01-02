# HF Model Manager

Keep one copy of your Hugging Face models on a dedicated Unraid server. Use the browser to choose files, review space, download, verify and stage updates. Computers running LM Studio, MLX or llama.cpp-style runtimes open the same files over SMB. The server manages files and never runs model code.

[Unraid template](unraid/my-hf-model-manager.xml) · [Settings screenshots](docs/review/milestone-8) · [Update walkthrough](docs/review/milestone-6) · [Delete walkthrough](docs/review/milestone-10) · [REST API](API.md) · [Hardware checks](TEST-CHECKLIST.md)

**Before installing**, check that the [container package](https://github.com/ludahomelab/hf-model-manager/pkgs/container/hf-model-manager) is public and has the tag you want. The template uses `latest`. Publishing and visibility are separate [one-time setup steps for the maintainer](#publishing-the-image). A public repository alone does not make an image available.

## 1. Prepare storage

Use a 64-bit x86 Unraid 7 server. Plan for two separate local storage pools. Keep backups outside both pools.

| Host path | Container path | Purpose |
| --- | --- | --- |
| `/mnt/user/models` | `/models` | Exclusive share on the SSD btrfs RAID 0 pool. Clients read it over SMB. |
| `/mnt/user/appdata/hf-model-manager` | `/data` | Private appdata on a **different pool**. Holds the catalog, settings, jobs and credentials. |

1. In **Main**, verify that the SSD pool is mounted and healthy. RAID 0 has no redundancy. One failed device can lose every model. The catalog on the other pool lets you restore the recorded commits and selections as long as the files are still available on the Hub.
2. Under **Settings → Global Share Settings**, enable **Permit exclusive shares**. If required, stop the array first and start it again afterwards.
3. Open **Shares → Add Share** and name it `models`. Set **Primary storage** to the SSD pool and **Secondary storage** to **None**. Keep NFS export off. Apply, then reopen the share and verify **Exclusive access** says **Yes**. Existing files on another disk can prevent this. Resolve that before continuing.
4. Set the share's SMB export to **Yes**, security to **Private** and grant each client account **Read-only**. Use the server's own local share path for the container. Never give it a network mount.
5. Check the **appdata** share's storage settings. Keep the manager's directory on another pool with no mover destination on the models pool. Keep it private. Create both host directories before starting. Ensure the container user can read and write both. If two `/mnt/user` paths present the same device, select the real pool path for appdata, such as `/mnt/<appdata-pool>/appdata/hf-model-manager`. Mount and device checks cannot prove the physical disk layout.

The container needs **read/write** mappings for both paths. Restrict clients separately with SMB permissions. Do not map a second path to the same files or run a second manager against either directory.

## 2. Install on Unraid 7

### Use the public template in the web interface

Current Unraid 7 Docker Manager reads local XML templates. Its old GitHub template repository downloader is disabled. Download this repository's single XML file and put it in **User templates** using the web interface. This requires no terminal, plugin, flash SMB export or Community Applications listing.

1. Open [my-hf-model-manager.xml on GitHub](https://github.com/ludahomelab/hf-model-manager/blob/main/unraid/my-hf-model-manager.xml). Choose **Download raw file**. Keep the exact filename `my-hf-model-manager.xml`. If you already installed the container, edit it in **Docker** instead of overwriting a saved template.
2. In Unraid, check **Settings → Docker → Enable Docker**. Then open **Main → Boot Device** and use the folder or browse icon for **Flash**. In the file manager, open `config → plugins → dockerMan → templates-user`. The full directory is `/boot/config/plugins/dockerMan/templates-user/`. If missing, open **Docker → Add Container** once to populate template folders, then go back.
3. Choose **Upload** in that directory and select the XML. Leave all other flash files alone. If your release or permissions hide the file manager or upload control, use the manual form below.
4. Open **Docker → Add Container → Template**. Under **User templates**, select **hf-model-manager**. The selector removes the `my-` prefix. Check the host paths, set **Time zone** to your own IANA zone name, and review the settings below. Keep **Privileged** off.
5. Click **Apply**, wait for the image pull and start the container. Click its icon in **Docker → WebUI**. If the registry says access denied, check package visibility and the selected tag first.

See [Unraid's container guide](https://docs.unraid.net/unraid-os/using-unraid-to/run-docker-containers/managing-and-customizing-containers/) and the [Unraid 7.3 Docker Manager source](https://github.com/limetech/webgui/blob/7.3/emhttp/plugins/dynamix.docker.manager/include/DockerClient.php) for the template handling.

### Manual Add Container form

Open **Docker → Add Container** and leave the template blank. Use **Advanced View** for WebUI and icon. Use **Add another Path, Port, Variable, Label or Device** for each mapping or variable.

| Field | Value |
| --- | --- |
| Name | `hf-model-manager` |
| Repository | `ghcr.io/ludahomelab/hf-model-manager:latest` |
| Network Type | Bridge |
| Privileged | Off |
| WebUI | `http://[IP]:[PORT:18473]` |
| Icon URL | `https://raw.githubusercontent.com/ludahomelab/hf-model-manager/main/unraid/icon.png` |
| Port | Host `18473` → container `18473`, TCP. If busy, change the host port only. |
| Path | `/mnt/user/models` → `/models`, Read/Write |
| Path | `/mnt/user/appdata/hf-model-manager` → `/data`, Read/Write |
| `TZ` | `Etc/UTC` by default. Set your own zone for both schedules. |
| `PUID` / `PGID` | Two variables, `99` and `100` by default (Unraid nobody and users). Use IDs with write access to both directories. |
| `UMASK` | `0002`. To allow only the owner and group to read models, use `0027` and check client group access. |
| `ALLOWED_HOSTS` | Empty by default. Add hostnames separated by commas, without schemes, ports or wildcards. IP addresses and localhost already work. |
| `RESET_PASSWORD` | Leave empty. Use `1` temporarily for [password recovery](#recover-a-forgotten-password). |

Choose **Apply**, then open `http://<unraid-ip>:18473`. Replace `<unraid-ip>` with the server's LAN address. Keep access restricted to the administrator during first run.

## 3. First run

1. Choose **Initialize library**. Check the displayed path, mount identity, device and capacity against the models pool before confirming. Only confirmation writes `.hfmm-root`. If the folder already has a marker and the catalog is empty, use **Adopt existing library**, verify its ID and review skipped models. Never delete a marker to bypass a storage warning.
2. Immediately open **Settings → Password and token** and set a web password of at least 12 characters. You can also follow the banner to set it before initialization. Until then anyone who can reach the UI can manage the library or create keys.
3. Public models work without a token. For private or gated models, first accept the model's terms or request access on Hugging Face. Enter a read token, select **Test token**, check the account and role, then **Save token**. Saved values stay hidden. Use HTTPS for credentials.
4. Search for a model. Choose the branch or revision, quantization, components or individual files. Review the exact files, existing files being reused, required bytes, free space and margin before queueing. Use **Library → Add files** for additions at the installed commit.

Check **Downloads** for progress, pause, resume or cancellation. A fresh download writes a hidden part on the destination filesystem, verifies it and renames it in place. There is no second full download cache. Leave the default 1 GiB margin or adjust it under **Settings → Storage and theme**. A staged update needs room for its changed and new files while the installed version remains available.

### Bring your own models

**Only `/models/_import` should ever be writable by SMB clients.** Keep the library share read-only. If you allow uploads, expose just that subdirectory through a separate writable share and give the manager read and rename access. Use trusted uploaders. Close writers and unload models before review. An open descriptor can still write after a rename. Initialize creates the folder, and the first scan creates it on older installs.

1. Place one model folder or individual file per item in `_import`. Use `studio--Orchid` or `studio/Orchid` to suggest a Hub ID. The scanner also checks config.json, model_index.json and README hints. Check any suggestion before contacting the Hub. For a Hugging Face cache, preserve the entire `models--studio--Orchid` layout including relative symlinks and select a snapshot.
2. Open **Library → Scan imports**. Check the repository ID and branch. For a private local project, enter a library name such as `local/Experiment` and select **Local only** to skip Hub requests. Settings → Schedules controls optional daily discovery in the server time zone (off by default) and history depth (20 commits by default, 1–200). Discovery never adopts anything. There is no watcher.
3. Select **Identify**. Review the newest matching commit, matching files, unmatched files and paths only in the remote tree. A single quant is enough if every supplied file matches. A partial match across the supplied files cannot be tracked. Remove unwanted files yourself and identify again, increase depth or choose Local. Rate limits stop the search. Wait before retrying.
4. Confirm **Adopt model** or **Adopt as Local** with all clients closed. Files move by rename within the models mount. No extra model space is reserved. Leave room for the manifest and catalog. Changes after hashing require identification again. Identical installed files stay in place and their incoming duplicates stay in the inbox. A conflicting installed file blocks adoption. The manager checks the digest again after moving each file. This costs one more read during adoption without allocating a copy.

Configure the SMB upload share to create files as the manager’s service UID with an appropriate client-readable group. The manager must be able to read the upload and rename it out of its parent directory. A foreign owner requires an administrator to correct ownership on the inbox side and identify again. The manager applies its usual publish permissions (0664 filtered by the configured umask). Keep client access to published files read-only.

**Upgrading from an earlier milestone 11 preview?** Resolve pending imports before switching builds. Older preview journals lack the parent identities needed for safe rollback.

**After an interruption**, open **Library → Scan imports** and review the listed source and destination paths. Restarting leaves the affected model and inbox source reserved. Other models remain available. Close all clients, reconnect the original storage and choose **Resume import** to validate the journal and finish. If an upload changed, choose **Roll back** before identifying again. Rollback returns moved files only to vacant paths and is unavailable after manifest publication. Once rollback starts it can only continue in that direction. If the original file is still in its reviewed inbox directory, rollback leaves it there even if its bytes changed. An unrelated destination stays untouched. If the original is missing, a directory was replaced or another upload occupies the return path, rollback pauses and keeps the journal. Close access to the inbox, preserve both paths, and move unrelated entries aside. Restore the **original directory and file** to their reviewed paths by same-filesystem rename, then retry rollback. A new copy with identical bytes has a different inode and cannot clear the journal. If the original cannot be located, leave the reservation in place and recover from backups separately. Confirming replacement of a lost pool clears old pending moves. Recovery lists unavailable Local models separately. To recover a Local backup after confirming a replacement pool, restore **only the model files** from your backup into a fresh directory such as `/models/_import/local--Experiment-recovered`. Preserve the relative paths but leave out the old `.hfmm.json`, marker and manager temporary files. Map ownership to the manager UID. Choose **Library → Scan imports**, enter an unused ID such as `local/Experiment-recovered`, check **Local only**, then **Identify → Adopt as Local**. Verify the new model in Recovery. The old catalog folder remains reserved and listed as unavailable. The new adoption neither replaces nor removes that entry.

Cache blobs become plain files. Shared blobs that would require copies are refused. Recognized snapshot links, matching main ref and empty cache directories are cleaned up when safe. Unrecognized paths are left alone. Keep separate backups of Local models. They support verification and reviewed deletion, with no Hub updates or Hub restore. After verification reports a changed tracked file, **Restore original** stages a repair for a later confirmed swap. **Accept as local** instead confirms the reviewed bytes as the new baseline and detaches the whole model from updates.

[Recovery in light](docs/review/milestone-11/recovery-light.png) · [Recovery in dark](docs/review/milestone-11/recovery-dark.png) · [Scan in light](docs/review/milestone-11/scan-light.png) · [Scan in dark](docs/review/milestone-11/scan-dark.png) · [Review in light](docs/review/milestone-11/review-light.png) · [Review in dark](docs/review/milestone-11/review-dark.png)

## 4. Open the share from clients

**Delete models through HF Model Manager, never in Finder or Explorer. LM Studio cannot download into this read-only share.** Keep client access read-only. See the [hardware checklist](TEST-CHECKLIST.md) for client and recovery tests.

| Client | Steps |
| --- | --- |
| macOS and LM Studio | In Finder choose **Go → Connect to Server** (⌘K). Enter `smb://<unraid-ip>/models` and sign in with a read-only account. In LM Studio open **My Models**, use the models directory picker and select the mounted share root, usually `/Volumes/models`. Refresh the list. Keep the share mounted while loading. |
| MLX | Mount the share in Finder and select the model directory containing the configuration, tokenizer and weights, for example `/Volumes/models/owner/model`. With MLX LM use `mlx_lm.generate --model /Volumes/models/owner/model --prompt "Hello"`. Keep client caches on a local writable disk. |
| Windows | In Explorer choose **This PC → Map network drive**. Map `\\<unraid-ip>\models` to a drive such as `M:`. In a llama.cpp-style runtime select `M:\owner\model\model.gguf`, or the first shard of a split GGUF. |
| Linux | In the file manager open `smb://<unraid-ip>/models`. If the runtime needs a filesystem path, mount the same SMB share read-only with the system's CIFS mount tools, for example at `/mnt/models`. Open `/mnt/models/owner/model/model.gguf`. |

File names and folders depend on the chosen repository. Revision folders include `--rev-`. If a runtime cannot discover a nested or split model, open the first file directly where supported. Model execution and any decision to trust downloaded remote code belong to the client.

## Day-to-day operation

- **Library → Delete model** also appears in the installed model’s details. Review the commit, every file and the total, including `.hfmm.json`. Unload the model on every client, disable automatic reloads and confirm. The app checks file contents first, which can take time on large models. It keeps unlisted items and removes the model folder only if empty. Deletion permanently removes the catalog restore entry. After an interruption keep clients closed, reopen Library and choose **Resume deletion**. Free space can lag until SMB readers close their files.
- **Updates** checks the Hub against the catalog. Set a schedule in Settings or check manually. Pin a model to its installed commit or ignore one upstream revision. A staged update stays hidden until you approve a swap. Before confirming, unload the affected models on **every** client and turn off automatic reload. If maintenance is interrupted, keep clients closed and resume or roll back in Updates. A client holding an old SMB file open can delay the return of free space.
- **Recovery** verifies files against their recorded digests. Scheduled verification starts off. Adjust the read limit if clients are busy. Repair downloads only missing or damaged files at the installed commit and stages them for a confirmed swap.
- **Settings → Notifications** opens the ntfy and webhook controls. Prefer a LAN **IP address** for local services. Names ending in `.local` usually rely on multicast DNS and often fail inside a Docker bridge. HTTP on private addresses sends the ntfy token and message contents in clear text. Prefer HTTPS with a trusted certificate and a resolvable hostname. Public endpoints require HTTPS. Save and use **Send test**.
- **Backups** should include private appdata on separate storage. Stop the container before a filesystem backup of appdata, or use SQLite's online backup facility for a consistent catalog snapshot. Copying only the live SQLite file can omit committed changes. Protect and encrypt appdata backups. The Hub token and notification secrets are readable there. A catalog-only backup excludes those files. Restoring an old catalog can restore old passwords and revoked keys. Review access before reconnecting clients.

After a lost models pool, point `/models` at a new, empty exclusive share and keep the original `/data`. Confirm the replacement, then review the exact recorded commits, picks and free space before queueing. If appdata was lost instead, keep the models share intact, restrict access and adopt the existing marker. Review skipped models under Recovery. Set a new web password and recreate credentials as needed.

### API and HTTPS

The app serves **plain HTTP**. On a trusted LAN, an AI agent using the REST API connects to `http://<unraid-ip>:18473/api/v1`. Give each client a separate key in **Settings → API keys**. Read is sufficient for reports. Manage allows downloads, checks and staging. Swap, delete and import permissions are independent and disabled by default. Existing keys retain earlier permissions and cannot adopt or detach after upgrading to schema v8. [API.md](API.md) includes curl commands and an example that stages one update and reports back.

HTTP exposes passwords, cookies and tokens to anyone observing the connection. Use a trusted reverse proxy such as SWAG or Nginx Proxy Manager for HTTPS.

1. Configure a hostname and trusted certificate at the proxy. Forward to `http://<unraid-ip>:18473` and preserve the external Host and Origin. Disable response buffering for live events.
2. In the Unraid template, add the external hostname to `ALLOWED_HOSTS` without a scheme, path or port. Apply the change. Use the HTTPS hostname for the UI and append `/api/v1` for scripts.
3. Restrict direct access to the HTTP port. All browsers behind a proxy share its login limit of five failed attempts in five minutes. The server uses the connecting address and ignores forwarded client IPs. Do not expose this service to the public internet.

### Recover a forgotten password

1. Restrict access to the administrator. Open **Docker → hf-model-manager → Edit** and enable **Advanced View**. Set `RESET_PASSWORD` to `1` and apply the change to restart.
2. The UI is open during recovery. Set a new password in Settings. API keys survive this reset.
3. Clear `RESET_PASSWORD` and apply again. Leaving it set displays a warning. The reset runs once and rearms only after starting without the flag.

### Storage or permissions warning

Check that both host directories exist, are bound to the correct container paths and reside on different devices. Check the library marker and the user and group permissions. Use **Retry storage** after correcting a missing mount. If the bind itself changed, restart the container. Never initialize a fallback directory in place of a missing share.

The image starts with just enough time as root to clear supplementary groups and switch to the configured group and user. It drops privileges before opening storage or listening on the network. It never recursively changes ownership. The mask applies to directories, new files and promoted downloads. With the defaults, new directories use `0775`, published models use `0664`, and private credentials and database files use `0600`. Recheck inherited permissions on the host if your share has custom ACLs.

## Publishing the image

These steps are for the package maintainer. Installing an already public image needs no GitHub credentials.

1. Open **Releases → Draft a new release → Choose a tag**. Select an existing version tag at the reviewed commit or enter a new one such as `v0.1.0`, choose **Create new tag** and select **main** as **Target**. Check that the tagged commit includes the [release workflow](.github/workflows/publish.yml).
2. Enter the title and notes. For a preview build, select **This is a pre-release**. Click **Publish release**, then open **Actions → Publish container**. Expect one `release` run for the tagged commit. For `v0.1.0`, check that GHCR shows `v0.1.0`, `0.1.0` and `sha-<short-commit>` on the same image. The short commit is the first seven characters of the tagged SHA. A stable release also updates `latest`. The pre-release checkbox controls this behavior regardless of the version suffix.
3. **The first GHCR package defaults to private even for a public repository.** In GitHub open the account's **Packages → hf-model-manager → Package settings → Danger Zone → Change visibility → Public**. Confirm the package name and the warning. [Making it public is irreversible](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility). Unraid can then pull the public package anonymously.

**Manual fallback.** Open **Actions → Publish container → Run workflow**, select the source ref and click **Run workflow**. Use that run’s `manual-<run-number>` or `sha-<short-commit>` tag in the Unraid Repository field. Manual builds leave version tags and `latest` untouched.

The workflow uses GitHub’s built-in `GITHUB_TOKEN` with package write permission. Automatic publishing requires a valid `v`-prefixed release tag. The name `vlatest` is reserved. Pushing a tag alone, saving a draft, opening a PR or merging a branch does not publish an image.

For a local build from the repository root, use `docker build -t hf-model-manager:local .` on amd64. The multi-stage build uses Go 1.26.12 with CGO disabled. The scratch runtime contains the static binary with embedded time zone data and a CA certificate bundle. There is no recurring Docker healthcheck or idle browser polling. Check the container state, logs and the UI when diagnosing a problem.
