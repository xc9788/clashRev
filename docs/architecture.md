# 架构说明

ClashRev 的目标是把“多个会变化的 Clash 订阅”变成“一条稳定的本地订阅地址”。系统不依赖数据库；mihomo 以受管外部进程运行，ClashRev 负责下载、校验、启动、重启与版本升级，并通过代理网关提供带认证/配额的局域网入口。所有 ClashRev 自身的运行状态仍可用普通 JSON 文件表示。

## 1. 组件

```text
web/                    嵌入式 SPA（HTML/CSS/JS，无构建步骤）
internal/server/        Go net/http 路由、管理鉴权、静态资源
internal/service/       应用服务：调度、CRUD、探测编排、订阅生成
internal/fetch/         上游 HTTP 客户端
internal/parser/        Clash YAML → proxy map
internal/store/         原子 JSON 持久化
internal/builder/       过滤、去重、地区分组、YAML 渲染
internal/health/        探测接口与 TCP 回退
internal/core/          外部 mihomo 进程：下载/升级、GEO、控制器探测
internal/gateway/       18787 代理网关：认证、配额、转发、热重启
internal/netgate/       可选透明网关：IP/网卡探测、nftables TPROXY、策略路由
internal/traffic/       SQLite 流量明细/小时聚合、站点分类
internal/region/        地区名称识别
internal/config/        CLASHREV_* 环境变量
```

ClashRev 是静态单二进制：前端通过 `go:embed` 编译进程序，YAML 使用 `gopkg.in/yaml.v3`，构建时 `CGO_ENABLED=0`。mihomo 不参与编译，首次运行按平台下载到 `data/mihomo/bin/mihomo`。

## 2. 数据模型

### Source

一个上游订阅：

```text
Kind: url | file
URL / FileName / Headers / Proxy / Enabled
RefreshPolicy: interval | daily | on_demand | manual
IntervalMinutes / DailyAt
LastFetchAt / LastSuccessAt / NextRefreshAt
ETag / LastModified
ExpiresAt / SubscriptionUserInfo
ProxyCount / Failures / LastError
```

`Kind=url` 的源通过 HTTP 拉取；每次拉取使用独立连接并在响应读完后关闭（`DisableKeepAlives`），这样转发日志的一行对应一次真实拉取，而不是一条长期空闲的 keep-alive 隧道。Source 的 URL 可能包含 token，API 会返回完整 URL 供本地编辑，但日志从不打印 URL。`Proxy` 是可选的服务端拉取代理（`http` / `https` / `socks5` / `socks5h`），只影响上游请求，不进入生成的客户端配置。`Kind=file` 的源由用户上传 Clash/Mihomo YAML 生成，URL 为空、固定 `manual`，没有 ETag/过期信息；重新上传文件时原子替换快照，不参与调度。

### Snapshot

每个源最近一次成功拉取的节点数组。与 `state.json` 分开存储：

```text
data/snapshots/<source-id>.json
```

这样修改源元数据不会重写可能很大的节点数组。拉取失败时不会覆盖旧快照，形成 last-known-good 缓存。

### Profile

一个公开输出配置：

```text
Token / Enabled / SourceIDs
Include / Exclude regex
GroupBy: region | source | protocol（可组合，按顺序生成）
GroupType: select | url-test | fallback | load-balance
CustomGroups: [{name, pattern}]（按顺序 first-match）
OnlyAlive / AllowUnverified / Sort
ClientUpdateHours
Rules
```

旧的 `GroupMode` 字段仍会被读取并自动迁移为 `GroupBy + GroupType`：`region` → 地区 + select，`region_auto` → 地区 + url-test，`global` → 空维度。迁移在服务启动加载 state 时完成，并回写规范化后的状态。

Token 为 24 字节密码学随机数，base64url 编码。Profile 不缓存最终 YAML；每次请求按当前快照和健康结果实时生成。

### Health / Event

健康结果按“节点指纹”存储，指纹为去掉显示名后的规范化 proxy map 的 SHA-256。这样源刷新后节点改名不会丢失健康缓存。

每个 Health 额外保留最近 24 次探测样本、累计成功/失败次数和最后成功时间。`SmartScore` 综合 P50/P95、抖动、近期/历史成功率与连续失败次数，用于 `sort=smart` 和 `group_type=smart` 排序。

事件是最近 200 条内存 + 持久化的操作日志。

