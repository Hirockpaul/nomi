# Production readiness review

An honest list. "Verified" means exercised by a test or a live run in this
repository; "written" means the code or file exists but was not run for real.
Nothing here has had an independent security review.

## Ready (verified)

| Area | Evidence |
|---|---|
| Admin and agent credentials, authorization split, brute-force throttling | `internal/auth`, `internal/api/auth_test.go` (with `-race`, mutation-checked); live CLI + MCP run |
| Dashboard passphrase sign-in, CSRF/Host/Origin checks, route allowlist | `internal/dashboard` tests; live curl against a real daemon |
| Encrypted secrets, tmpfs staging, lock/unlock, recovery key, migration | `internal/secrets` tests (mutation-checked); live run incl. proxy mount source |
| Encrypted backup, corruption/truncation/wrong-key detection, hostile-archive refusal, retention | `internal/backup` tests (mutation-checked) |
| Full recovery on a "new machine" (new data dir, second daemon, backup key only) | live run: workspace, secret value, admin login and audit chain all came back |
| Policy bypass catalogue, internal-address spellings, path confinement fuzz | `adversarial_test.go` files; three real bugs found and fixed |
| Dashboard logic (API client, formatting, auth messages) | `cd web && npm test` (7 tests) |

## Written but not verified

- **systemd service and `scripts/install-service.sh`** (daemon as its own OS
  user, shared socket group). Needs root and a systemd host; never run.
- **OS keyring unlock** (`secret-tool`). No keyring on the development machine;
  only a fake-keyring test covers the logic.
- **`.github/workflows/ci.yml`.** Never run on GitHub. `govulncheck` and
  `npm audit` have not been run by hand either (they need network access).
- **Scheduled backups** (`backup_interval_hours`): the ticker path is not
  covered by a test.

## Not done: do these before calling it production

1. **Module path.** Still `nomi`; rename (for example `github.com/Hirockpaul/nomi`)
   before anyone imports it.
2. **LICENSE and README.** Neither exists.
3. **State is split** between Docker labels and files (no SQLite). A restore
   recreates computers from workspaces plus `agents.json`, by hand
   (`nomi agent create <name>`); Docker computers' own system disk is not backed up.
4. **Few versioned formats**: only `secrets/keys.json`, `auth/admin.json`, backups and the audit
   events' hash chain carry one. `policies/*.yaml`, `egress/rules.json`, `auth/tokens.json`
   have no schema version or migration path.
5. **Unbounded growth:** the audit log has no rotation (a rotation scheme must
   keep the hash chain verifiable), checkpoints have no quota or retention,
   `nomid` logs go to stderr only.
6. **Approvals are in memory**: a daemon restart drops pending ones.
7. **Isolation:** Docker mode shares the host kernel and Chromium runs
   `--no-sandbox`; use Firecracker (KVM) for untrusted agents. Firecracker
   checkpoints work but have only been exercised on one machine.
8. **No remote access story:** the API is a unix socket plus loopback
   dashboard. No TLS listener, no multi-user accounts (one administrator
   passphrase), no per-user audit identity.
9. **Test gaps:** no React component tests, no browser end-to-end tests in CI,
   no fuzzing of the YAML policy parser or the MCP JSON-RPC decoder, no load
   tests.
10. **Same-OS-user trust** until the service-user deployment is actually
    installed and tested (see the threat model's Known limits).
11. **Backup limits:** one recipient key; no key rotation workflow for old
    backups; external destinations are plain directories; no remote upload.

## Suggested order

Run CI once and fix whatever it finds, then (1)(2), then install the service on
a throwaway VM and test it, then (5)(6), then (3).
