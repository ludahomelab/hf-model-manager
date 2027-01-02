# HF Model Manager REST API v1

Use `/api/v1` from an AI agent or a server-side script. The browser uses private `/ui` handlers. API clients need a separate API key even when the browser has no password.

## Connect safely

1. Restrict network access and set the web password in **Settings → Password and token** before creating keys. Anyone with UI access can create a Manage key. Test and save a Hugging Face read token here if private or gated repositories are needed. The server supplies it to the Hub.
2. In **Settings → API keys**, create a named key for each client. Copy it immediately into a secret store. Settings shows its scope, swap, delete and import permissions and last use. Revoke a lost key there. Password changes and password recovery leave API keys in place.
3. On a trusted LAN, an AI agent uses `http://<unraid-ip>:18473/api/v1`. The app serves plain HTTP, which exposes keys and data to anyone able to observe the connection. Keep authorization headers and request bodies out of logs.
4. For HTTPS, use a reverse proxy such as SWAG or Nginx Proxy Manager. Forward to the HTTP listener, preserve the public Host and Origin, and put the proxy hostname in `ALLOWED_HOSTS` without a scheme or port. All browser clients behind that proxy share one login lockout. Use the HTTPS base URL when connecting through it.

| Key | Allowed operations |
| --- | --- |
| Read | List installed models, jobs, updates, imports and verification results |
| Manage | Read access plus search, analysis, plans, download queue and controls, update checks, verification, staging, scanning and identification |
| Manage with **Allow swaps** | Also confirm one staged update swap. |
| Manage with **Allow delete** | Also review and permanently delete one model. |
| Manage with **Allow imports and Accept as local** | Also adopt reviewed files and detach models from Hub updates. |

**Schema v8 preserves earlier permissions and gives existing keys no import approval rights.** All three opt-ins are independent and off by default. Create a new Manage key with Allow delete if needed. A Manage key can use the saved account's Hub access. Protect it accordingly. Discard, bulk swaps, repair swaps, rollback, restores, library initialization or replacement, configuration and key administration stay in the UI.

### curl setup

The examples use Bash, curl 7.82 or later and jq. Replace the example IP with the Unraid server address. Read the key silently or supply `HFMM_KEY` from your agent's secret store. Keep shell tracing off. The helper passes the header over standard input to keep the key out of curl arguments.

```bash
HFMM_BASE=http://192.0.2.10:18473/api/v1
read -rs -p 'HF Model Manager key: ' HFMM_KEY
printf '\n'
hfmm_curl() {
  printf 'Authorization: Bearer %s\n' "$HFMM_KEY" |
    curl --silent --show-error --fail-with-body --header @- "$@"
}
```

Send a single `Authorization: Bearer <key>` header. CORS is disabled. Requests carrying Origin, cookies or a cross-site fetch marker are rejected. POST accepts one JSON object, at most 1 MiB, with only the documented fields. Send `{}` for an empty object. Success is HTTP 200 with JSON, including when work has been queued. Sizes are bytes. Times are RFC 3339, with `0001-01-01T00:00:00Z` for an unset time. Treat null lists as empty and IDs as opaque. Ignore additional response fields.

### Errors

```json
{"error":{"code":"forbidden","message":"This key does not allow that action. Check its permissions in Settings."}}
```

| HTTP | Code | What to do |
| --- | --- | --- |
| 400 | `bad_request` | Check the JSON, choices, input or confirmation. |
| 401 | `unauthorized` | With a Bearer challenge, replace a missing, invalid or revoked API key. Without it, check the Hub token and repository access. |
| 403 | `forbidden` | Check the Host, caller headers, key permissions or model access terms. |
| 404 / 405 | `not_found` / `method_not_allowed` | Check the path, model, revision or HTTP method. |
| 409 | `conflict` | Refresh state and review again. If a swap was interrupted, keep clients closed and open Updates. |
| 415 | `unsupported_media_type` | Send `Content-Type: application/json`. |
| 429 | `too_many_requests` | Back off before contacting the Hub again. |
| 500 / 502 | `internal_server_error` / `bad_gateway` | Check connectivity and server storage, then retry a safe read. |
| 503 / 507 | `service_unavailable` / `insufficient_storage` | Check the mounts and marker or free space on the pool. |

Use HTTP status and `error.code` for decisions. Present `error.message` to the operator. After an ambiguous POST timeout, inspect jobs and updates before resubmitting.

## Read endpoints

### GET /models

```bash
hfmm_curl "$HFMM_BASE/models"
```

