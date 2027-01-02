# Build and verify ax1800Pro

[简体中文](build.md) · [English home](../README.en.md) · [Documentation](README.md)

Build as an unprivileged user on x86-64 Linux or WSL2. Keep temporary files on a native Linux filesystem. Read [hardware and recovery requirements](first-boot.en.md) before using any output on a device.

## Build targets

Run commands from the repository root. The default target is `upgrade`. Build each target into a separate directory.

| Command | Default output | Purpose |
| --- | --- | --- |
| `bash scripts/build.sh upgrade` | `dist/upgrade/03-*.bin` | Sysupgrade candidate for a verified compatible eMMC layout |
| `bash scripts/build.sh ram` | `dist/ram/01-*.itb` and `02-*.itb` | Upstream and custom RAM images for temporary boot tests |

Each build generates new credentials for the custom image. Use only the matching `ACCESS-LOCAL.txt`. The upstream `01` image uses OpenWrt defaults. The custom images contain private initial credentials. Keep the images, cards, subscriptions and backups off public servers.

### Prerequisites

Install the usual OpenWrt ImageBuilder host tools plus Go 1.27.5, Python 3.11 or later, GNU patch, OpenSSL, cpio, zstd, the device tree compiler, hexdump and ShellCheck. Node.js 18 or later enables the UI tests. Keep Python assertions enabled.

- [sources.sha256](../sources.sha256) pins the ImageBuilder, upstream RAM image, package archives, Mihomo source and two routing data files. The [fetcher](../scripts/fetch.py) refuses mismatched downloads. Snapshot files can disappear or change. Restore matching inputs from a trusted archive if needed. Never substitute a kernel module with a different ABI or skip checksum verification.
- `AX_CACHE` selects the input directory, normally `cache/`. `AX_OUT` selects the output parent, normally `dist/`. Use absolute paths. An offline rebuild also needs the Go module cache for the controller and Mihomo.
- The [build script](../scripts/build.sh) refuses to overwrite an existing target directory. For another build, first run `export AX_OUT="$PWD/dist/build-$(date +%Y%m%d-%H%M%S)"`.

### Build the upgrade candidate

Run each step only after the previous step succeeds. The subshell sets the umask required by ImageBuilder without changing your shell's default.

```sh
python3 scripts/fetch.py
go mod download
bash scripts/test.sh
(umask 022 && bash scripts/build.sh upgrade)
(cd "${AX_OUT:-dist}/upgrade" && sha256sum -c SHA256SUMS)
```

For RAM images, use `ram` in the build command and replace `/upgrade` with `/ram` in the checksum command. A passing checksum verifies that batch of files. It does not establish hardware compatibility or authenticate the source.

If BusyBox installation stalls on WSL2 and user namespaces are available, install `fakeroot-sysv` and retry in a fresh output directory.

```sh
(umask 022 && unshare --user --map-root-user --ipc env FORCE_UNSAFE_CONFIGURE=1 \
  MAKE="make FAKEROOT=/usr/bin/fakeroot-sysv" bash scripts/build.sh upgrade)
```

## Build isolation

The [production file list](../scripts/firmware.files) feeds a separate staging tree. Test files, development tools and local settings stay outside the firmware. The builder compares the package manifest with [packages.manifest](../packages.manifest), checks the resulting image and publishes only the selected target. The output also includes `ax-report.sh` and the Chinese `READ-ME.md`. The [English installation guide](first-boot.en.md) covers the same workflow.

The [Mihomo build](../scripts/mihomo.sh) applies the [project patch](../scripts/mihomo.patch) in a temporary tree using [pinned modules](../scripts/mihomo.mod) and [checksums](../scripts/mihomo.sum). The `v1.19.36-ax7` build updates DNS, ARM64 CPU detection, XZ, rate limiting and an indirect WebSocket dependency. Keep the controller and its patched core together.

## Verify an installation

First check the batch's `SHA256SUMS`. For a router running the matching `03` build, replace `router` with an SSH alias whose host key you have verified. This read-only check compares the installed files to the local manifest.

```sh
ssh router 'sha256sum -c -' < "${AX_OUT:-dist}/upgrade/runtime.sha256"
```

For the custom RAM image `02` use `ram/runtime.sha256`. After a live update, check the running executables too. Compare the digests with `/usr/libexec/axctl` and `/usr/bin/mihomo` in the manifest.

```sh
ssh router 'for name in axctl mihomo; do
  for pid in $(pidof "$name"); do
    printf "%s " "$name"
    sha256sum "/proc/$pid/exe"
  done
done'
```

There may be several controller processes. A disabled service may have none. The manifest excludes personal configuration, credentials and one-time initialization scripts. It does not cover every upstream package or the running kernel.

## Test coverage

| Check | What it covers |
| --- | --- |
| [Regular suite](../scripts/test.sh) | Production file isolation, NTP hooks, real Mihomo integration, Go tests, vet and ShellCheck. With Node.js it also runs interface, storage and language tests. |
| [Isolated radio tests](../tests/radio-control.sh) | Simulated driver, client arrival, stale statistics, channel choice and power rollback. Requires user and network namespaces, chroot and ldd. |
| [Firewall](../tests/firewall.py) and [wired uplink](../tests/wired.py) | Virtual interfaces, separate SYN limits and captive portal behavior. Requires suitable namespace and networking tools. |
| [Image checks](../scripts/verify.py) | Board identity, kernel, filesystem, packaged files, credentials, boot images and available ARM64 firewall checks. |
| `go test -race -count=1 ./cmd/axctl` | Separate race detector run on a supported build host. |

Read the skip messages. The isolated radio test runs separately from the general Go suite. Live radio readings, storage power-loss simulation and physical power cuts each require different test environments.

The [dated reports](review.md) and [earlier results](review-history.md) are in Chinese. The January 1, 2027 proxy tests used an isolated core for switching and cold-start cases. The hardware update kept the same working exit. A clean restart or an ext4 replay cannot establish long-term behavior under sudden power loss.
