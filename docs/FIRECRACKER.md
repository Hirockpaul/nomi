# Firecracker runtime

Status: **boots and works end to end on this machine** (WSL2, AMD, nested
virtualization, Firecracker v1.18.0, kernel 6.1.141), with the caveats under
"Known limits" (notably checkpoint cost). Verified live; see "Verified".

## Design

Each computer is a Firecracker microVM (own kernel, so a guest kernel exploit
does not reach the host kernel, unlike Docker mode).

- **No network device at all.** The VM config has no `network-interfaces`
  section (tested). Host and guest talk only over vsock:
  - host -> guest: `nomid` connects to the VMM's unix socket (`vsock.sock`),
    sends `CONNECT 1024`, then speaks the normal guest HTTP protocol
    (`internal/runtime/firecracker/runtime.go: dialGuest/Call`).
  - guest -> host: `nomi-guestd` bridges `127.0.0.1:3128` to vsock port 3128;
    the VMM maps that to `<vm dir>/vsock.sock_3128`, a unix socket served by the
    egress proxy running inside `nomid` (`egress.Proxy.ServeUnix`). So policy,
    allowlists, the private-address block, TLS interception for credential
    injection, and audit all apply unchanged. The agent is identified by which
    socket the connection arrived on; there are no ports or subnets.
- **Disks** (`/dev/vda` root, `/dev/vdb` data, `/dev/vdc` config):
  - root: ONE base ext4 image built from the Docker guest image (`docker export`
    -> `mke2fs -d`, run as root inside the image so ownership is correct), keyed
    by image ID, **shared read-only by every computer**. Nothing is copied per
    computer, so creating one is instant (0.3-0.6 s).
  - data: sparse ext4 holding `workspace/`, `browser/`, and the **overlay's
    writable layer** (`.overlay/`, with a `BASE` marker). It survives
    `agent delete` (restored when the agent is recreated) and is removed by `--purge`.
  - config: read-only, 4 MiB, holds only the PUBLIC egress CA certificate.
- **Overlay root:** the init mounts the base read-only, builds an overlayfs
  (lower = base, upper = a directory on the data disk), moves `/proc /sys /dev` and
  the data disk into it, `pivot_root`s, re-executes itself in the new root (stage 2),
  and detaches the base's own mount. The agent sees `overlay / overlay`; everything
  it changes outside the workspace lands in the upper layer on the data disk.
- **Boot:** kernel `init=/usr/local/bin/nomi-guestd -- init` (kernel arguments
  `ro`, `nomi.base=<base file>`, `nomi.hostname`, `nomi.egress`). The init (PID 1)
  does the two-stage overlay root above, then mounts tmp/devpts/shm, the config disk
  and the bind mounts, brings up loopback, starts the unprivileged agent (uid 1000),
  reaps zombies, and on SIGINT (the VMM's Ctrl-Alt-Del, which it first re-routes
  with `CAD_OFF`) syncs, remounts read-only and resets the guest so the VMM exits.
- **Checkpoints:** the VM is frozen (guest `sync`, then API pause) and its DATA
  DISK is sparse-copied (it holds the workspace and the overlay layer, i.e. everything
  that differs from the base), then it resumes. The snapshot also records which base
  it was taken against. Rollback stops the VM, copies the data disk back, switches the
  computer to that snapshot's base, and boots. (No memory snapshots: running
  processes do not survive rollback, same as Docker mode. A snapshot of a running
  computer is crash-consistent, so the data disk replays its journal at the first boot
  after a rollback; that is normal.)
- **Base lifecycle:** a base is deleted automatically once no computer and no
  snapshot references it. After the guest image changes, the next create builds a new
  base (70-130 s); computers on the old base keep working until recreated.
- **Overlay vs base:** an overlay layer is only valid on the base it was built on. The
  init records the base in `.overlay/BASE` and DISCARDS the layer if the computer boots
  on a different base (or the layer has no marker), matching Docker mode where deleting
  a computer keeps only the workspace and browser profile. Snapshots carry their marker,
  so rolling back to an old-base snapshot restores its base and its layer together.
- The runtime reports `HostVolumes=false`, so the manager does not archive host
  directories for it; the runtime's own snapshots cover the data.

## Setup (one time)

1. `./scripts/install-firecracker.sh`  (pinned, checksum-verified Firecracker
   v1.18.0 and guest kernel 6.1.141 into `~/.nomi/firecracker`)
2. Give your user KVM access: `sudo usermod -aG kvm $USER`, then log out and in
   (WSL: run `wsl --shutdown` from Windows and reopen the terminal).
3. `./scripts/build-guest-image.sh`  (the image doubles as the VM root filesystem)
4. Set `runtime: firecracker` in `~/.nomi/config.yaml` (optional:
   `firecracker_memory_mb`, `firecracker_vcpus`, `firecracker_data_mb`).
5. `nomi doctor` should show kvm and firecr. as ok. `nomid` refuses to start
   with a clear message if the runtime cannot run; it never falls back to Docker.

