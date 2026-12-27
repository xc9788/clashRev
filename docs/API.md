# HTTP API

默认地址：`http://127.0.0.1:8787`。

## 鉴权

如果设置了 `CLASHREV_ADMIN_TOKEN`，除 `/healthz`、`/sub/*` 和静态页面外，所有 `/api/*` 请求都需要管理令牌：

```http
X-Admin-Token: your-token
```

或：

```http
Authorization: Bearer your-token
```

未通过时返回 `401`：

```json
{
  "error": {
    "code": "unauthorized",
    "message": "需要管理令牌"
  }
}
```

`/sub/*` 是公开订阅，使用 Profile 自身的 token，不需要管理令牌。

所有带请求体的写接口都必须使用 `Content-Type: application/json`。这不是单纯的格式要求，也能阻止普通 HTML 表单跨站提交管理操作。

## 错误格式

```json
{
  "error": {
    "code": "invalid",
    "message": "订阅地址必须是有效的 http/https URL"
  }
}
```

| HTTP | `code` | 含义 |
| --- | --- | --- |
| 400 | `invalid` / `bad_json` | 参数或 JSON 无效 |
| 415 | `unsupported_media_type` | 请求头不是 `application/json` |
| 401 | `unauthorized` | 管理令牌缺失/错误 |
| 404 | `not_found` | 资源或订阅不存在 |
| 409 | `conflict` | 源被输出配置引用，不能删除 |
| 500 | `internal` | 服务端错误 |
| 504 | `timeout` | 操作超时 |

---

## 健康检查

```bash
curl http://127.0.0.1:8787/healthz
```

```json
{"status":"ok","version":"1.0.0"}
```

## 控制台聚合数据

```bash
curl -H "X-Admin-Token: $TOKEN" \
  http://127.0.0.1:8787/api/bootstrap
```

返回：

```json
{
  "sources": [],
  "profiles": [],
  "overview": {
    "sources": 0,
    "sources_enabled": 0,
    "sources_error": 0,
    "sources_expired": 0,
    "profiles": 0,
    "profiles_enabled": 0,
    "nodes": 0,
    "alive": 0,
    "dead": 0,
    "unverified": 0,
    "pending": 0,
    "regions": 0,
    "generated_at": "2026-01-01T00:00:00Z"
  },
  "events": [],
  "settings": {
    "admin_required": true,
    "version": "1.0.0",
    "timezone": "Asia/Shanghai",
    "probe_ttl_seconds": 600,
    "probe_timeout_seconds": 3,
    "probe_wait_seconds": 8,
    "max_body_mb": 20,
    "default_rules": ["..."]
  },
  "proxy_users": [],
  "proxy": {
    "profile_id": "ab12cd34",
    "profile_name": "我的 Clash 订阅",
    "mode": "rule",
    "port": 18787,
    "min_port": 18787,
    "max_port": 18797
  },
  "core": {
    "enabled": true,
    "running": true,
    "state": "running",
    "profile_id": "ab12cd34",
    "profile_name": "我的 Clash 订阅",
    "mixed_port": 18787,
    "internal_port": 18786,
    "bind_address": "0.0.0.0",
    "allow_lan": true,
    "auth_required": true,
    "auth_users": 2,
    "local_proxy": "127.0.0.1:18787",
    "lan_addresses": ["192.168.1.20:18787"],
    "gateway_running": true,
    "gateway_addr": "0.0.0.0:18787",
    "upgrading": false,
    "version": "1.19.34",
    "update_available": false,
    "geo_auto_update": true,
    "geo_updating": false,
    "geo": []
  }
}
```

`SourceView` 在 Source 字段之外附加：

| 字段 | 说明 |
| --- | --- |
| `status` | `ok/pending/error/expired/disabled/stale` |
| `alive_count` | 当前存活节点数 |
| `health_total` | 去重后的节点数 |
| `used_by` | 引用它的输出配置数 |

`ProfileView` 在 Profile 字段之外附加：

| 字段 | 说明 |
| --- | --- |
| `subscription_path` | `/sub/<token>` |
| `node_count` | 通过筛选的节点总数 |
| `alive_count` | 其中通过真实检测（或 TCP 回退）的节点数 |
| `included_count` | 最终会写入输出的节点数 |
| `region_count` | 实际输出的地区数 |
| `ready` | 是否有可输出节点 |
| `warning` | 面向用户的提示 |
| `last_served_at` | 当前进程内最近一次订阅读取时间 |

`SourceView` 还包含 `kind`（`url` / `file`）和 `file_name`（文件源原始文件名）。

## 本地出口定位

```http
GET /api/local-location
```

返回服务端通过国内 IP 出口查询到的位置，供节点健康页绘制本地连线。结果在进程内缓存 6 小时；上游查询失败时 `available` 为 `false`，前端回退到浏览器时区估算。

```json
{
  "available": true,
  "location": {
    "lat": 30.2936456,
    "lon": 120.161422,
    "name": "杭州",
    "ip": "125.122.85.53",
    "source": "ipip"
  }
}
```

## 节点矩阵

```http
GET /api/nodes?q=香港&status=alive&country=HK&source_id=...&limit=500
```

| 参数 | 说明 |
| --- | --- |
| `q` | 匹配节点名、服务器、来源、协议 |
| `status` | `alive/dead/unverified/pending` |
| `country` | ISO 国家/地区码 |
| `source_id` | 来源 ID |
| `limit` | 默认 500，最大 2000 |

响应包含全局统计、匹配数量、地区聚合和节点摘要。不会返回节点密码/UUID。

节点摘要新增质量字段：`success_rate`（0–1 历史成功率）、`p50_ms` / `p95_ms`（历史延迟分位）、`checks`（有效探测次数）和 `spark`（最近延迟序列，失败为 `-1`）；`countries` 增加 `avg_latency_ms`。