### NodeHistory / Report

`State.NodeHistory` 以节点指纹为键记录首次/最后出现、最后成功探测、最后延迟、来源和消失时间。源刷新或文件重新导入时对比旧快照，把消失节点标记为 `disappeared_at`；源被删除时整批标记。记录保留 180 天、最多 5000 条，健康详情对消失节点保留 7 天。

`GET /api/report` 和 `clashrev doctor` 复用同一份服务层聚合：机场评分、地区延迟、近 7 天 churn、节点墓地和提醒。两者都不发起网络请求，doctor 也不会启动调度器。

### Lucky

`/sub/{token}/lucky` 不持久化额外配置：按本地日期与 token 的哈希从当前可用节点中选一个，复用 builder 生成只含该节点的临时 YAML，规则直接指向 `♻️ 自动选择`，避免继承主选择组的默认直连。普通订阅不受影响。

## 3. 拉取链路

```text
Scheduler
  └─ Source lock
      ├─ GET URL (If-None-Match / If-Modified-Since)
      ├─ 304 → 更新 last_success / next_refresh
      ├─ 2xx → parse YAML
      │    ├─ 失败 → last_error, 保留旧快照
      │    └─ 成功 → 写 snapshot 文件 → 更新 Source → 触发健康巡检
      └─ retry/backoff
```

- 条件请求使用 ETag 和 Last-Modified。
- 每个源可以使用独立的 `http` / `https` / `socks5` / `socks5h` 拉取代理；未配置时沿用进程环境代理。代理通过请求上下文传给共享 Transport，只在拉取上游时生效，不会出现在生成配置中。
- HTTP 错误、登录页、空响应、非 Clash 内容都不会覆盖快照。
- base64 包裹的 Clash YAML 会被透明解码；base64 节点 URI 列表会给出明确错误。
- 响应体有大小上限，默认 20 MiB。
- 跨主机重定向会丢弃用户自定义的认证头，避免 token 被带到第三方域名。

### 文件导入

文件源跳过 HTTP 拉取链路，直接复用 `parser.Parse` 解析上传内容，写入同一个快照文件，然后更新 `ProxyCount` 并触发健康巡检。原始文件不落盘，只有解析后的 proxy map 会被保存。

### 批量备份

`GET /api/sources/export` 将 Source 配置和 Snapshot 合并成一个 `clashrev-sources` JSON 文档，因此导出文件本身即可离线恢复。导入时重新校验 URL 和 proxy map，按 URL 或节点快照哈希去重；URL 源恢复后仍会走一次后台拉取，文件源则直接使用备份中的快照。

### 调度

`SchedulerInterval` 默认 15 秒，扫描 `NextRefreshAt <= now` 的 `interval/daily` 源。实际拉取由 `RefreshConcurrency` 限流，每个源另有独立互斥锁，手动刷新与后台刷新不会重叠；重复触发会立即得到 `409`，控制台通过 `SourceView.Refreshing` 显示“刷新中”并禁用按钮，而不是排队。

失败后：

- `interval`：2、4、8、16、30 分钟退避。
- `daily`：10 分钟后重试，成功后回到每日时间表。
- 过期源：自动调度暂停，手动强制刷新仍可执行。

## 4. 健康探测

探测默认走外部 mihomo 的控制器，TCP 只作为回退：

```text
candidate{ fingerprint, proxy map }
  ├─ 内核运行中且有对应代理名 → GET /proxies/{name}/delay
  │    ├─ 200 + delay → alive + 真实延迟 (method=mihomo)
  │    └─ 404/不可达 → TCP connect（method=tcp）
  └─ 内核未运行 → TCP connect
```

