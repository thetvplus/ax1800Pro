# 本地构建

[English](build.en.md) · [项目首页](../README.md) · [文档目录](README.md)

[选择目标](#选择构建目标) · [构建隔离](#构建隔离) · [核验设备](#核验已部署版本) · [回归测试](#回归测试) · [板级保护](#板级保护)

在 Linux x86-64 或 WSL2 下使用普通用户和 Linux 本地临时目录。需要 OpenWrt ImageBuilder 的常用编译依赖、Go 1.27.5、Python 3.11+、GNU patch、OpenSSL、cpio、zstd、device-tree-compiler、hexdump、ShellCheck。安装 Node.js 18+ 后测试脚本还会检查管理页语法、无线、订阅、服务调度、本地存储和中英文界面。构建时自动对解包后的脚本运行[板级回归测试](../tests/board.py)，使用临时文件模拟分区。

## 选择构建目标

| 构建命令 | 默认输出 | 用途 |
| --- | --- | --- |
| `bash scripts/build.sh upgrade` | `dist/upgrade/03-*.bin` | 兼容分区布局的 sysupgrade 候选包。省略参数时也只交付此包。 |
| `bash scripts/build.sh ram` | `dist/ram/01-*.itb` 和 `02-*.itb` | 临时启动。01 为 OpenWrt 上游镜像，02 为项目定制镜像。先核对引导器和可用加载地址。 |

两个目标可以分别构建。只有 02 和 03 使用项目生成的凭据，各自对应同目录、同批次的 `ACCESS-LOCAL.txt`。01 使用上游默认设置。镜像用途和限制见[上机前检查](first-boot.md)。

以下命令在仓库根目录执行，默认输出到 `dist/`。目标目录已存在时，构建脚本会拒绝覆盖。重新构建可先执行 `export AX_OUT="$PWD/dist/build-$(date +%Y%m%d-%H%M%S)"`，之后的校验命令将使用同一个新目录。

当前 ImageBuilder 要求 `umask 022`，使用 `077` 会导致依赖检查失败。示例只在构建子进程中设置，结束后保留原终端的权限设置。构建脚本将定制镜像和凭据文件的权限设为 `0600`。

```sh
python3 scripts/fetch.py
go mod download
bash scripts/test.sh
(umask 022 && bash scripts/build.sh upgrade)
(cd "${AX_OUT:-dist}/upgrade" && sha256sum -c SHA256SUMS)
```

每一步成功后再继续。构建临时启动镜像时，将构建命令中的 `upgrade` 改为 `ram`，校验时也使用 `ram/` 目录。

若 WSL2 下安装 BusyBox 时停滞，可装好 `fakeroot-sysv` 后，在支持用户命名空间的系统中改用本次实测的构建命令。请用新的 `AX_OUT` 目录保留既有凭据。

```sh
(umask 022 && unshare --user --map-root-user --ipc env FORCE_UNSAFE_CONFIGURE=1 \
  MAKE="make FAKEROOT=/usr/bin/fakeroot-sysv" bash scripts/build.sh upgrade)
```

项目使用 [OpenWrt ImageBuilder](https://downloads.openwrt.org/snapshots/targets/qualcommax/ipq60xx/) 和 [Mihomo v1.19.36 源码](https://github.com/MetaCubeX/mihomo/releases/tag/v1.19.36)。按[输入哈希](../sources.sha256) 检查 ImageBuilder、上游内存镜像、154 个 APK、Mihomo 源码和两张规则表。ImageBuilder 附带另外三个包，最终清单须与 [软件包清单](../packages.manifest) 一致。软件源会轮换，若提示哈希变化或资源下架，请从原始备份恢复匹配的 `cache/`。不要关闭校验或混用不同的内核模块。`AX_CACHE` 和 `AX_OUT` 可指定缓存和输出的绝对路径。

测试与设备均使用 [Mihomo 源码构建脚本](../scripts/mihomo.sh) 生成的 `v1.19.36-ax7`。构建脚本在临时目录应用[本地补丁](../scripts/mihomo.patch)，单独设置透明代理 UDP 接收缓冲，切换节点后更新代理 DNS 出口，并在内置大陆直连模式下处理共享 CDN 的域名冲突。内核对每次最终拨号失败只报一次，并向本机监控发送不含地址的异常信号。控制程序和内核应一并更新。上游归档仍按原始哈希校验。用 Go 1.27.5 和项目的 [模块版本](../scripts/mihomo.mod)、[校验和](../scripts/mihomo.sum) 锁定代理核心依赖。ax7 更新 DNS、ARM64 特性识别、XZ、限速和间接 WebSocket 依赖。首次构建时 Go 需要联网获取依赖。离线重建还需保留对应的 Go 模块缓存。

此内核已为 EDMA 多队列分配中断。参考 [OpenWrt 的 IPQ60xx 改动](https://github.com/openwrt/openwrt/commit/5fd04efff2958b91cf5ae14fd8893371a3a7333b)，镜像禁用旧的单队列启动脚本 `smp_affinity`，解包后检查没有对应的开机链接。

## 构建隔离

每批次的 `SHA256SUMS` 覆盖镜像、软件包清单、运行文件清单、诊断脚本和随包说明。构建脚本将[中文上机说明](first-boot.md)复制为 `READ-ME.md`，英文说明见 [Before you install](first-boot.en.md)。校验旧目录只能确认该批文件完整，不能证明它使用了最新源码。**不要上传定制镜像、凭据、订阅、备份或个人诊断记录。**

控制程序和系统覆盖文件从[清单](../scripts/firmware.files)复制到独立临时目录。测试源码、虚拟机工具、样本和测试可执行文件不参与设备编译。修改文件清单前先检查差异。构建会检查最终 SquashFS 和所选 RAM 镜像，板级模拟只在构建机运行。上游软件和数据遵循各自的许可条款。

## 核验已部署版本

`runtime.sha256` 列出定制镜像首次启动后保留的项目文件，排除初始凭据、口令文件和一次性初始化脚本。`ram/` 下的清单对应 02。先按上文检查同批次 `SHA256SUMS`，再将下方的 `router` 换成已核对主机密钥的 SSH 别名。在 Linux 或 WSL 上核对已部署的 03 时执行以下命令。

```sh
ssh router 'sha256sum -c -' < "${AX_OUT:-dist}/upgrade/runtime.sha256"
```

这个命令只读取文件。热更新后可另查运行中的进程，将下列摘要与清单中的 `/usr/libexec/axctl` 和 `/usr/bin/mihomo` 分别比对。同一程序可能有多个进程。未启用的服务没有对应进程。

```sh
ssh router 'for name in axctl mihomo; do
  for pid in $(pidof "$name"); do
    printf "%s " "$name"
    sha256sum "/proc/$pid/exe"
  done
done'
```

以上核验不覆盖个人配置、内核或所有上游软件包。各次核验的范围和结果见[测试记录](review.md)。

当前保留 r39874 的 ImageBuilder、内核及全部内核模块，单独锁定 firewall4 `0aaebe8e` 和 10 个 LuCI 包 `ff50f32`。升级 firewall4 时需重新核对模板顺序、旧配置迁移及实际生成的规则。

## 回归测试

[常规测试](../scripts/test.sh)先检查生产文件隔离与 [NTP 钩子](../tests/ntp.sh)，再运行代理集成、Go 测试和静态检查。留意跳过提示。Go 竞态检测需在支持的构建机另行执行 `go test -race -count=1 ./cmd/axctl`。无线采样与断电镜像用例需要单独准备环境，测试程序不随固件发布。

在支持 `unshare -Urn`、`chroot` 和 `ldd` 的 Linux 构建机上，常规测试会先单独执行 `sh tests/radio-control.sh`。脚本使用隔离目录中的模拟驱动和控制接口，统计热点稳定时的配置读取与在线检查次数，验证热点失联、扫描失败、旧计数、设备临时接入、功率回读与超时撤销，不访问真实无线设备。请查看这一步的 `TestIsolatedRadio` 结果。随后常规 Go 测试会跳过这个需要隔离目录的用例。

在构建机复测[控制程序的分配开销](../cmd/axctl/resources_test.go)时，先编译测试程序。调度器的测试固定运行 30,000 次，其中 `ControllerChecks` 每 30 次上游判断附带一次挂载与端口检查。只有迭代次数相同时才能直接比较整组的垃圾回收次数（`GCs`）。

Hosts 的 `HostMerge` 使用两份相同的原始输入。[PublishedMerge](../cmd/axctl/idle_test.go) 从已有的带校验值的本地表合并新输入，用例名称表示旧表条数和新增条数，每次另加一条重复域名。建表、生成输入和正式写入均不计时。测试使用临时文件，无需连接路由器。

```bash
(
  set -eu
  tmp=$(mktemp -d)
  trap 'rm -f "$tmp/ax.test" && rmdir "$tmp"' EXIT
  CGO_ENABLED=0 go test -c -o "$tmp/ax.test" ./cmd/axctl
  GOMAXPROCS=1 GOMEMLIMIT=12MiB "$tmp/ax.test" -test.run '^$' -test.bench '^Benchmark(ControllerChecks|IdleSubscriptions|RadioRevision|LinkCheck)$' -test.benchtime=30000x -test.benchmem -test.count=3
  GOMAXPROCS=2 GOMEMLIMIT=56MiB "$tmp/ax.test" -test.run '^$' -test.bench '^BenchmarkHostMerge$' -test.benchtime=3x -test.benchmem -test.count=3
  GOMAXPROCS=1 GOMEMLIMIT=56MiB "$tmp/ax.test" -test.run '^$' -test.bench '^BenchmarkPublishedMerge$' -test.benchtime=5x -test.benchmem -test.count=3
  GOMAXPROCS=1 GOMEMLIMIT=56MiB "$tmp/ax.test" -test.run '^$' -test.bench '^BenchmarkPublishedMerge$/^512[+]1$' -test.benchtime=2000x -test.benchmem -test.count=3
)
```

测试机装有 `ip`、`nft`、`nsenter` 且允许用户和网络命名空间时，`scripts/test.sh` 会在独立网络中验证 WAN、LAN 管理、透明代理的 SYN 限额以及有线和无线的临时认证。也可以单独运行 `python3 tests/firewall.py`、`python3 tests/wired.py` 和 `sh tests/uplink.sh`。测试使用虚拟网卡，要求内核支持 nftables 和 TProxy。

需要验证断电恢复时，在 Linux 中用 `go test -c -o /tmp/ax-drive.test ./cmd/axctl` 构建测试程序，再执行 `sudo sh tests/drive-power.sh /tmp/ax-drive.test`。脚本使用私有挂载命名空间和临时 ext4 镜像，在卸载前复制块设备内容并回放日志。它只能验证文件系统提交行为，不能模拟具体 eMMC 的掉电特性。

构建机具备 `qemu-aarch64-static`、`chroot`、`flock`、`nft` 和 `unshare -Urn` 时，镜像检查自动运行[防火墙恢复测试](../tests/fw4_upgrade.py)。测试用解包后的 ARM64 UCI 和 ucode 生成规则，交给宿主机隔离网络中的 nftables 加载。缺少条件会输出跳过提示。此项不验证目标机的内核和物理网口。

## 板级保护

- **无线校准**　保留上游 ath11k、设备树和无线保留内存。校准提取从唯一的 `0:ART` 分区偏移 `0x1000` 读取 64 KiB，拒绝短读、全零和全 FF。校验后在同目录原子替换，镜像不携带设备校准值。
- **升级校验**　运行本版系统后，升级入口和写入前各检查一次板型、BOOTCONFIG、分区与包结构。仅接受当前 RE-SS-01 的普通 tar、内嵌 FIT 和 SquashFS v4 布局。对齐后至少留 4 MiB 及配置备份空间。沿用上游 eMMC 写入程序。校验不能恢复断电中断的写入，也不适用于原厂或旧系统发起的升级。详见[上机前检查](first-boot.md)。