### 链接明细的边界

`/api/nodes` 返回的是节点定位信息（协议、服务器、端口、地区、延迟），可用于核对“后台能看到哪些网络链接”，但不返回密码、UUID、订阅 URL 等凭据。

完整节点明细（含凭据）只会出现在以下位置：

- `GET /api/profiles/{id}/config`：需要管理令牌，返回完整 YAML。
- `GET /sub/{token}`：持有订阅 token 的客户端可读取完整 YAML。
- 本机 `data/snapshots/<source-id>.json` 与 `data/state.json`：权限 `0600`，请按私钥级别保护。

ClashRev 管理外部 mihomo 进程用于真实协议检测和本地混合代理，但不持久化目标域名、连接记录、实时流量或按节点流量明细；控制台只展示订阅拉取结果、检测结果、内核/GEO 状态和上次错误。

```json
{
  "nodes": [
    {
      "name": "🇭🇰 香港 01",
      "source_id": "5157c2dd9202a54c",
      "source_name": "主用机场",
      "type": "socks5",
      "server": "127.0.0.1",
      "port": 1080,
      "country": {"code": "HK", "name": "香港", "flag": "🇭🇰"},
      "alive": true,
      "unverified": false,
      "latency_ms": 1,
      "checked_at": "2026-01-01T00:00:00Z",
      "success_rate": 0.95,
      "p50_ms": 42,
      "p95_ms": 88,
      "checks": 20,
      "spark": [45, 41, 43, -1, 40]
    }
  ],
  "total": 1,
  "alive": 1,
  "dead": 0,
  "unverified": 0,
  "pending": 0,
  "matching": 1,
  "countries": [
    {"code":"HK","name":"香港","flag":"🇭🇰","total":1,"alive":1,"avg_latency_ms":42}
  ],
  "generated_at": "2026-01-01T00:00:00Z"
}
```

## 体检报告

```http
GET /api/report
```

需要管理权限。返回一份只读体检快照：

| 字段 | 说明 |
| --- | --- |
| `score` / `grade` | 综合评分与 A–E 等级 |
| `overview` | 与控制台总览一致的源、节点、地区统计 |
| `sources` | 按评分排序的机场排行榜，含存活率、稳定性、P50/P95、7 日新增/消失、到期与流量 |
| `profiles` | 输出订阅的就绪状态、节点数与地区数 |
| `regions` | 地区覆盖和平均延迟 |
| `cemetery` | 节点墓地总数、近 7 天消失数和最近 30 条记录 |
| `warnings` | 过期、失败、存活率过低、即将到期、换血过多等提醒 |

评分口径：存活率 45%、历史稳定性 25%、中位延迟 20%、最近成功新鲜度 10%，再按失败次数和过期状态扣分。报告不发起网络请求。

## 内核与 GEO

外部 mihomo 与代理网关的状态会随 `/api/bootstrap` 的 `core` 字段返回，也可以单独读取。

### 读取状态

```http
GET /api/core
```

```json
{
  "core": {
    "enabled": true,
    "running": true,
    "state": "running",
    "profile_name": "我的 Clash 订阅",
    "mixed_port": 18787,
    "internal_port": 18786,
    "bind_address": "0.0.0.0",
    "allow_lan": true,
    "auth_required": true,
    "auth_users": 2,
    "local_proxy": "127.0.0.1:18787",
    "lan_addresses": ["192.168.1.20:18787"],
    "gateway_running": true,
    "gateway_addr": "0.0.0.0:18787",
    "upgrading": false,
    "version": "1.19.34",
    "latest_version": "1.19.34",
    "update_available": false,
    "geo_auto_update": true,
    "geo_updating": false,
    "geo": [
      {
        "key": "mmdb",
        "name": "GeoIP MMDB",
        "exists": true,
        "size": 7340032,
        "modified_at": "2026-01-01T00:00:00Z",
        "remote_size": 7340032,
        "update_available": false
      }
    ]
  }
}
```

代理端口 `18787` 与控制台端口 `8787` 相互独立。`local_proxy` 是回环地址，`lan_addresses` 是当前网卡可用的局域网地址；`auth_required` 表示存在托管账号或静态 `CLASHREV_CORE_AUTH`。`internal_port` 是 mihomo 仅监听回环的混合端口，`gateway_addr` 是 ClashRev 公开代理网关地址。

`state` 取值：`running`、`starting`、`idle`、`no_profile`、`error`、`disabled`。`geo` 包含 `mmdb`、`geoip`、`geosite`、`asn` 四项。

### 重新加载

```http
POST /api/core/reload
```

使用当前启用的输出配置（或 `CLASHREV_CORE_PROFILE` 指定的配置）重建本地代理。立即返回 `202`，实际加载在后台完成，随后可通过 `/api/bootstrap` 观察状态。

### 检测 mihomo 新版本

```http
POST /api/core/version/check
```

请求 GitHub Releases API 并写入 `latest_version` / `update_available`。mihomo 是外部进程，可以真正热升级，不需要重新编译 ClashRev：

```http
POST /api/core/upgrade
Content-Type: application/json

{"version": "v1.19.34"}
```

`version` 为空时升级到最新版本。升级会下载对应平台二进制、校验 GitHub 提供的 SHA256、原子替换并重启内核；公开端口 `18787` 保持监听，失败自动回滚。升级进度通过 `/api/core` 的 `upgrading`、`upgrade_progress`、`upgrade_error` 观察。

### 检测 GEO 更新

```http
POST /api/core/geo/check
```

对配置的 GEO 镜像发 HEAD 或单字节 Range 请求，比较远端大小并在 `geo[].update_available` 中标记。

### 更新 GEO

