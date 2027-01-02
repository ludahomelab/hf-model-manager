# HF Model Manager

Read PROGRESS.md first. Do one milestone per task unless explicitly instructed otherwise. Update PROGRESS.md before stopping for review and merge. Record decisions with reasons, checks, failures, blocked domains, next work and open questions. Preserve DESIGN.md and RESEARCH.md as living references.

`scripts/codex-install.sh` is the source of truth for the Codex environment’s Install script. Keep the environment setting in sync with this file.

Never write personal names, nicknames, locations, personal time zones, specific personal hardware or names of personal agents into repository files, screenshots, commits, PR titles or PR descriptions. Use generic examples and the required commit identity below. Keep the GitHub account name only where needed for identity, repository, module or image references.

Work only here. No cloning, forking or vendoring other repos. Read current (2025+) upstream sources online and confirm borrowed features. Flag difficult-to-merge copying or adaptations before proceeding. Package managers are fine. Never put secrets here or expect a token. Use a mock Hub and temporary share plus small public ungated downloads when allowed (under 1 GB total). No access to a user’s network. Check Docker build/run capability before depending on it. If unavailable, test directly and record Unraid checks for deployment.

## Invariants
- One low-idle container on dedicated Unraid. Browser and Unraid GUI first. No idle polling. Measure CPU and RAM. Local exclusive SSD btrfs RAID 0 /models, separate pool /data under appdata. Follow DESIGN.md for future Linux and host-mounted NFS work. Windows is out of scope. macOS and Linux clients running LM Studio, MLX and llama.cpp-style runtimes read directly via SMB. An AI agent can use the REST API.
- Filtered Hub search, escaped cards, type-specific analysis, multi-quant GGUF hints/estimates, branch isolation, Diffusers subsets, exact dry runs including space.
- Parallel durable queue with progress/pause/resume/cancel. Pin commits, verify published hashes, write once beside destination, rename locally. No duplicate cache, links or cross-device copies. Document peak overhead. Require share marker, preserve OS clutter, warn on SMB naming.
- Plain owner/model/files with manifest. Independent recovery catalog. Schedule DB-based update checks, diff files and sizes, ignore one revision or pin. Stage changed/new files only. Require explicit client shutdown confirmation before swap, retain originals until swap and flag interrupted transitions.
- Restore exact selections from catalog. Optional scheduled verification, targeted repair and notifications. Protect write-only tested token, optional password/API key, same-origin mutations. Document the REST API for scripts and AI agents. GHCR only manually or on v* tags.

## Checks
Run from root. During docs-only milestone use git diff --check (also --cached for staged files). Once Go module exists run:
    go test ./...
    go vet ./...
    go build ./...
After main exists run go run ./cmd/hf-model-manager against disposable configured paths. From packaging milestone use docker build -t hf-model-manager:local . and test with disposable binds. Run full suite each task, report missing or failing checks. See PROGRESS.md for milestones and test matrix.

Every commit must use exactly ludahomelab <luda.homelab@gmail.com> as author and committer. Never use another name or email. Check `git config user.email` before every commit.
