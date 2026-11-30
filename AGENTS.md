# Repository instructions

- Preserve the Java reference at `6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6` as read-only; do not copy its source, credentials, data, or worktrees.
- Prefix every shell command with `rtk`. For Git and GitHub, unset `GH_CONFIG_DIR`, `GIT_CONFIG_COUNT`, `GH_TOKEN`, and `GITHUB_TOKEN`; use `rtk proxy` where needed.
- Before changing branches or worktrees, inspect `git status` and `git worktree list`. Keep work in `.worktrees/<feature>` and preserve local files.
- Keep domain packages independent of Gin, SQL, Redis, AMQP, and provider SDKs. Compose adapters explicitly under `cmd/payments`; do not import another module's `internal` packages.
- Use original Go code. Never use real provider credentials, real payment gateways, customer data, cloud provisioning, deploys, DNS changes, or public image registries.
- Run the repository's local gate and applicable real local smokes before each PR update. GitHub Actions remain disabled; never add or trigger workflows.
- Use pinned local validators from `scripts/install-local-tools.sh` and `scripts/ci-local.sh`; do not rely on optional host-global tools. See `docs/rules/tooling-validation.md`.
- Record exact commands, exit codes, image versions, and validated commit SHA. Do not report a check as passed unless it ran successfully.
- Use normal commits with the OpenBot co-author trailer. Never force-push, hard-reset, clean, check out files destructively, or stash.

## Current source of truth

Read `docs/spec/payments-platform-go.md` and `docs/paridade-java-go.md` before changing API behavior. ADRs are indexed in `docs/adr/README.md`.