- 所有源节点都会写入内核配置：当前输出配置的节点保留原名，其他源节点使用 `__probe_<fingerprint>` 别名，仅用于检测，不被策略组引用。
- 真实检测使用 `CLASHREV_CORE_TEST_URL`（默认 `https://www.gstatic.com/generate_204`，使每次探测覆盖真实 TLS 握手）和 `CLASHREV_CORE_TEST_TIMEOUT`。无法访问该 HTTPS 地址或必须跳过证书校验的环境，可显式设置回 `http://www.gstatic.com/generate_204`。
- 每个节点每轮按 `CLASHREV_CORE_TEST_SAMPLES`（默认 3，范围 1–8）做小并发多次探测，统计失败次数与 HTTPS/TLS 路径失败次数，写入 Health 样本与累计计数；智能评分会对偶发握手失败/连接重置显著降权。mihomo 的 `/delay` 控制器只能返回成功延迟或失败，无法区分具体 TLS 错误类型，因此 HTTPS 探测中的失败尝试统一计入 TLS 路径失败。
- 并发上限 `CLASHREV_CORE_CONCURRENCY`（默认 16）。
- 真实检测覆盖 Hysteria2/TUIC/WireGuard 等 UDP-only 协议。
- 结果写入 `state.Health[fingerprint]`，并用 `method` 区分真实检测与 TCP 回退。
- 完整探测配置启动前会用 `mihomo -t` 校验；校验失败时回退为只包含当前输出配置的内核配置。
- 真实检测仍受测试 URL 可达性、节点限速和瞬时波动影响。

## 4.1 透明网关模式（可选）

网关设置持久化在 `state.Gateway`（`state.json`）；`CLASHREV_GATEWAY_*` 只在首次启动时作为默认值。控制台保存设置时，服务会更新 mihomo 的 TPROXY/DNS 配置，并由 `netgate.Manager.Update` 停止旧规则、解析新 IP/网卡后重新安装。

`internal/netgate` 负责主机侧的数据面：

- 解析网关 IPv4：优先 `CLASHREV_GATEWAY_IP`，否则按 `CLASHREV_GATEWAY_INTERFACE`/默认路由网卡选择私有地址；DHCP 地址可用，但建议静态保留。
- 开启 `net.ipv4.ip_forward`（停止时恢复），安装独立的 `inet clashrev` nftables 表：
  - `prerouting`（mangle）：跳过本机地址、53 端口和私网目标，其余 TCP/UDP `tproxy to :18785` 并打 mark；只有显式开启「强制拒绝 QUIC」时才在 TPROXY 之前 `reject` 入口网卡转发的 UDP/443；
  - `dns_redirect`（dstnat）：把入口网卡的 53 端口重定向到 mihomo DNS `:1053`；
  - `postrouting`（srcnat）：只对公网目标做 masquerade；所有链 `policy accept`。
- 添加 `fwmark 0x1 -> table 100` 的 `ip rule` 和 `local 0.0.0.0/0 dev lo table 100`，让 TPROXY 包落到本机。
- 需要 root 或 `CAP_NET_ADMIN`；失败只影响网关状态，不影响显式代理。

mihomo 侧在网关模式下改为：`allow-lan=true`、`bind-address=0.0.0.0`，并用 `listeners` 把内部 mixed 端口固定到 `127.0.0.1:18786`；`dns` 监听 `0.0.0.0:1053`，使用 fake-ip。

- `mode=tproxy`：设置 `tproxy-port=18785`，由 nftables TPROXY + `fwmark`/`table 100` 接管 TCP/UDP；
- `mode=tun`：设置 `tun.enable=true`、`stack`、`device`、`auto-route`、`auto-detect-interface`，`tproxy-port=0`，由 mihomo TUN 接管 TCP/UDP；只有显式开启 `BlockQUIC` 时才额外安装 `forward` 链拒绝入口网卡转发的 UDP/443；nftables 只保留 DNS 重定向与主机自身出站的源地址伪装（`oifname != <tun>`），转发进 TUN 的客户端流量不做 NAT，mihomo 因此能拿到真实源 IP；不再安装 TPROXY 和策略路由。
- 只接管 IPv4。入口网卡检测到全局/ULA IPv6 时，`netgate.Status.IPv6` 会返回这些地址并由报告提示绕过风险；开启 `IPv6Block` 后追加 `table ip6 clashrev`，在 `forward` 链丢弃入口网卡转发的 IPv6（`fe80::/10`、`ff00::/8` 放行），让客户端回落到 IPv4。

网关关闭时保持原来的 `mixed-port=18786` + 回环绑定。

透明流量不经过 18787 网关，因此 `internal/service/gateway_monitor.go` 轮询 mihomo `/connections`：