```http
POST /api/core/geo/update
```

异步下载并校验 GeoIP / GeoSite / ASN，立即返回 `202`；`core.geo_updating` 表示进行中，完成后会自动重建内核。下载源可用 `CLASHREV_GEO_MMDB_URL`、`CLASHREV_GEOIP_URL`、`CLASHREV_GEOSITE_URL`、`CLASHREV_GEO_ASN_URL` 覆盖。

## 代理设置与监控

### 读取设置

```http
GET /api/proxy/settings
```

返回 `profile_id`、`profile_name`、`mode`（`rule`/`global`/`direct`）、`port` 以及允许的 `min_port`/`max_port`。

### 修改设置

```http
PUT /api/proxy/settings
Content-Type: application/json

{
  "profile_id": "ab12cd34",
  "mode": "global",
  "port": 18795
}
```

字段均可省略；端口限制为连续的 `18787-18797`。mihomo 内部端口默认 `18786`，不会占用该范围。修改出口订阅或模式会热重启内核，修改端口会先绑定新端口再关闭旧端口；端口启动失败时保留原监听。Docker Compose 已发布整个 `18787-18797` 端口段，无需重建容器。

### 策略组与节点选择

```http
GET /api/proxy/groups
```

返回内核当前策略组：

```json
{
  "groups": [
    {
      "name": "🚀 节点选择",
      "type": "Selector",
      "now": "♻️ 自动选择",
      "all": ["♻️ 自动选择", "🇭🇰 香港", "DIRECT"],
      "nodes": [
        {"name": "♻️ 自动选择", "type": "URLTest", "alive": true},
        {"name": "🇭🇰 香港", "type": "Selector", "alive": true}
      ]
    }
  ]
}
```

`Selector` 组的 `now` 是当前选择，默认使用列表第一项；`URLTest` / `Fallback` / `LoadBalance` 由内核自动选择。

```http
PUT /api/proxy/groups/{name}
Content-Type: application/json

{"node": "🇭🇰 香港"}
```

仅 `Selector` 组支持手动切换。

```http
POST /api/proxy/groups/{name}/test
```

对整组节点并发测速，返回：

```json
{"delays": {"🇭🇰 香港": 123, "🇯🇵 日本": 0}}
```

### 实时流量

```http
GET /api/proxy/stats
```

```json
{
  "stats": {
    "up": 123456,
    "down": 987654,
    "connections": 3,
    "total_connections": 18,
    "samples": [
      {"at": "2026-01-01T00:00:01Z", "up": 2048, "down": 8192, "connections": 2}
    ]
  }
}
```

`up`/`down` 为显式代理与透明网关合并后的累计双向字节，`samples` 为最近约 180 秒的每秒采样。

### 转发日志

```http
GET /api/proxy/logs?page=1&page_size=50&source=网关&user=alice&status=active&q=example.com
```

| 参数 | 说明 |
| --- | --- |
| `page` | 页码，从 1 开始，默认 1 |
| `page_size` | 每页条数，默认 50，最大 200 |
| `source` | 来源：`代理`（端口代理）或 `网关`（透明网关） |
| `user` | 精确匹配代理用户名 |
| `status` | `active`（进行中）/ `ok` / `quota` / `auth_failed` / `upstream_error` / `error` |
| `q` | 在来源、用户、客户端、目标、协议、分组、节点、状态、错误中模糊搜索 |

响应包含 `logs`、`total`（匹配总数）、`page`、`page_size` 和 `count`。每条记录包含时间、来源（`代理` / `网关`）、用户、客户端 IP、目标 `host:port`、目标协议（`protocol`，如 `HTTPS` / `HTTP` / `QUIC` / `DNS` / `TCP`）、实际转发节点（`node`，mihomo `chains` 首跳的真实出口）、转发分组（`group`，最外层策略组，直连时为空）与完整链路（`chain`，从最外层分组到真实节点的 ` → ` 路径，界面按完整链路展示）、状态、上下行字节、耗时和错误；不含密码或 URL 查询参数。连接建立后会立即以 `active` 状态出现在列表中，透明网关用户固定为 `网关`；连接关闭后原地更新为最终 `status`、字节、耗时和错误，不会为同一连接新增第二行。端口代理的 `CONNECT` / SOCKS5 上游握手默认最多等待 15 秒，超时或上游返回非 2xx 时同一行会变为 `upstream_error`，`error` 字段包含“建立隧道超时”或上游 HTTP 状态。内核暴露连接后，解析出的分组与节点会回写到内存日志行，刷新页面后仍会显示；显式代理在内核暴露该连接时补齐，极短连接可能显示 `—`。进行中的 `duration_ms` 按当前时间实时计算；持久化流量记录仍只在连接关闭后写入。

```http
DELETE /api/proxy/logs
```

清空内存中的转发日志。

### 透明网关

```http
GET /api/gateway
```

网关完成 HTTP/3 探测后，`settings.quic` 返回最近的 `checked_at`、候选主出口 `primary`、通过探测的出口 `node`、HTTP/3 耗时 `delay_ms`、本轮测试的候选节点数 `attempts`（最多 6 个）和双协议验证合格节点数 `qualified`（最多 2 个）。当轮全部失败时省略 `node` 和 `delay_ms`，自动规则回退到 UDP 分组。开启强制拒绝 QUIC 时省略 `settings.quic`。

`shared` 为真时，透明网关默认 TCP 与 QUIC 共用 `node`，`primary` 记录原主策略选中的节点。`sites` 列出共用出口下每个站点的 `name`、三次请求中的成功次数 `tcp_hits` 和 `http3_hits`、成功请求的中位耗时 `tcp_ms` 和 `http3_ms`，以及是否对该站点的 UDP/443 启用 TCP 回退 `fallback`。无成功样本的协议省略耗时字段。未选出共用出口时省略 `sites`。