Returns `Mount`, `Deleting` (folders with unfinished deletions, or null) and `Models[]` for the paired library. Each manifest has `Folder`, `Revision` (including `Repo`, `Ref` and full `SHA`), `ChoiceIDs`, `Explicit` and `Files[]` with `Path`, `Destination`, `Size`, `Algorithm` and `Hash`.

### GET /jobs

```bash
hfmm_curl "$HFMM_BASE/jobs" | jq '.Jobs[]? | {ID, Repo, State, Received, Bytes, Problem}'
```

Returns `Active` and `Jobs[]`. Entries include `ID`, `Repo`, `Ref`, `Commit`, `CreatedAt`, `State`, `Received`, `Bytes`, `Files`, `Running`, `RetryAt`, `Problem` and an optional `ProblemCode`. Monitor only active work. Normal downloads end at `complete`. Staging stops at `staged` until a separate confirmation. A paused or waiting job can be inactive without being finished.

### GET /updates

```bash
hfmm_curl "$HFMM_BASE/updates"
```

Returns the last known `Status`, `Checking`, `Dashboard` and `Models[]`. Each row includes `Folder`, installed `Revision`, policy (`Pinned`, `Fixed`, `Ignored`), `JobID`, `State`, `Repair`, `Adopt` and a nullable `Candidate`. Inspect candidate `ID`, `SHA`, `Problem`, `Changes[]` (path, kind and before/after sizes), `Outside[]`, `Bytes` to stage and signed `Delta` after swap. Outside files are informational. This read does not start a Hub check.

### GET /verify

```bash
hfmm_curl "$HFMM_BASE/verify" | jq '{Status, Results, Skipped}'
```

Returns `Status` with schedule, state and progress, `Results[]` with `Folder`, `SHA`, `Checked`, `Problem` and `Bad[]`, plus skipped rebuild entries and recovery counts or folders. Each bad file gives a `Path` and `Kind` of `Missing`, `Size changed` or `Mismatched`. Check the report timestamp and commit before acting.

## Manage endpoints

### GET /search

```bash
hfmm_curl -G "$HFMM_BASE/search" --data-urlencode 'q=Orchid' --data-urlencode 'format=gguf'
```

`q` is optional. `format` accepts `all` (default), `gguf`, `mlx` or `safetensors`. Returns `Models[]` with `ID`, `Tags`, `Downloads` and `Likes`. When `Next` is nonempty, pass it as `cursor` with the same query and format.

### GET /analyze

```bash
repo=studio/Orchid-7B-GGUF
analysis=$(hfmm_curl -G "$HFMM_BASE/analyze" --data-urlencode "repo=$repo" --data-urlencode 'ref=main')
jq '{ID, revision:.Analysis.Revision, choices:.Analysis.Choices}' <<<"$analysis"
# For additions, use the exact Folder from GET /models instead.
hfmm_curl -G "$HFMM_BASE/analyze" --data-urlencode "folder=$repo"
```

Replace the illustrative repository and choice below with actual results. Use `repo=owner/model` and optional `ref` (branch, tag or commit, default `main`). A `folder` query takes precedence and analyzes the installed commit. Returns `ID`, `Refs`, `Installed` and `Analysis` with resolved `Revision`, `Files[]` and `Choices[]`. Use choices with an empty `UnavailableReason`. Review `Paths`, `OptionalExtras`, format-specific hints and labelled estimates.

### POST /plans

```bash
pick=Orchid-7B-Q4_K_M.gguf
selection=$(jq -c --arg pick "$pick" '{ID, Choices:[$pick], Files:[]}' <<<"$analysis")
plan=$(hfmm_curl "$HFMM_BASE/plans" --json "$selection")
jq '{ID, Fits, Remaining, Available, Reserved, Margin, Items}' <<<"$plan"
```

Send the analysis `ID` and at least one choice ID in `Choices` or exact remote path in `Files`. Use `Files` for explicit extras and manual picks. Review each `Items[]` entry's `File`, `Destination` and `Reused` flag. `Remaining` is the transfer size. Compare with free `Available`, other reservations `Reserved` and `Margin`. A dry run makes no model or job changes. When `Fits` is false, `ID` is empty. Analysis and plan IDs expire after 30 minutes, restart or eviction from their separate 12-entry caches.

### POST /downloads

```bash
approval=$(jq -ce 'select(.Fits and .ID != "") | {ID}' <<<"$plan") &&
  hfmm_curl "$HFMM_BASE/downloads" --json "$approval"
```

Send the reviewed plan `ID` once. The queue rechecks the plan and returns a new job `ID`. For an expired or changed plan, analyze and review again.