Create the first computer with `nomi agent create demo` (the first one builds
the base image, about 2 minutes).

## Verified (live, on a real microVM)

- Cold boot to a responding guest agent: **1.5 s**. Own kernel (6.1.141 vs the
  host's 6.6), unprivileged agent user, `lo` is the only network interface and the
  routing table is empty.
- exec, files, screenshot, Chromium and the MCP tools (with policy applied) work
  inside the VM; persistent disks, read-only config disk and bind mounts as designed.
- Egress only via vsock -> proxy: direct access impossible, default-deny, live policy
  updates, SSRF block (`host.docker.internal`, metadata IP), credential injection
  for curl AND Chromium (NSS trust store), the secret not present anywhere in the VM,
  every decision in the audit log. Survives a daemon restart.
- Graceful stop 0.7 s, Firecracker exits 0, next boot has no journal recovery.
- **Overlay root** (verified live): `overlay / overlay lowerdir=/run/lower
  upperdir=/mnt/data/.overlay/upper`; the base's own mount is detached; no
  per-computer root copy exists on the host; writes outside the workspace land in the
  upper layer. Several computers share one base and run concurrently (second VM
  booted in 1.8 s). A rollback restores workspace AND root-level changes; undoing a
  rollback restores the damaged state exactly.
- **Speed, before -> after the overlay change:** checkpoint 18-47 s -> **0.3 s**;
  rollback with safety backup 35-65 s -> **3.1 s**; snapshot size ~1 GB -> **12 MB**;
  create (after the first base build) ~2 s of copying -> **0.3-0.6 s**.
- Base pinning (verified live): after the image changed and every computer was
  deleted, the old base was kept alive by snapshots, rollback switched the computer
  back to it, and deleting the last snapshot pruned it automatically. Recreating a
  computer on a new base kept its workspace and discarded its stale overlay layer.
- The VM keeps running when `nomid` restarts and is re-adopted.
- Checkpoint, damage, rollback, and undo-of-rollback restore exactly the right
  state. Delete keeps the data disk; recreate restores the files; purge removes all.
- Image rebuild produces a new base automatically; recreating picks it up.

## Bugs found by the first real boot (all fixed)

1. `/dev/vsock` is root-only; the unprivileged agent could not listen. Init now chmods it.
2. Ctrl-Alt-Del rebooted the kernel immediately (no clean shutdown, dirty journal)
   because init had not disabled the kernel's default. Init now calls `reboot(CAD_OFF)`
   so the signal reaches it.
3. Firecracker does not exit when the guest only halts (no ACPI power-off), so every
   stop waited out the 10 s timeout and killed the VMM. Init now uses a guest *restart*
   (which makes the VMM exit) after remounting root read-only. Stop: 10.2 s -> 0.7 s.
4. Checkpoint copies read the whole 2.5 GB image including holes; they now walk only
   data extents (`SEEK_DATA`/`SEEK_HOLE`).
5. The dev patch script's "is it running" check matched its own shell (`pgrep -f`).
6. (Found during the overlay work) A kept data disk carried its old overlay layer onto a
   *different* base after recreate. Fixed with the `BASE` marker and reset described above.

## Tested without a VM (see `internal/runtime/firecracker/*_test.go`)

VM config (no NIC, drive order and read-only flags, CID, boot args); disk
creation and persistence across delete/purge; sparse copy; CID allocation;
process start/stop with a fake `firecracker`; the host<->guest vsock protocol
against the real guest handler; pause/resume API calls; snapshot/restore; egress
over the unix socket; guest init pieces. Mutation checks confirmed the key tests
fail when behaviour is broken. Opt-in live test of the root filesystem builder:
`NOMI_LIVE_DOCKER=1 go test -run TestBuildBaseFromDockerImage ./internal/runtime/firecracker`.

## Known limits

- First `agent create` after a guest-image change builds the base (70-130 s).
- Changes an agent makes outside the workspace (the overlay layer) are lost when its
  computer is deleted and recreated on a different base, by design (same as Docker mode),
  but kept on the same base. Only agent-writable paths can change (the agent is not root).
- A snapshot pins its base image (about 1 GB of real disk) until the snapshot is deleted,
  so a long-lived old checkpoint keeps an old base on disk.
- Legacy computers created before shared bases (with their own `rootfs.ext4`) are refused at
  start with an explanation: delete (data is kept) and recreate.
- No memory snapshots: running processes do not survive a rollback (same as Docker mode).
- One runtime per daemon (`runtime:` setting); no mixing Docker and Firecracker agents.
- Chromium still runs with `--no-sandbox` inside the VM; 1 GiB RAM per computer
  (this host has 3.9 GB, so run one or two at a time); x86_64 only.
- `scripts/fc-dev-patch-guestd.sh` swaps the guest binary in a computer's *legacy* root
  disk for fast debugging; with shared read-only bases it no longer applies. Rebuild the image.