```json
{
  "gateway": {
    "enabled": true,
    "running": true,
    "ip": "192.168.1.10",
    "interface": "eth0",
    "cidr": "192.168.1.0/24",
    "tproxy_port": 18785,
    "dns_port": 1053,
    "firewall": "nftables",
    "tun_device": "clashrev0",
    "ipv6_block": true,
    "quic_block": false,
    "ipv6": ["2408:8207:1234::1"],
    "updated_at": "2026-01-01T00:00:00Z"
  },
  "settings": {
    "enabled": true,
    "mode": "tproxy",
    "ip": "",
    "interface": "",
    "tproxy_port": 18785,
    "dns_port": 1053,
    "firewall": "nftables",
    "tun_device": "clashrev0",
    "tun_stack": "mixed",
    "ipv6_block": true,
    "quic_block": false,
    "status": { "enabled": true, "running": true }
  }
}
```

`gateway` 是实时状态：`enabled` 表示配置开关，`running` 表示 nftables/策略路由已生效，`error` 会说明缺少 root/CAP_NET_ADMIN、`nft`/`ip` 命令或防火墙被设为 `off` 等状态。`ipv6` 列出入口网卡上的全局/ULA IPv6 地址（非空即表示 LAN 有 IPv6，会绕过只接管 IPv4 的网关）；`ipv6_block` 表示是否已额外安装 `table ip6 clashrev` 丢弃转发的 IPv6；`quic_block` 表示是否已强制拒绝入口网卡转发的 QUIC（UDP/443）；默认关闭，正常由「📡 UDP 节点」组补偿 HTTP/3。`settings` 是持久化设置，`ip`/`interface` 为空表示自动检测；`/api/bootstrap` 同时返回 `gateway` 与 `gateway_settings`。

```http
PUT /api/gateway
Content-Type: application/json

{
  "enabled": true,
  "mode": "tun",
  "ip": "",
  "interface": "",
  "tproxy_port": 18785,
  "dns_port": 1053,
  "firewall": "nftables",
  "tun_device": "clashrev0",
  "tun_stack": "mixed",
  "ipv6_block": false,
  "quic_block": false
}
```

所有字段可选；`mode` 为 `tproxy` 或 `tun`；`ip` 必须是 IPv4 或空字符串，`interface` 必须是本机存在的网卡名，`firewall` 为 `nftables` 或 `off`；TUN 模式还接受 `tun_device` 和 `tun_stack`（`mixed` / `gvisor` / `system`）；`ipv6_block` 为布尔值，开启后会丢弃入口网卡转发的 IPv6（链路本地/组播除外），让支持 AAAA 的站点回落 IPv4 经网关；`quic_block` 为布尔值，开启后强制拒绝入口网卡转发的 QUIC（UDP/443），让浏览器立即回落 TCP；默认关闭，HTTP/3 由生成配置里的「📡 UDP 节点」组自动补偿，只有节点虚标 UDP 时才需要开启。保存后写入 `state.json`，并立即重载 mihomo 配置与主机转发规则；如果规则安装失败，设置仍会保留，响应中的 `gateway.error` 会给出原因，可修复权限后调用 apply 重试。`CLASHREV_GATEWAY_*` 只作为首次默认值。

```http
POST /api/gateway/apply
```

重新解析 IP 并安装 nftables/策略路由规则，用于修复权限或依赖后重试；成功返回与 GET 相同的结构，失败返回 `409` 和具体错误。

### 持久化流量记录

内存日志只保留最近 1000 条；持久化记录由 SQLite（`data/traffic.db`）提供，逐条明细保留 **24 小时**，按小时聚合保留 **7 天**。记录只保存客户端 IP / MAC / 主机名、目标 host、站点分类、状态和上下行字节，不保存 URL 路径、查询串或密码。

```http
GET /api/proxy/traffic?days=1&ip=192.168.1.23&site=douyin&page=1&page_size=50
```

| 参数 | 说明 |
| --- | --- |
| `days` | 查询窗口，1–7 天，默认 1 |
| `from` / `to` | RFC3339 时间，优先于 `days` |
| `ip` | 精确匹配客户端 IP（可带端口） |
| `site` | 站点 id，例如 `douyin`、`bilibili`、`other` |
| `user` | 精确匹配代理用户名 |
| `status` | `ok` / `quota` / `auth_failed` / `upstream_error` / `error` |
| `q` | 在用户、目标、协议、分组、节点、站点、状态、客户端 MAC 与主机名中模糊搜索 |
| `page` | 页码，从 1 开始，默认 1 |
| `page_size` | 每页条数，默认 50，最大 500 |

响应：

```json
{
  "days": 1,
  "count": 1,
  "total": 1,
  "page": 1,
  "page_size": 50,
  "logs": [
    {
      "ts": "2026-01-01T12:00:00Z",
      "user": "alice",
      "client_ip": "192.168.1.23",
      "client_mac": "aa:bb:cc:dd:ee:ff",
      "client_name": "iphone",
      "client_scope": "lan",
      "host": "www.douyin.com",
      "protocol": "HTTPS",
      "node": "🇯🇵 日本 01",
      "group": "Proxy",
      "chain": "Proxy → 🇯🇵 日本 01",
      "site": "douyin",
      "status": "ok",
      "up": 1024,
      "down": 8388608,
      "duration_ms": 1520
    }
  ]
}
```

`client_scope` 为 `lan`（同网段，MAC 可观测）或 `wan`（经路由器 / NAT 进入），schema 1 的历史行该字段为空。MAC 与主机名仅在主机能观测到时返回。`protocol` 为目标协议，`node` 为实际转发节点（内核链路首跳），`group` 为最外层转发分组，`chain` 为从分组到节点的完整链路；schema 2 及更早的历史行缺少协议、节点与链路，schema 3 及更早的历史行缺少分组，界面会以已有字段显示。