### POST /jobs/control

```bash
hfmm_curl "$HFMM_BASE/jobs/control" --json '{"ID":"job-id","Action":"pause"}'
```

Send a job `ID` and `Action` of `pause`, `resume` or `cancel`. Returns the jobs snapshot. Cancel removes owned unpublished parts. Publication and staged swaps are protected. Use the UI to discard staged files.

### POST /updates/check

```bash
hfmm_curl "$HFMM_BASE/updates/check" --json '{}'
```

Waits for a check and returns schedule status with `Last`, `Next`, `Cooldown`, `Problem` and `ResumeFrom`. During rate limiting the server returns status without starting a new check. Allow time for spacing between models. Wait until cooldown expires before resuming an incomplete check. Read `/updates` for individual results.

### POST /verify/start

```bash
hfmm_curl "$HFMM_BASE/verify/start" --json '{}'
```

Starts throttled verification asynchronously. Returns verification status. Read `/verify` for progress and reports. Pause, cancel and repair are available in Recovery.

### POST /updates/stage

```bash
hfmm_curl "$HFMM_BASE/updates/stage" --json '{"Folder":"studio/Orchid-7B-GGUF","Candidate":"candidate-id"}'
```

Use the exact `Folder` and `Candidate.ID` from a current, eligible update row. Returns a job `ID`. This downloads and verifies changed or new files while the installed model stays visible.

### POST /updates/swap

**Requires Manage with the separate swap permission.** Review the affected files, folder and target commit. First confirm that everyone has unloaded the model or closed LM Studio, MLX and llama.cpp-style runtimes on every machine. Only then send the staged job ID and explicit confirmation.

```bash
hfmm_curl "$HFMM_BASE/updates/swap" --json '{"ID":"staged-job-id","ClientsClosed":true}'
```

Only one staged update can be swapped per call. Returns `ID`, `Folder` and `DelayedSpace`. Open SMB handles can delay reclamation. After a conflict or interruption inspect Updates in the UI before reopening any clients.

### POST /models/delete/preview

**Both delete endpoints require Manage with Allow delete.** Read and all Manage keys without that opt-in, including swap-only keys, receive 403. Use the exact `Folder` from `GET /models`. Preview is read-only, including after interruption. It never restores or removes a path or advances the deletion journal. If both the hidden and original names are occupied, the server returns 409 and preserves both. Keep clients closed and inspect both entries on the server.

```bash
review=$(hfmm_curl "$HFMM_BASE/models/delete/preview" --json '{"Folder":"org/model"}')
jq '{Folder, SHA, Files, Bytes, Unknown, Resume, Recovery}' <<<"$review"
```

**If `Recovery` is present, stop the deletion workflow.** Review `Recovery.Hidden` and `Recovery.Original` with the operator. This token can only move the changed file back to its original name. No model files will be deleted. Otherwise check the installed commit, remaining `Files[]` (`Path` relative to the library and `Size` in bytes), total `Bytes` including the manifest, and retained `Unknown` items. Unmanaged directories are listed as a unit. `Resume` means a previous deletion is incomplete. Keep clients closed. The response also includes an opaque `Token`. It expires after 30 minutes or earlier on cache eviction or restart. A browser review cannot authorize an API call.

### POST /models/delete

For an ordinary deletion this permanently drops the install and its catalog restore entry. Obtain human approval for the specific action in the preview. Unload the model in LM Studio, MLX and llama.cpp-style runtimes on **every client**, stop automatic reloads and only then send the single-use token.

```bash
request=$(jq -ce 'select(.Recovery == null) | {Token, ClientsClosed:true}' <<<"$review")
hfmm_curl "$HFMM_BASE/models/delete" --json "$request"
unset review request
```

For a **restore-only** preview, after separate human approval and client shutdown, send the following request instead. The server rechecks storage, both paths, file identity, metadata and contents. It returns `Restored` with the original path and leaves deletion paused. Back up the restored file and inspect the installation before any further action. An action mismatch is rejected. Never reuse a token.

```bash
request=$(jq -ce 'select(.Recovery != null) | {Token, ClientsClosed:true, RestoreOnly:true}' <<<"$review")
hfmm_curl "$HFMM_BASE/models/delete" --json "$request"
unset review request
```

For deletion the server rechecks the review, including file identities and digests. A successful response contains `Folder`, the actual retained `Unknown` paths and `DelayedSpace`. Use `Mount.Available` from a fresh `GET /models` for capacity. Open SMB files can delay reclamation. For 409 resolve the reported conflict first. Finish or cancel jobs, discard staged work or complete interrupted swaps in the UI. After an interruption get a fresh preview, review the remaining files and confirm again. Never retry a destructive action automatically.