- 过滤 loopback 和本机网关 IP，避免把 18787 的回环上游连接重复统计；
- 首次观察到连接时生成 `gateway.LogEntry`（来源“网关”，状态 `active`）写入内存日志，之后每次轮询原地更新目标、字节与耗时；连接从列表消失后改为最终状态 `ok`，此时才写入 `traffic.Store`；
- 每秒按连接字节增量累计上下行和连接数，合并到本地代理页的曲线；
- 首次观察到连接时用 `internal/device` 把源地址解析成 MAC / 主机名：邻居表（`/proc/net/arp`）按 IP 反查，缺失时发一个 UDP 包触发内核 ARP；主机名优先取本机 dnsmasq 租约，其次反向 DNS；跨网段客户端只标记 `wan`，不伪造 MAC；
- 内存日志最多保留 1000 条，进行中的连接也会显示；持久化明细仍在连接关闭后写入，避免一条连接产生多行。实时曲线仍按秒更新。显式 18787 代理同样在连接建立时写入 `active` 行，关闭时原地更新，因此两种来源的日志结构一致。
- mihomo 的 `chains` 从内到外排列：首跳是真实出口节点，末尾是规则命中的最外层策略组。日志据此拆分 `node` / `group` 并拼出 `chain`；显式代理解析出的分组与节点会回写到内存日志行，避免页面刷新后只剩空白节点，界面按完整链路显示为“分组 → … → 节点”，多级策略组也会完整保留。
- 显式代理在转发前会读取上游 mihomo 的 `CONNECT` / SOCKS5 握手响应，默认最多等待 15 秒（`gateway.Options.HandshakeTimeout`）。超时、非 2xx 或握手阶段断开都会把同一行标记为 `upstream_error` 并写入具体原因，同时向客户端返回 502/504，避免死节点让客户端和“进行中”记录无限等待。

## 4.2 外部内核与代理网关

- `internal/core.Manager` 管理 mihomo 子进程：写入 `data/mihomo/config.yaml`，注入 `mixed-port=18786`、`bind-address=127.0.0.1`、随机控制器端口和 secret。
- `internal/gateway.Server` 独占公开端口 `18787`，认证并统计流量后转发到 `127.0.0.1:18786`。内核重启/升级不会解绑公开端口，新连接在内核恢复后继续。
- 控制台端口（默认 `8787`）与代理端口（默认 `18787`，可在 `18787-18797` 间切换）相互独立；mihomo 内部端口默认 `18786` 仅监听回环。
- 选择 `CLASHREV_CORE_PROFILE` 指定的配置；为空时使用第一个启用的输出配置。
- 内核启用 `profile.store-selected`：策略组的手动选择写入 `data/mihomo/cache.db`，订阅刷新、网关设置、版本升级或 GEO 更新触发内核重启后自动恢复，不会回落到首个成员（`🏠 本地网络`）。
- 配置变化、订阅刷新、GEO 更新完成后通过控制器 `PUT /configs` 热重载；失败则重启内核进程。
- 代理账号存储在 `state.json`，密码为加盐 SHA-256；网关按连接双向字节累计配额，账号停用/配额用尽/删除时断开现有连接。
- 出口订阅、路由模式和公开端口持久化在 `state.Proxy`，修改后热重载内核；端口切换先绑定新监听再关闭旧监听。
- 网关维护最近 180 秒的每秒上下行/连接数采样，以及最近 1000 条连接日志；日志只记录目标 `host:port`、用户、客户端、状态、字节和耗时，不记录凭据或 URL 查询。
- 版本升级：查询 GitHub Release → 选择平台资产 → 下载 → 校验 SHA256 → `mihomo -v` 自检 → 停止旧进程 → 替换二进制 → 启动 → 失败回滚。
- GEO 文件位于 `data/mihomo/`，下载到临时文件并做基本格式校验后原子替换，随后热重启内核。
- 旧版本二进制保留为 `data/mihomo/bin/mihomo.bak`，便于人工回滚。

## 5. 配置生成

```text
snapshots (all selected sources)
   │  include/exclude regex
   │  fingerprint dedupe
   │  unique names (strategies / builtins / region groups reserved)
   ▼
Collection
   │  attach health
   │  OnlyAlive / AllowUnverified
   ▼
selected nodes
   │  sort by latency or name
   ▼
groups + rules
   ▼
YAML (unicode emoji restored)
```

分组：