按站点、客户端或自然日汇总：

```http
GET /api/proxy/traffic/summary?days=7&group_by=site&ip=192.168.1.23
```

| 参数 | 说明 |
| --- | --- |
| `days` | 1–7，默认 7 |
| `group_by` | `site`（默认）/ `ip` / `day` |
| `ip` | 只统计某个客户端 |
| `site` | 只统计某个站点 |

`group_by=site` 时 `items` 为：

```json
[
  {"site": "douyin", "name": "抖音", "up": 20480, "down": 104857600, "conns": 42, "errors": 0},
  {"site": "bilibili", "name": "哔哩哔哩", "up": 8192, "down": 52428800, "conns": 18, "errors": 0}
]
```

`group_by=ip` 返回 `ip/up/down/conns/errors`，`group_by=day` 返回 `day/up/down/conns/errors`。

```http
DELETE /api/proxy/traffic
```

删除全部明细与汇总，并截断 WAL。

### 站点规则

站点分类按域名后缀匹配，优先使用 `data/traffic-sites.json` 和远端规则，内置规则兜底；随后合并 `data/mihomo/GeoSite.dat` 中与站点 id 同名的分类（`douyin` → `DOUYIN`、`bilibili` → `BILIBILI`），因此现有 GEO 更新会同步更新分类。

```http
GET /api/proxy/traffic/sites
```

```json
{
  "sites": [
    {"id": "douyin", "name": "抖音", "domains": ["douyin.com", "douyinvod.com"], "geosite": "DOUYIN"},
    {"id": "custom", "name": "自定义", "domains": ["=exact.example.com"]}
  ],
  "remote_url": "https://example.com/traffic-sites.json",
  "refresh_hours": 24
}
```

字段说明：

| 字段 | 说明 |
| --- | --- |
| `id` | 小写字母、数字、`-`、`_`，最长 40 |
| `name` | 显示名称 |
| `domains` | 默认按后缀匹配；`=host` 精确匹配；`*.host` 等价后缀 |
| `geosite` | GeoSite.dat 分类名，默认取 `id` 的大写 |
| `disabled` | 设为 `true` 可隐藏内置站点 |
| `remote_url` | 远端 JSON 地址，支持 ETag；留空只用本地 |
| `refresh_hours` | 远端刷新间隔，默认 24，最小 1 |

```http
PUT /api/proxy/traffic/sites
Content-Type: application/json
```

请求体与 GET 响应同构。保存后立即重建分类器并异步拉取远端（如已配置）。

```http
POST /api/proxy/traffic/sites/refresh
```

立即拉取远端规则，失败时保留上次缓存，不影响代理。

> 当前 GEO 存储管理的是 `GeoSite.dat`（protobuf）、`GeoIP.dat`、`geoip.metadb` 和 `ASN.mmdb`，并不管理 mihomo 的 `.mrs` 规则集。站点分类复用 `GeoSite.dat` 已足够且无需额外下载；如需读取自定义 `.mrs`，可先用内核的 `convert-ruleset domain mrs <in> <out>` 转成文本，再写入站点规则。

## 代理用户与配额

代理账号用于 `18787` 的 HTTP / SOCKS5 认证。所有接口都需要管理权限。账号、密码、配额、启停和到期时间变更后，新连接立即生效，现有连接会被断开。

### 列表

```http
GET /api/proxy/users
```

```json
{
  "users": [
    {
      "username": "alice",
      "enabled": true,
      "quota_bytes": 10737418240,
      "used_bytes": 1048576,
      "remaining_bytes": 10736369664,
      "expires_at": "2027-01-01T00:00:00Z",
      "created_at": "2026-01-01T00:00:00Z",
      "updated_at": "2026-01-01T00:00:00Z"
    }
  ]
}
```

### 创建

```http
POST /api/proxy/users
Content-Type: application/json

{
  "username": "alice",
  "password": "change-me",
  "enabled": true,
  "quota_gb": 10,
  "expires_at": "2027-01-01T00:00:00Z"
}
```

`quota_gb` 为 `0` 表示不限流量；`expires_at` 可为 `null`。密码只保存为加盐 SHA-256 哈希。

### 修改

```http
PUT /api/proxy/users/alice
```

字段同创建；`password` 留空表示不修改密码，`quota_gb` 可调整配额，`enabled` 控制启停。

### 删除 / 重置流量

```http
DELETE /api/proxy/users/alice
POST /api/proxy/users/alice/reset
```

删除会立即断开该账号现有连接；重置只清零已用流量，不改变配额。

## 订阅源

### 创建

```bash
curl -X POST http://127.0.0.1:8787/api/sources \
  -H "X-Admin-Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "主用机场",
    "url": "https://example.com/api/v1/client/subscribe?token=...",
    "enabled": true,
    "refresh_policy": "interval",
    "interval_minutes": 60,
    "daily_at": "04:00",
    "headers": {
      "User-Agent": "ClashforWindows/0.20.39"
    },
    "proxy": "socks5://127.0.0.1:1080"
  }'
```

`proxy` 可选，支持 `http://`、`https://`、`socks5://`、`socks5h://`。它只用于服务端拉取该订阅，不会写入生成的客户端配置；留空时沿用进程的 `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY`。修改代理会清除旧 ETag 并在后台重新拉取。

`headers` 可选，是拉取上游时附加的自定义请求头；`Host`、`Content-Length` 等会被忽略。

`refresh_policy`：

- `interval`：需要 `interval_minutes`。
- `daily`：需要 `daily_at`，格式 `HH:MM`。
- `on_demand`：订阅被读取且数据超过 `interval_minutes` 时刷新。
- `manual`：不自动刷新。

