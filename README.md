# ax1800Pro

京东云亚瑟 AX1800 Pro（`RE-SS-01`）专用 OpenWrt 固件。

[English](README.en.md) · [使用手册](docs/guide.md) · [构建](docs/build.md) · [实测记录](docs/review.md)

默认走有线 WAN，拔线后切回已配置的 Wi-Fi。接入陌生网络时，防火墙限制访问上游内网。酒店认证可单独放行一台设备，最长 10 分钟。

- **透明代理**　Mihomo 只接管 LAN 到公网的 IPv4 TCP/UDP，默认大陆直连。固定节点不探测。只有当前节点访问两个测试站点都失败，且备用节点可用时，才自动切换。
- **Hosts**　合并自定义域名、本地文件和 HTTPS 订阅，自动去重。无预置列表。
- **文件服务**　使用独立分区和账号，默认关闭。

## 镜像

仅提供源码，目前只在一台改装机上验证过。刷写前核对[引导器、eMMC 分区和恢复方式](docs/first-boot.md)。

- `ram` 生成上游镜像 `01` 和定制镜像 `02`，均用于临时启动。
- `upgrade` 生成 `03`，仅用于兼容布局的 `sysupgrade`。**切勿从原厂后台或 U-Boot 刷入。**

全新安装定制镜像后，接 LAN 口打开 [192.168.2.1](https://192.168.2.1/)。核对证书，用 `root` 和同批次 `ACCESS-LOCAL.txt` 中的密码登录。保留配置升级沿用原地址和密码。

[axctl](cmd/axctl/) · [LuCI](files/www/luci-static/resources/view/axgate.js) · [Mihomo 补丁](scripts/mihomo.patch) · [测试](tests/) · [文档索引](docs/README.md)