- 始终生成 `🚀 节点选择`、`🏠 本地网络`、`♻️ 自动选择`、`🔯 故障转移` 四个基础组。
- `group_by` 中的每个维度各生成一组子组：`region` 按国家/地区、`source` 按订阅源（`📦 来源名`）、`protocol` 按节点协议（`🧩 协议名`）。来源维度会保留上游订阅的 `proxy-groups` 配置，并让 `📦 来源名` 作为外层入口；没有上游分组时外层组直接列出节点。
- `group_type` 决定子组类型：`select` / `url-test` / `fallback` / `load-balance`。测速类组使用统一测试地址、300 秒间隔并开启 lazy。
- `custom_groups` 是叠加组：按顺序用正则匹配节点名，first-match 决定节点进入哪个自定义组；未命中任何节点的自定义组会被跳过并产生警告。
- 多个维度同时启用时，同一节点可以出现在多个子组中；主选择组会依次列出所有生成的子组。
- `group_by: []`（旧 `global`）只生成基础组，即单节点池。

所有生成的组名都会过滤逗号与换行并按需追加序号，避免与节点名或其他组重名——Clash 的规则目标无法正确表达包含逗号的组名。

`🏠 本地网络` 组只包含 `DIRECT`，内置的 `DOMAIN-SUFFIX,local/lan/home.arpa/internal/localdomain`、私有 IPv4 CIDR、IPv6 ULA/link-local 规则都指向它，确保本地流量不会因为主选择组切换而误走代理。主选择组 `🚀 节点选择` 的默认项是 `🏠 本地网络`，因此新导入的配置默认直连，避免在用户未确认时静默代理全部流量。

`DST-PORT,22` 默认也指向 `🏠 本地网络`。很多机场节点阻断出站 TCP 22，SSH 走代理会直接连接失败；需要 SSH over proxy 的用户可以用自定义规则覆盖。内置规则先匹配 `GEOSITE,cn,DIRECT`，再保留 `GEOIP,CN,DIRECT`：域名可判定的国内站点不会因为 GeoIP 把国内 CDN/anycast 地址判成海外而被绕去代理，只有纯 IP 流量才落到 GeoIP。

地区组节点按延迟升序排列；Clash 的 `select` 组默认选第一项，因此默认节点是该地区延迟最低的节点。

空结果不会返回 503，而是生成一个仅含 `DIRECT` 与本地网络组的合法兜底配置并附带警告，避免客户端因为 503 清空 profile。

### 规则实验室

`POST /api/profiles/{id}/simulate` 复用同一套 `Collect → ApplyHealth → Build → buildGroups/buildRules` 链路，只对生成后的规则和策略组做离线解释：

- 解析 `类型,载荷,目标[,选项]`，支持域名、IP-CIDR、端口、网络类型等可离线判定的规则。
- 按规则的书写顺序逐条匹配，命中后记录序号和原文。
- 从命中目标开始递归解析策略组：`select` 取第一项，`url-test` 取健康缓存中延迟最低的存活成员，`fallback` 取第一个可用成员，`load-balance` 只返回成员列表。
- GeoIP、GeoSite、规则集、进程名、逻辑组合等无法离线判定的规则标记为 `skipped`，不猜测结果；域名输入不会触发 DNS 解析。

## 6. 并发与一致性

- `Service.mu` 保护 state、snapshots、served 时间。
- 网络请求、文件写入和探测不在全局锁内执行。
- 每个 source 有独立锁，避免同一源并发拉取。
- 健康探测使用容量为 1 的信号量，后台巡检和按需探测不会同时写健康缓存。
- 状态写入使用临时文件 + fsync + rename，避免半写文件。
- 生成订阅时先复制 state 快照，避免长时间持锁。

## 7. 安全边界

- 默认回环监听。
- 回环监听时管理 API 的 token 可选；非回环监听时强制要求 token，否则拒绝启动；订阅端点为 capability URL。
- CSP、X-Frame-Options、nosniff、no-referrer。
- 日志隐藏订阅 token 和查询参数。
- 数据目录和文件权限收紧。
- 拉取代理 URL 可能包含账号密码，和订阅 token 一样只写入 `0600` 的 `state.json` 与备份文件，不写入日志。
- 不内置 TLS，公网部署依赖反向代理。
- 单用户本地应用，不做多租户隔离。

## 8. 可扩展点

- 增加带宽、流媒体/AI 解锁等主动探测（当前只测真实连通性）。
- 增加内核日志面板与连接级明细（当前只保留最近进程输出）。
- 增加多内核实例隔离与按账号限速/并发限制。
- 增加 provider 格式解析。
- 增加 SQLite 后端（替换 store 即可）。
- 增加 Prometheus 指标。
- 增加多用户与 per-token ACL。