创建成功后立即在后台开始首次拉取；`201` 响应中的 `proxy_count` 可能还是 0，稍后通过 `bootstrap` 查看。

### 导入订阅文件

```bash
curl -X POST http://127.0.0.1:8787/api/sources/import \
  -H "X-Admin-Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "机场备份",
    "filename": "airport.yaml",
    "content": "proxies:\n  - name: \"🇭🇰 香港 01\"\n    type: ss\n    server: 1.2.3.4\n    port: 443\n    cipher: aes-128-gcm\n    password: secret\n",
    "enabled": true
  }'
```

`content` 是 Clash / Mihomo YAML 的原文，也接受 base64 包裹的 YAML；最大为 `CLASHREV_MAX_BODY_MB`。后端只保存解析后的节点快照，不保存原始文件。导入成功返回 `201` 和完整 Source：

```json
{
  "source": {
    "id": "5157c2dd9202a54c",
    "kind": "file",
    "file_name": "airport.yaml",
    "url": "",
    "refresh_policy": "manual",
    "proxy_count": 1
  }
}
```

文件源没有订阅地址，固定为 `manual`，不参与定时刷新。`name` 留空时使用文件名（去掉扩展名）。

### 重新导入文件

```http
POST /api/sources/{id}/file
```

请求体与导入相同；`filename`、`name`、`enabled` 可省略，省略时保留原值。只有 `kind=file` 的源可以使用此接口，在线订阅返回 `400`。

### 修改

```http
PUT /api/sources/{id}
```

请求体字段与创建相同，属于完整替换。`enabled` 省略时保留原值。

对 `kind=file` 的源，修改接口只接受 `name` 和 `enabled`：文件源没有 URL，也不能改为在线订阅；需要更新节点请使用“重新导入文件”。给文件源传非空 `url` 或 `proxy` 会返回 `400`。

### 批量导出全部订阅源

```http
GET /api/sources/export
```

返回一个带 `Content-Disposition: attachment` 的 JSON 备份文件，包含：

- URL 源的订阅地址、刷新策略、自定义请求头、拉取代理、启用状态。
- 文件源的原始文件名、启用状态和完整节点快照。
- 所有源最近一次成功拉取的 `proxies`（URL 源也包含，便于离线恢复）。

备份包含订阅 token 与节点凭据，只能通过管理鉴权下载，请妥善保管。

```json
{
  "format": "clashrev-sources",
  "version": 1,
  "exported_at": "2026-01-01T00:00:00Z",
  "sources": [
    {
      "name": "主用机场",
      "kind": "url",
      "enabled": true,
      "url": "https://example.com/api/v1/client/subscribe?token=...",
      "refresh_policy": "interval",
      "interval_minutes": 60,
      "daily_at": "04:00",
      "headers": {},
      "proxy": "socks5://127.0.0.1:1080",
      "proxies": []
    },
    {
      "name": "本地备份",
      "kind": "file",
      "enabled": true,
      "file_name": "backup.yaml",
      "proxies": []
    }
  ]
}
```

### 批量导入订阅源备份

```http
POST /api/sources/import-bundle
```

请求体就是 `/api/sources/export` 返回的 JSON。导入时会：

- 校验 `format=clashrev-sources` 和 `version=1`。
- URL 源按 URL 去重；相同 URL 直接跳过。
- 文件源按节点快照内容去重；完全相同快照直接跳过。
- URL 源恢复后会在后台立即拉取一次；如果备份中带快照且拉取失败，会保留恢复的快照。
- 备份中的 `proxy` 会随 URL 源一起恢复并重新校验；文件源忽略该字段。
- 单个源失败不会中止整批，返回失败数量与前 20 条错误。

响应：

```json
{
  "imported": 2,
  "skipped": 1,
  "failed": 0,
  "errors": []
}
```

一次最多导入 500 个源。备份文件请求体上限由服务端控制，默认至少 64 MiB。

### 删除

```http
DELETE /api/sources/{id}
```

如果仍有输出配置引用该源，返回 `409`。先修改或删除相关输出配置。

### 立即刷新

```http
POST /api/sources/{id}/refresh
```

同步执行一次强制拉取，返回更新后的 Source。过期源也可通过此接口强制尝试。`kind=file` 的本地文件源不支持在线刷新，返回 `400`，请改用“重新导入文件”。同一个源已有拉取在进行时立即返回 `409`（`{"error":{"code":"conflict","message":"订阅源正在刷新，请等待本次刷新完成"}}`），不会排队或重复发起上游请求；`bootstrap` 中该源的 `refreshing` 为 `true`，并带 `refresh_started_at`，控制台据此显示“刷新中…”并禁用刷新按钮。

### 检测源节点

```http
POST /api/sources/{id}/check
```

立即返回，后台执行：

```json
{"queued": 42}
```

### 刷新全部

```http
POST /api/sources/refresh-all
```

```json
{"queued": 3}
```

后台并发执行，受 `CLASHREV_REFRESH_CONCURRENCY` 限制。

## 输出配置

### 创建

```bash
curl -X POST http://127.0.0.1:8787/api/profiles \
  -H "X-Admin-Token: $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "name": "日常使用",
    "enabled": true,
    "source_ids": ["5157c2dd9202a54c"],
    "include": "",
    "exclude": "(官网|流量|到期)",
    "group_by": ["region", "source"],
    "group_type": "select",
    "custom_groups": [
      {"name": "流媒体", "pattern": "(?i)(netflix|disney|youtube)"}
    ],
    "manual_groups": [
      {
        "name": "AI 与专线",
        "type": "url-test",
        "keywords": ["AI", "专线"],
        "exclude": ["Netflix"],
        "regions": ["JP", "US"],
        "protocols": ["ss", "vmess"]
      }
    ],
    "only_alive": true,
    "allow_unverified": false,
    "sort": "latency",
    "client_update_hours": 6,
    "rules": []
  }'
```