## AI agent example — check, stage one and report

Use a dedicated Manage key with swaps and deletion disabled and the helper above. Run only when authorized to stage the first eligible update. This example waits up to about five minutes for active staging before reporting the latest state. It never confirms a swap.

```bash
set -euo pipefail
status=$(hfmm_curl "$HFMM_BASE/updates/check" --json '{}')
if jq -e '.Problem != "" or .ResumeFrom != ""' <<<"$status" >/dev/null
then
  jq '{Problem, Cooldown, ResumeFrom}' <<<"$status"
  exit 0
fi

updates=$(hfmm_curl "$HFMM_BASE/updates")
jq '.Models[]? | select(.Candidate.Problem // "" | length > 0) | {Folder, problem:.Candidate.Problem}' <<<"$updates"
target=$(jq -c 'first(.Models[]? | select(.JobID == "" and (.Pinned or .Fixed | not)
  and .Candidate.Problem == "" and (.Candidate.ID // "") != "")) // empty' <<<"$updates")
if [[ -z "$target" ]]
then
  echo "No update is ready to stage."
  exit 0
fi

jq '{Folder, target:.Candidate.SHA, bytes:.Candidate.Bytes, delta:.Candidate.Delta}' <<<"$target"
request=$(jq -c '{Folder, Candidate:.Candidate.ID}' <<<"$target")
job=$(hfmm_curl "$HFMM_BASE/updates/stage" --json "$request" | jq -er .ID)
for attempt in {1..60}
do
  report=$(hfmm_curl "$HFMM_BASE/jobs" |
    jq -ce --arg id "$job" '.Jobs[]? | select(.ID == $id) | {ID, State, Received, Bytes, RetryAt, Problem}')
  case $(jq -r .State <<<"$report") in
    queued|transferring|publishing) sleep 5 ;;
    *) break ;;
  esac
done
jq . <<<"$report"
```

Report `staged` as ready for human review. For `waiting_retry` give the retry time. For any other waiting, paused or failed state, report the reason and job ID. Leave work in progress alone if the time limit is reached. Clear the interactive shell variable with `unset HFMM_KEY` when done.

## Imports and Local models

Use the same Bearer key and JSON rules under `/api/v1`. A scan or identification never moves files.

| Route | Permission | Request and result |
| --- | --- | --- |
| `GET /imports` | Read | Latest Items and Results by name, daily At (empty for off), Depth and scan Problem. No filesystem walk. |
| `POST /imports/scan` | Manage | Send `{}`. Refresh the list. Review Name, Repo suggestions and Snapshots. |
| `POST /imports/identify` | Manage | Send `{"Name":"studio--Orchid","Repo":"studio/Orchid","Ref":"main"}`. For cache imports supply Snapshot from the list. Local true skips Hub requests. |
| `POST /imports/adopt` | Manage + Imports | Send `{"Name":"studio--Orchid","Token":"<review token>","Local":false,"ClientsClosed":true}`. Local must be true for an untracked result and false for a tracked match. |
| `POST /models/local` | Manage + Imports | Send `{"Folder":"studio/Orchid","ID":"<verification result ID>","Confirm":true,"ClientsClosed":true}`. This accepts current reviewed digests for the whole model and stops Hub updates. |

Save the one-use Token from the identification response. REST listings and scan responses omit adoption and browser recovery tokens, even for Manage keys. Identify again if the token is lost. Review Commit, Files, Matched, Unmatched and Extra before approving. A blank Commit means there is no complete match in the search, or the client requested Local. Identification results are in memory, replaced on re-identification, consumed on approval and cleared on restart. Wait after HTTP 429. On a changed source or conflict (409), review storage and identify again. Adoption and detachment return JSON true on success. Only send ClientsClosed after closing all writers and readers. Local models have `Revision.RefKind` equal to `local`. Their SHA field identifies a catalog baseline, not a Hub commit.

Interrupted imports appear in `GET /imports` under `Pending`, including Folder, Source, Moves and RollingBack. Recovery decisions require the browser’s **Imports** page. An HTTP 409 can indicate reserved paths, a changed upload or incorrect ownership. Close clients, review any conflicts and resume or roll back before submitting another identification for that source. After pool loss, `GET /verify` lists unavailable Local folders in `UnavailableLocal` separately from the Hub restore count in `Pending`.
