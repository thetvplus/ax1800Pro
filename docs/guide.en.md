# Using ax1800Pro

[简体中文](guide.md) · [English home](../README.en.md) · [Documentation](README.md)

[Dashboard](#dashboard-access) · [Travel](#home-and-travel) · [Wi-Fi](#wi-fi-hotspot) · [Proxy](#proxy-setup) · [Routing](#routing-and-dns) · [Hosts](#hosts-filtering) · [Storage](#local-storage) · [Troubleshooting](#troubleshooting)

## Dashboard access

On a fresh custom install, connect by LAN and follow [first sign-in](first-boot.en.md#first-sign-in). The default dashboard is [192.168.2.1](https://192.168.2.1/). Upgrades that keep settings use the existing address. Verify the device if its TLS certificate changes unexpectedly.

- **Language**. Open **系统 → 语言和界面**, select **English** and click **保存并应用**. In English the menu is **System → Language and Style**. The file browser also has a language switch.
- **LAN address**. Open **System → Access settings → LAN address**. The default local name is [tvr.lan](https://tvr.lan/). Enter a short name or a full `.lan` name. Clients using their own resolver or proxy may need the gateway IP.
- **LAN subnet**. Change the third octet if the upstream network overlaps `192.168.2.0/24`. Finish transfers first, apply from LAN and reconnect to the new address before the confirmation timer expires. Update any static client addresses.

## Home and travel

Connect the upstream router to WAN or choose **Home → Uplink → Scan for Wi-Fi**. Select a WPA2 or WPA3 personal network, enter the password and choose **Connect and apply**. The router prefers Ethernet when it has a default IPv4 route. An upstream outage can leave that route in place.

Open **Network → Connections and interfaces → Uplink** to manage protection.

- **At home**. With the trusted WAN cable connected, select **Remember as home**. The router remembers one network using the gateway IPv4 address, gateway MAC address and directly connected subnet. A match restores the normal firewall policy. These values can be imitated. Register the network again after replacing the upstream router.
- **Away from home**. Unknown wired uplinks restrict access to the upstream LAN and block unsolicited inbound connections, including port forwards. Public Wi-Fi uses a separate firewall zone on new installs. Devices on your own hotspot can still reach each other.
- **At a hotel**. From the device that needs sign-in, access the dashboard by LAN IP. Select **Portal sign-in · 10 min** for Ethernet or **Wi-Fi portal sign-in** for wireless. Open an ordinary HTTP page to trigger the portal. Select **End sign-in** when finished. Never enter router credentials in the portal.

For up to 10 minutes the matching device's regular DNS and TCP traffic on ports 80, 443, 8080, 8443 and 8888 go directly upstream. Other apps on that device may also bypass normal proxying or filtering. Pause sensitive work. A network change or reboot ends this exception.

## Wi-Fi hotspot

| Uplink | Hotspot band | Automatic channels |
| --- | --- | --- |
| Ethernet | 5 GHz | 36–48 or 149–161, HE80 |
| 5 GHz Wi-Fi | 2.4 GHz | 1, 6 or 11, HE20 |
| 2.4 GHz Wi-Fi | 5 GHz | 36–48 or 149–161, HE80 |

A band change can briefly disconnect hotspot clients. Leave a management cable connected while changing network settings.

Open **Home → Wi-Fi hotspot** to see signal, failures and channel use. Local counters are sampled every five minutes. The first estimate needs two samples. Opening the page does not start a scan.

- With automatic channels and idle optimization enabled, two busy intervals without clients can trigger passive scans. Both scans must agree on a channel at least 20 percentage points quieter. After a switch attempt the router waits at least six hours before trying again.
- **Driver default (recommended)** suits travel. **Adaptive power saving** can reduce power by 3 dB under stable conditions and restores automatic power when conditions change. Confirm a manual power limit within 60 seconds or it will revert. Hardware and regional limits still apply.

## Proxy setup

Open **Services → Transparent proxy and routing**. Stopping the proxy restores direct access and retains nodes and rules. A subscription refresh does not start a stopped proxy.

### Choose the right input

| What you have | Where it belongs |
| --- | --- |
| Clash YAML with a `proxies` list | **Clash subscription** or a one-time node import |
| Ordered `DIRECT`, `PROXY` or `REJECT` rules | **Routing and DNS** in custom mode |
| IP addresses of public DNS resolvers | **Routing and DNS → DNS settings** |
| Plain blocklist domains or blocking Hosts entries | **Services → Hosts filtering** |

Use a trusted HTTPS subscription and select **Save and import**. For a saved URL, leave the field blank and choose **Refresh now**. Zero days means manual refresh only. A one-time import leaves any existing scheduled subscription in place. Its next update can replace the imported nodes.

The node importer accepts up to 512 nodes and 1 MiB of YAML. Provider-only files and Base64 node lists are unsupported. A failed refresh keeps the existing nodes. Node TLS settings follow the subscription. Downloads still require a valid HTTPS certificate.

Search **Node list**, choose an exit policy and select **Apply and enable** when ready. **Startup** offers **Remember last state** (default), **Start automatically** or **Stay off**. Changes to startup policy take effect on the next boot. The router checks its uplink, DNS, time and available memory before starting. The hotspot may come up first.

## Proxy selection

| Mode | Behavior |
| --- | --- |
| Fixed node | One node, no probes or automatic failover. Choose a replacement manually if it fails. |
| Manual priority | Put one to five distinct nodes in P1–P5. Slots may be empty. With multiple nodes, check the active one first. On confirmed failure, try backups in order. |
| Automatic selection | Sample at most five distinct nodes per round, including the active one. Latency, variation and failures help rank backups. |

A working exit stays selected even if another node is faster. If the active exit fails its HTTPS 204 check, the router tries a second site. It switches only when both fail and a backup works. It does not automatically switch back. The provider can still change the public IP behind a node.

Use the arrows to reorder nodes. **Clear** or **Not configured** removes a slot. Select **Apply settings** to save. Reordering existing nodes or clearing backups keeps the active connection. Removing the active node prompts for confirmation. A single remaining node disables monitoring.

New multi-node plans default to four-hour intervals, adjustable from 5 minutes to 72 hours. The delay includes connection setup, TLS and the HTTP response. The default 350 ms target helps assess backups. It does not force a switch. **Probe now** can cause failover if the current exit fails both checks.

Repeated failures across at least three distinct targets in one minute can trigger an earlier check. Cooldowns limit repeated checks. Choose **Scheduled only** to disable these early checks.

## Routing and DNS

Transparent proxying covers public IPv4 TCP and UDP traffic from clients on `br-lan`. Router-originated traffic and client-side encrypted DNS can follow different paths. The default rules use offline mainland China domain and IP lists for direct access and proxy other public destinations. Shared CDN addresses and apps with their own DNS can still lead to misclassification.

For custom routing, supply plain text or YAML `rules`, up to 128 KiB and 2,047 input rules. Rules match in order. A missing fallback becomes `MATCH,PROXY`. For example, the following keeps the two example hosts on different paths.

```text
DOMAIN,media.example.org,DIRECT
DOMAIN,work.example.org,PROXY
GEOSITE,CN,DIRECT
GEOIP,CN,DIRECT,no-resolve
MATCH,PROXY
```

A failed proxy exit does not automatically convert proxy rules to direct access. Stopping the proxy manually or through a schedule **does** restore direct access.

**DNS settings** accepts one or two space-separated public IPv4 addresses per group. Leave a group empty for its defaults. Direct lookups handle node bootstrap and matching mainland domains. Proxied lookups use DNS over HTTPS (DoH) through the selected exit. A custom DoH endpoint must support certificate validation by IP and the `/dns-query` path. Two configured resolvers can be queried concurrently on a cache miss.

With the default mainland routing policy, selecting direct DoH sends queries for [selected download domains](../cmd/axctl/rules.go) to the direct resolver. A local CDN address can then use the direct route. The direct DNS provider sees these queries. Changing DNS while the proxy runs can briefly reconnect it. Stopping the proxy restores system DNS.

## Hosts filtering

Open **Services → Hosts filtering → Blocking rules**. No blocklist is included. Use plain domains or Hosts entries pointing to `0.0.0.0`, `127.0.0.1`, `::` or `::1`. Matching is exact. Adblock expressions and arbitrary IP mappings are unsupported.

- **Custom rules**. Enter `ads.example.org` to block that name or `!news.example.org` to exempt one name. Custom rules take precedence and survive subscription refreshes.
- **Manual import**. Use **Check only** to preview valid, duplicate and ignored entries. Merging keeps the current list. Replacing drops its imported entries and keeps custom rules.
- **Subscriptions**. Paste public HTTPS URLs, separated by spaces or newlines. Save once. Duplicate URLs are ignored and domains are deduplicated across sources. Updates default to daily. Use **Subscriptions only** to let withdrawn domains disappear, or **Merge with local rules** to retain a fixed base.
- **Remove or clear**. Removing all subscriptions stops updates and keeps the existing table. **Clear rules** deletes the imported table, fixed base and custom rules while retaining subscription URLs. To start empty and stay empty, remove subscriptions first, then clear rules. **Disable filtering** keeps the data.

Each file and the final table are limited to 32 MiB. The combined download limit is 64 MiB across up to 64 sources. The unique-domain cap is 500,000 below 640 MiB of detected RAM and 800,000 otherwise. Start with a smaller list. Large reloads can briefly delay DNS. A failed update can leave the previous working table active.

## Schedules

**Services → Schedules** controls the hotspot, proxy and file service separately. Times use UTC+8. A window can cross midnight. Equal start and end times cover the full selected day. Manual stops take priority. Wired LAN remains available.

## Local storage

Check the [separate volume requirements](first-boot.en.md#storage-prerequisites) first. Enable the service under **System → Access settings → Local storage**. Open [the file browser](https://tvr.lan/drive) or use the current LAN IP on HTTPS port 8443. Sign in as `disk` with the initial password shown once, then change it.

The login page fills in the username. Sessions last up to 12 hours by default. Only select seven-day sign-in on a private device. Restarting the service or router, or changing the password, ends existing sessions.

The file browser exposes `/mnt/axdata/AX-Cloud`. Transfers run one at a time with a 4 MiB/s limit. The upload limit is 4 GiB per file. Keep separate backups. Disabling storage interrupts transfers.

## Power loss

Logs, DNS and proxy caches, detailed probe results and radio samples use RAM. Rules, settings and files persist. The controller stores a 32-byte identifier for the selected exit. Automatic writes are spaced at least four hours apart. A pending change can be saved on a later successful check. An abrupt power loss can discard recent changes.

Wait for file transfers and configuration changes to finish before disconnecting power. Never interrupt a firmware upgrade or recovery. On startup, the controller can restore a verified earlier Hosts table after an interrupted update.

## Troubleshooting

| Symptom | Check first |
| --- | --- |
| The IP works but `tvr.lan` does not | Use the current LAN IP. Check the configured LAN name, client DNS, browser DNS and proxy settings. |
| A hotel login page will not open | Use [portal sign-in](#home-and-travel) from the device that needs access. |
| The hotspot works but the proxy is waiting | Check the default route, clock, local DNS and [schedule](#schedules). Allow two successful readiness checks. |
| A node shows high delay | Look at the latest HTTPS result. A slow success keeps the exit in place. |
| Domains remain blocked after removing a URL | Check the [retained table, local base and custom rules](#hosts-filtering). |
| A subscription returns HTTP 404 | Check the source URL, branch and file name. For a provider requiring activation, sign in to its portal first. |
| LAN works but forwarding fails | Check the [firewall and overlay](first-boot.en.md#upgrade-and-recovery) from wired LAN before changing the proxy. |

Use `/usr/libexec/ax-report` for a local snapshot. Remove private identifiers and addresses before sharing diagnostics.