字段：

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `source_ids` | 必填 | 至少一个源 ID |
| `group_by` | `["region"]` | 分类维度，可多选且按顺序生成：`region` / `source` / `protocol`；传 `[]` 表示单节点池 |
| `group_type` | `select` | 子组类型：`select` / `url-test` / `fallback` / `load-balance` / `smart` |
| `custom_groups` | `[]` | 自定义覆盖组，最多 20 个。每项 `{"name":"组名","pattern":"Go RE2 正则"}`，按顺序匹配节点名，只有第一个命中的组生效；没有命中的组会跳过 |
| `manual_groups` | `[]` | 规则驱动的可视化分组，最多 20 个，详见下方说明。省略该字段会保留已有分组，显式传 `[]` 才会清空 |
| `group_mode` | — | 兼容旧客户端的旧字段：`region` / `region_auto` / `global`。与 `group_by` 同时出现时以 `group_by` 为准 |
| `only_alive` | 创建时 `true` | 只输出存活节点 |
| `allow_unverified` | `false` | 允许 UDP 未验证节点 |
| `sort` | `latency` | `latency` / `name` / `smart` |
| `client_update_hours` | `6` | 写入 `Profile-Update-Interval` |
| `include` / `exclude` | 空 | Go RE2 正则，匹配节点名 |
| `rules` | `[]` | 留空使用内置规则；MATCH 自动放末尾 |

`group_type=smart` 会生成 Clash 的 `fallback` 组，但节点按健康质量评分排序；`sort=smart` 对普通组也使用同一评分。

`manual_groups` 的每项结构：

```json
{
  "name": "AI 与专线",
  "type": "url-test",
  "all": false,
  "keywords": ["AI", "专线"],
  "exclude": ["Netflix"],
  "pattern": "(?i)(chatgpt|claude)",
  "regions": ["JP", "US"],
  "protocols": ["ss", "vmess"],
  "source_ids": ["5157c2dd9202a54c"],
  "include_nodes": ["🇯🇵 日本 AI 01"],
  "exclude_nodes": ["🇺🇸 美国 AI 02"]
}
```

- `all` 为 `true` 时包含全部输出节点；否则至少需要 `keywords`、`pattern`、`regions`、`protocols`、`source_ids`、`include_nodes` 中的一项。
- 不同维度之间是“且”：例如同时填写 `regions` 和 `keywords`，节点必须属于指定地区且名称命中关键字；同一数组内是“或”。
- `keywords` / `exclude` 为节点名称的不区分大小写子串匹配，`pattern` 为 Go RE2 正则。
- `include_nodes` 可固定加入不满足规则的节点；`exclude_nodes` 最后生效，可排除规则命中的单个节点。
- 分组成员在每次生成订阅（包括订阅源刷新）时重新计算，新节点满足规则会自动加入；规则定义保存在 profile 中，不会因刷新丢失。`type` 留空时跟随 `group_type`。

响应：

```json
{
  "profile": {
    "id": "99d9bc46282999f2",
    "token": "luWzzdAL3ewRVHjsVbf4zMKUvYifvWrF",
    "subscription_path": "/sub/luWzzdAL3ewRVHjsVbf4zMKUvYifvWrF"
  }
}
```

实际响应还会包含完整 Profile 字段。

### 修改 / 删除

```http
PUT /api/profiles/{id}
DELETE /api/profiles/{id}
```

删除后旧 `/sub/<token>` 立即返回 404。

### 轮换 token

```http
POST /api/profiles/{id}/rotate-token
```

旧地址立即失效。客户端需要更新为新地址。

### 刷新该配置引用的源

```http
POST /api/profiles/{id}/refresh
```

依次强制刷新引用的源并检测候选节点，返回刷新成功的源数量。可能耗时较长。

### 预览

```http
GET /api/profiles/{id}/preview
```

返回策略组、节点摘要、警告和统计。不会返回完整 YAML；完整内容用 `/config`。控制台的预览弹窗会在“YAML 配置”页按需调用 `/config`，因此预览接口的响应仍保持轻量。

### 规则实验室（分流模拟）

```http
POST /api/profiles/{id}/simulate
```

请求：

```json
{
  "input": "https://chatgpt.com/",
  "port": 443,
  "network": "tcp"
}
```

| 字段 | 说明 |
| --- | --- |
| `input` | 域名、IP 或完整 URL；URL 中的端口优先于 `port` |
| `port` | 目标端口，默认 `443` |
| `network` | `tcp` / `udp`，默认 `tcp` |

响应包含：

| 字段 | 说明 |
| --- | --- |
| `query` | 规范化后的 `host` / `port` / `network` |
| `input_kind` | `domain` 或 `ip` |
| `matched` | 命中的规则序号、类型、目标和原文 |
| `path` | `规则 → 策略组 → 节点/出口` 的完整路径 |
| `result` | 最终出口：`direct` / `reject` / `node` / `group` / `unknown` |
| `rules` | 每条生成规则的 `matched` / `passed` / `skipped` / `after_match` 状态 |
| `skipped` | 因缺少客户端数据而无法离线判定的规则数 |
| `warnings` | 面向用户的解释与风险提示 |

示例（节选）：

```json
{
  "query": {"input": "https://chatgpt.com/", "host": "chatgpt.com", "port": 443, "network": "tcp"},
  "input_kind": "domain",
  "matched": {
    "index": 16,
    "rule": "MATCH,🚀 节点选择",
    "type": "MATCH",
    "target": "🚀 节点选择"
  },
  "path": [
    {"kind": "rule", "name": "规则 #16", "type": "MATCH", "detail": "MATCH,🚀 节点选择"},
    {"kind": "group", "name": "🚀 节点选择", "type": "select", "detail": "手动选择组，默认使用第一项「🏠 本地网络」"},
    {"kind": "group", "name": "🏠 本地网络", "type": "select", "detail": "手动选择组，默认使用第一项「DIRECT」"},
    {"kind": "outbound", "name": "DIRECT", "detail": "直连，不经过代理"}
  ],
  "result": {"kind": "direct", "name": "DIRECT", "detail": "直连，不经过代理"},
  "skipped": 1,
  "warnings": [
    "有 1 条规则依赖 DNS 解析、GeoIP、GeoSite、规则集或进程信息，规则实验室无法离线判定；真实客户端可能在这些规则处提前命中。",
    "主选择组当前默认指向本地网络，因此这条规则默认直连；在客户端切换到自动选择或地区组后才会走代理。"
  ]
}
```

模拟是**纯离线**的：

- 不解析 DNS、不连接目标；规则实验室仍是离线模拟，不会把流量送进内核。
- `GEOIP`、`GEOSITE`、`RULE-SET`、`PROCESS-NAME`、`AND/OR/NOT` 等依赖客户端数据或逻辑组合的规则会标记为 `skipped`，真实客户端仍可能在这些规则处提前命中。
- `IP-CIDR` 在域名输入且带 `no-resolve` 时按“不匹配”处理；不带 `no-resolve` 时标记为需要 DNS 解析。
- `select` 组按默认第一项解析，`url-test` 按当前健康缓存中延迟最低的存活节点估算，`fallback` 选择第一个可用成员；客户端手动切换或重新测速后结果可能不同。
- `load-balance` 组不会给出单一节点，`result.kind` 为 `group` 并返回 `members`。

### 今日幸运节点

```http
GET /api/profiles/{id}/lucky
```

从该输出配置当前可用的节点中，按「本地日期 + 输出配置 token」确定性抽取一个节点，返回：

```json
{
  "date": "2026-12-10",
  "profile_id": "99d9bc46282999f2",
  "profile_name": "日常使用",
  "node": {"name": "🇯🇵 日本 01", "latency_ms": 42, "country": {"code": "JP"}},
  "candidates": 12,
  "lucky_path": "/sub/luWzzdAL3ewRVHjsVbf4zMKUvYifvWrF/lucky"
}
```

同一天重复调用结果不变，第二天自动换一个节点。没有可用节点时返回 `400 invalid`。

对应的公开临时订阅：

```http
GET /sub/{token}/lucky
```

返回只包含该节点的 Clash YAML，响应头额外包含 `X-ClashRev-Lucky-Date`。该地址不影响普通 `/sub/{token}`。

### 下载 YAML

```http
GET /api/profiles/{id}/config
```

需要管理权限。响应：

```http
Content-Type: text/yaml; charset=utf-8
Content-Disposition: inline; filename="..."; filename*=UTF-8''...
```

## 公开订阅

```http
GET /sub/{token}
GET /sub/{token}?target=clash
GET /sub/{token}?target=mihomo
```

- `target` 为空、`clash` 或 `mihomo` 均返回 Clash YAML。
- 其他 target 返回 400。
- 不存在的 token 返回 404。
- 禁用的输出配置返回 404。

响应头：

```http
Content-Type: text/yaml; charset=utf-8
Cache-Control: no-store
Profile-Update-Interval: 6
Subscription-Userinfo: upload=1; download=2; total=100; expire=1893456000
X-ClashRev-Nodes: 12
X-ClashRev-Regions: 4
```

`Subscription-Userinfo` 按输出配置引用的源聚合：流量求和，`expire` 取最早的非零值。

### 摘要

```http
GET /sub/{token}/meta
```

```json
{
  "name": "日常使用",
  "nodes": 12,
  "regions": 4,
  "warnings": [],
  "groups": [
    {"name": "🚀 节点选择", "type": "select", "nodes": ["🏠 本地网络", "..."]},
    {"name": "🏠 本地网络", "type": "select", "nodes": ["DIRECT"]}
  ]
}
```

## 事件

```http
GET /api/events?limit=50
```

返回最近的刷新、检测、配置变更记录，按时间倒序。最多 200 条。

## 健康检测全部

```http
POST /api/health/check
```

可传空 body，或：

```json
{"source_id": "..."}
```

立即返回 `{"queued": N}`，后台执行强制检测。

## 流式健康检测（当前筛选）

```http
POST /api/health/check/stream
Content-Type: application/json
Accept: application/x-ndjson
```

请求体与 `/api/nodes` 的筛选字段一致，均可省略：

```json
{"source_id": "", "country": "HK", "status": "alive", "q": "香港"}
```

服务端立即返回 `application/x-ndjson`，每个探测结果一行：

```json
{"type":"start","total":42,"pending":42}
{"type":"progress","total":42,"completed":1,"alive":1,"dead":0,"unverified":0,"pending":41,"node":{"fingerprint":"...","name":"🇭🇰 香港 01","country":{"code":"HK","name":"香港","flag":"🇭🇰"},"status":"alive","latency_ms":38}}
{"type":"done","total":42,"completed":42,"alive":40,"dead":1,"unverified":1,"pending":0,"cancelled":false}
```

- 结果按完成顺序推送；空筛选表示全部节点，带筛选表示只检测当前筛选命中的节点。
- 检测复用服务端并发探测池，并在每批结果后持久化，客户端断开时停止并保留已完成结果。
- `type` 可能是 `start`、`progress`、`done` 或 `error`；`done.cancelled=true` 表示客户端取消或超时。
