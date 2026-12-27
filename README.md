# ClashRev

[![CI](https://github.com/xc9788/clashRev/actions/workflows/ci.yml/badge.svg)](https://github.com/xc9788/clashRev/actions/workflows/ci.yml)
[![Docker Pulls](https://img.shields.io/docker/pulls/cx9788/clashrev)](https://hub.docker.com/r/cx9788/clashrev)
[![Go](https://img.shields.io/badge/Go-1.25+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License](https://img.shields.io/badge/license-MIT-46e3b1)](LICENSE)

> 本地优先的 Clash 订阅编排器。把多个带 token 的 Clash 订阅聚合成一条稳定地址，只输出存活节点，并按国家/地区自动分组。

ClashRev 是一个 **纯 Go、单二进制、可本地部署** 的订阅转换前后端。mihomo 作为**受管外部进程**运行：ClashRev 负责下载、校验、启动、热重启和版本升级，不再把内核静态链接进自身。你给 ClashRev 一个或多个 Clash YAML 订阅地址，它负责拉取、缓存、真实协议检测、去重、筛选和分组，最后提供一个可以长期导入 Clash / Mihomo / Stash 的固定订阅地址；同时在 `18787` 端口提供一个带账号配额的可选认证混合代理（控制台仍是 `8787`）。

控制台、订阅转换、体检报告、规则实验室、三维节点地球仪与本地代理监控都在同一个嵌入式前端里，不需要 Node.js 或额外构建步骤。

界面、刷新策略、过期提醒、节点矩阵和 API 均为本项目原生实现。地区别名与分组命名参考了 [cutethotw/ClashRule](https://github.com/cutethotw/ClashRule) 与 [liandu2024/clash](https://github.com/liandu2024/clash) 的使用习惯。

![ClashRev dashboard](docs/screenshot.png)

## 功能

- **多订阅聚合**：一个输出配置可选择一个或多个上游订阅。
- **两种接入方式**：既可以直接粘贴带 token 的 Clash 订阅地址，也可以上传本地 Clash / Mihomo YAML 订阅文件（含 base64 包裹的 YAML）；文件源作为手动快照保存，可随时重新导入。
- **批量迁移与备份**：一键导出全部订阅源到一个 JSON 文件，再在新实例一键恢复；URL 源和文件源都会写入同一个备份文件，文件源包含完整节点快照。
- **稳定输出地址**：每个输出配置拥有独立的 `/sub/<token>`，token 可随时轮换，客户端地址不变（除非主动轮换）。
- **配置预览**：无需导入客户端，直接在控制台查看策略组、节点摘要和完整 YAML；支持复制 YAML、下载文件核对，并可在预览里新增或复制分组。
- **拉取策略**：固定间隔、每日定时、按需刷新、仅手动。
- **按源设置拉取代理**：可为单个或批量导入的订阅地址设置 `http` / `https` / `socks5` / `socks5h` 代理，仅影响 ClashRev 拉取上游，不写入客户端配置。
- **订阅过期跟踪**：解析 `Subscription-Userinfo` 的 `expire` 与流量信息；过期后暂停自动拉取，并允许手动强制刷新。
- **断点续传式缓存**：使用 `ETag` / `If-Modified-Since` 条件请求；上游临时故障时保留最近一次成功快照。
- **真实协议检测**：节点默认交给外部 mihomo 的 outbound 实现，通过真实代理请求测试 URL，验证握手、认证和出口链路，而不只是 TCP 端口可达；不支持的协议自动回退 TCP 并在结果中标注。
- **UDP 协议可验证**：Hysteria / Hysteria2 / TUIC / WireGuard 等 TCP 探测无法判断的节点，现在可以通过内核控制器真实测速；仅 mihomo 也不支持的协议才标记为“未验证”。
- **本地/局域网混合代理**：公开端口 `18787` 由 ClashRev 网关持有，转发到仅监听回环的 mihomo `18786`；浏览器、终端或局域网设备可把 HTTP/SOCKS5 代理指向它。
- **本地代理自定义分流**：规则模式下可维护「域名 / IP[:端口] → 节点或策略组」的本地分流表，优先级高于内置规则；目标留空默认 `DIRECT`。只影响本地代理，不改写 `/sub/<token>` 输出订阅。
- **透明网关模式**：在 Linux 主机上自动或固定局域网 IP，支持 **TPROXY**（nftables，TCP+UDP）和 **TUN**（mihomo，TCP/UDP）两种模式；客户端零配置，透明连接会进入转发日志和流量记录。QUIC/HTTP3 由自动生成的「📡 UDP 节点」组补偿，只经声明支持 UDP 的节点转发；确实没有 UDP 节点时才拒绝 QUIC 让浏览器回落 TCP，避免人机验证、CDN 等 HTTP/3 资源经代理黑洞加载不出来。默认只做重定向 / DNS / 主机自身出站的源地址伪装，转发进 TUN 的客户端流量保留真实源 IP，nftables 链策略为 accept，不安装限制性防火墙。
- **代理用户与配额**：支持后台添加/停用账号、设置流量配额和到期时间；认证、配额、账号变更立即生效，无需重启代理。密码只保存加盐哈希。
- **内核热版本升级**：界面检测到新版本后可下载对应平台二进制、校验 SHA256、原子替换并重启内核；公开代理端口保持监听，升级失败自动回滚旧二进制。
- **GEO 数据管理**：GeoIP / GeoSite / ASN 文件支持状态查看、远程大小比对和在线更新，镜像地址可替换；更新后内核热重启加载新数据。
- **按地区分组**：按节点名称中的国旗、ISO 代码、中文/英文国家与城市名识别地区。
- **地区组默认最快节点**：每个国家/地区内按延迟排序，组内第一个节点即客户端默认节点。
- **节点筛选**：包含/排除正则、跨源去重、名称冲突自动重命名。
- **节点质量历史**：每个节点保留最近 24 次探测样本，计算成功率、P50/P95 延迟和抖动，节点矩阵会用迷你曲线展示趋势。
- **智能选路**：支持 `sort: smart` 和 `group_type: smart`，按稳定性与延迟综合评分排序；智能组底层使用 fallback，第一项优先、失效后自动落到下一项。
- **体检报告 / 机场排行榜**：按存活率、稳定性、中位延迟、新鲜度和失败次数给每个订阅源打分，生成综合评分、地区分布和可行动提醒。
- **节点墓地与换血追踪**：记录从订阅中消失的节点、首次/最后出现时间、最后延迟和存活天数，并统计近 7 天新增/消失数量。
- **三维节点地球仪**：离线内置 Natural Earth 110m 176 国矢量轮廓（`web/worldCountries.json`，已处理 180° 国际日期变更线防拉丝），在 Canvas 上按正射投影实时渲染可自由拖拽旋转的三维地球，支持滚轮/双指缩放、缩放按钮与视角复位；按国家/地区聚合全部物理节点，以平均延迟着色并绘制呼吸脉冲光点，本地和有节点的地区显示中文名称；点击国家/光点后通过后端国内 IP 出口识别本地锚点（失败时回退浏览器时区），绘制本地连线、目标光环与线路平均延迟徽标，同时高亮目标国家、强化国家边界分隔感；支持地区胶囊即时筛选、订阅源与健康状态筛选、多维排序，以及「重新检测全部 / 检测当前筛选」的流式并发检测；地球仪原生适配浅色/深色主题。
- **今日幸运节点**：每天按本地时区从可用节点中确定性抽取一个，生成独立的 `/sub/<token>/lucky` 临时订阅。
- **终端体检**：`clashrev doctor` 不需要启动 HTTP 服务，输出彩色体检报告；支持 `-json` 和 `-strict`，适合放进 crontab。
- **可组合分组维度**：按国家/地区、订阅来源、节点协议任意组合，每个维度独立生成策略组；组内可选 `select` / `url-test` / `fallback` / `load-balance` / `smart`。
- **自定义正则分组**：按 `名称, 正则` 顺序匹配节点名，生成流媒体、AI 等叠加组，无法覆盖的长尾需求不必再改代码。
- **可视化手动分组**：在预览里新增分组或复制已有分组，用关键字、排除词、正则、地区、协议、订阅源组合规则并勾选微调节点；规则在每次刷新订阅时重新匹配，新节点满足条件会自动加入。
- **规则实验室**：输入域名、IP 或 URL 与端口，离线模拟命中哪条规则、落到哪个策略组、最终走哪个节点；依赖 DNS、GeoIP、GeoSite、规则集或进程信息的规则会明确标记为“无法离线判定”。
- **单节点池**：不选择任何维度时只生成全局自动选择与故障转移组。
- **本地网络组**：自动生成只包含 `DIRECT` 的 `🏠 本地网络` 选择组，局域网、私有地址和 SSH 默认直连，不会被代理选择影响。
- **默认本地网络**：主选择组 `🚀 节点选择` 默认指向 `🏠 本地网络`，新导入的配置不会静默接管全部流量；需要代理时切换到自动选择或地区组。
- **规则输出**：内置局域网/本地域名直连、SSH（TCP 22）默认直连、`GEOSITE,cn` / 中国 GEOIP 直连，并在 `MATCH` 前追加 QUIC（UDP 443/8443）到「📡 UDP 节点」组的补偿规则（没有 UDP 节点时改为 `REJECT` 回落 TCP）；支持自定义规则。
- **本地管理界面**：中文暗色控制台，内置总览、订阅源、输出订阅、本地代理、节点健康、体检报告六个页面；前端随二进制嵌入，无需构建工具。
- **安全默认值**：控制台裸机默认只监听 `127.0.0.1`；代理默认开放到局域网但认证可选，可按需收紧。数据文件权限 `0600`，订阅 URL 不写入日志。

## 快速开始

要求：Go 1.25+。官方 Docker 镜像已内置 mihomo，离线也能启动；裸机运行首次启动会从 GitHub Releases 下载，离线时可用 `CLASHREV_MIHOMO_BIN` 指定已有二进制。国内构建可设置 `GOPROXY=https://goproxy.cn,direct`；下载 mihomo 也可配置镜像。

```bash
git clone <this-repo> clashRev
cd clashRev
make build
./bin/clashrev
```

打开 <http://127.0.0.1:8787>，然后：

1. 添加订阅源：粘贴机场提供的 **Clash / Mihomo YAML** 地址，或直接导入已下载的订阅文件。如果订阅地址需要经由本地代理访问，在“高级”里填写拉取代理。
2. 等待首次拉取和健康检测完成（页面自动刷新）。
3. 创建输出订阅，选择源与分组方式。
4. 复制 `/sub/<token>` 地址，导入 Clash Verge / Mihomo / Stash / OpenClash。
5. 可选：浏览器/终端代理指向 `http://127.0.0.1:18787`；局域网设备使用 `http://<局域网IP>:18787`。控制台仍在 `8787`。

也可以直接运行：

```bash
go run -mod=mod ./cmd/clashrev
```

启动时会自动读取工作目录下的 `.env`：

- 只加载 `CLASHREV_*` 变量；
- 已存在的进程环境变量优先，不会被 `.env` 覆盖；
- `.env` 已在 `.gitignore` 中忽略，适合存放本地监听地址和管理令牌。

因此 GoLand / IDE 直接运行 `./cmd/clashrev` 即可，不必在 Run Configuration 里逐条填写环境变量。若机器上没有 `make`，可以直接构建：

```bash
go build -mod=mod -o bin/clashrev ./cmd/clashrev
```

命令行参数可覆盖监听地址和数据目录：

```bash
CLASHREV_ADMIN_TOKEN='change-me' ./bin/clashrev -addr 0.0.0.0:8787 -data-dir /var/lib/clashrev
./bin/clashrev -version
./bin/clashrev doctor            # 一次性终端体检
./bin/clashrev doctor -strict    # 有严重问题时返回非零退出码
./bin/clashrev doctor -json      # 机器可读报告
```

### Docker

已发布 `linux/amd64` / `linux/arm64` 多架构镜像，`latest` 跟随 `main` 分支自动更新（发布前会先跑单元测试）：

```bash
docker pull cx9788/clashrev:latest
docker compose up -d
# 打开 http://127.0.0.1:8787
```

需要固定版本时使用语义化标签（如 `0.1`、`0.1.0`），这类标签只在推送 `v*` 标签时产出。已部署的机器更新到最新：

```bash
docker compose pull && docker compose up -d
```

需要本地改代码时仍可自行构建：`docker compose up -d --build`。

Compose 部署时配置由 `environment:` 注入；镜像内没有 `.env`，所以自动加载 `.env` 不会影响容器。宿主机 `.env` 只用于 Compose 变量插值，并且已被 `.dockerignore` 排除，不会进入 Docker 构建上下文。

默认镜像以 UID `10001` 运行，适合显式代理；启用透明网关时需要 `network_mode: host` 或 macvlan、`cap_add: [NET_ADMIN, NET_RAW]`、`user: "0:0"`（或等价的 capability 配置），并允许容器写 `/proc/sys/net/ipv4/ip_forward`。使用 TUN 模式时还必须映射 `/dev/net/tun`。默认 compose 不启用网关模式。

Compose 默认使用名为 `clashrev-data` 的数据卷，把面板端口发布到宿主机 `8787`，并发布完整的 `18787-18797` 代理端口段。`8787` 是控制台，`18787-18797` 是可在控制台连续切换的代理；mihomo 的内部混合端口 `18786` 只监听容器回环，不对外发布。官方镜像已内置 mihomo，首次启动会把只读种子复制到数据卷，因此无外网也能启动；后续在控制台升级内核时才需要外网，离线升级可挂载新二进制并设置 `CLASHREV_MIHOMO_BIN`。构建镜像时可用 `--build-arg MIHOMO_VERSION=v1.19.34` 固定内置版本。

```bash
# Compose 强制要求管理令牌；没有它不会启动
CLASHREV_ADMIN_TOKEN='change-me' docker compose up -d
# 本机浏览器/终端代理：http://127.0.0.1:18787
# 局域网设备代理：http://<宿主机局域网IP>:18787
```

## 控制台导览

| 页面 | 主要能力 |
| --- | --- |
| 总览 | 订阅源与节点健康概况、地区覆盖、最近操作动态，以及添加源/创建输出/体检的快捷入口。 |
| 订阅源 | URL 源与本地文件源列表、刷新/检测/编辑/删除、批量导入和全量备份导出；显示到期时间、剩余流量、拉取代理和最近错误。 |
| 输出订阅 | 创建/编辑/删除配置，复制或轮换 `/sub/<token>`，刷新引用源，打开幸运节点，进入配置预览。 |
| 本地代理 | 二级菜单分为概览、透明网关、转发日志、流量记录、账号与策略；选择出口订阅、热切换规则/全局/直连、连续切换 `18787-18797` 端口，并在规则模式下维护域名/IP[:端口] 的本地分流表；管理配额账号、策略组和整组测速；透明网关与显式代理的日志和流量统一展示。 |
| 节点健康 | 可拖拽旋转、缩放的三维节点地球仪，本地与节点地区中文标注，点击国家显示本地连线、目标光环和平均延迟徽标，状态/来源/地区筛选、质量排序、最近 24 次探测趋势，以及针对当前筛选的流式并发检测。 |
| 体检报告 | 综合评分与等级、机场排行榜、输出订阅状态、地区分布、节点墓地和可行动提醒。 |

总览、订阅源和输出订阅使用 `/api/bootstrap` 的同一份快照渲染；节点健康、体检报告和本地代理按需读取各自的专用接口。刷新和检测在后台进行，完成后页面会自动更新，不需要手动刷新浏览器。前端不引用任何 CDN，图标和地图轮廓随程序提供，字体使用系统字体回退。

## 终端体检

`doctor` 不启动 HTTP 服务，直接读取当前 `CLASHREV_DATA_DIR` 的 state 和快照，输出机场排行榜、地区延迟、节点墓地和提醒：

```bash
./bin/clashrev doctor
./bin/clashrev doctor -no-color
./bin/clashrev doctor -json
./bin/clashrev doctor -strict   # 评分低于 60 或没有可用节点时退出码为 1
```

适合放进 crontab 做每日巡检；`-json` 便于接入自己的告警脚本。`-json` 报告包含订阅 token 与节点定位信息，请按敏感文件处理。

## 它是怎么工作的

```text
                          ┌────────────────────────────┐
   Clash 客户端 ──GET────▶ │  /sub/<token>              │
                          │  （公开、只读、稳定）       │
                          └─────────────┬──────────────┘
                                        │
                     ┌──────────────────▼───────────────────┐
                     │            Profile Builder           │
                     │  过滤 → 去重 → 健康筛选 → 地区分组   │
                     └───────▲──────────────────────▲───────┘
                             │                      │
              ┌──────────────┴────────┐   ┌─────────┴──────────┐
              │  Source Snapshots    │   │  Health Cache      │
              │  data/snapshots/*.json│  │  state.json        │
              └──────────────▲────────┘   └─────────▲──────────┘
                             │                      │
   定时/按需 ┌───────────────┴────────┐    ┌────────┴────────────┐
            │ Scheduler + Fetcher    │    │ mihomo Prober       │
            │ ETag / retry / expiry  │    │ + TCP fallback      │
            └───────────────▲────────┘    └──────────▲──────────┘
                            │                        │
                 一个或多个 Clash 订阅 URL    本地/局域网代理 :18787
```

- `data/state.json` 保存源、输出配置、健康缓存和事件；权限 `0600`。
- `data/snapshots/<source-id>.json` 保存每个源最近一次成功拉取的节点；权限 `0600`。
- 上游拉取失败不会清空输出；客户端仍然拿到上一次成功快照中存活的节点。
- 生成订阅时会检查健康缓存是否过期，必要时在等待预算内做一次增量探测。

更详细的设计说明见 [docs/architecture.md](docs/architecture.md)。

## 刷新策略

| 策略 | 行为 |
| --- | --- |
| `interval` 固定间隔 | 每 N 分钟拉取一次。失败后按 2/4/8/16/30 分钟退避，成功后恢复间隔。 |
| `daily` 每日定时 | 在服务端时区的 `HH:MM` 拉取；失败后 10 分钟重试。 |
| `on_demand` 按需 | 客户端读取订阅时，如果数据已超过 `interval_minutes` 则尝试刷新（受 10 秒等待预算限制）。 |
| `manual` 仅手动 | 不自动拉取，由控制台或 API 手动刷新。 |

本地文件导入的源固定为手动快照：没有上游地址，不参与定时刷新，更新节点请在编辑页重新上传文件。

所有自动策略都会：

- 使用 `ETag`/`Last-Modified` 条件请求，304 时保留快照。
- 在订阅已过期后暂停自动刷新，避免无效请求。
- 保留 `last_error`、 `last_success_at`、`next_refresh_at` 和失败次数。
- 只保存成功解析且至少包含一个有效 `proxies` 节点的结果。

### 关于订阅 token 过期

大多数机场把 token 放在订阅 URL 中。ClashRev **无法凭空续期机场 token**：token 的签发和续期由机场账户体系决定。

ClashRev 能做的是：

- 通过 `Subscription-Userinfo` 响应头解析订阅到期时间和剩余流量。
- 在界面中显示到期状态、流量和最近成功时间。
- 过期后暂停自动刷新，避免无意义请求。
- 支持“强制刷新”以便你更新 token 后立即恢复。
- 修改 URL 时会清除旧的 ETag/过期信息，并立即后台拉取。

如果机场更换了 token，请在订阅源编辑页更新 URL。

## 真实检测与本地代理

ClashRev 不再在进程内解析节点，而是把节点写入外部 mihomo 配置，通过控制器 API 做真实检测：

1. 把所有订阅节点写入内核配置；当前输出配置的节点保留原名，其他源节点使用 `__probe_` 别名；
2. 调用 `GET /proxies/{name}/delay?url=...`，由内核对该节点发起真实代理请求；
3. 只有完整走通代理链路才记为可用，延迟为真实请求耗时；
4. 内核不可达或节点不在当前配置时回退 TCP。

| 协议 | 检测方式 | 结果 |
| --- | --- | --- |
| Shadowsocks / VMess / VLESS / Trojan / SOCKS5 / HTTP / AnyTLS / SSH 等 | mihomo 真实代理请求 | 可用 / 不可用 |
| Hysteria / Hysteria2 / TUIC / WireGuard 等 UDP/QUIC 协议 | mihomo 真实代理请求 | 可用 / 不可用 |
| mihomo 也不支持的协议 | TCP 回退 | 可用（标记 `tcp`）/ 未验证 |
| 域名节点 | 内核解析 + 真实请求 | 包含 DNS 与代理握手时间 |

检测结果里的 `method` 字段会标明 `mihomo` 或 `tcp`。真实检测同样受网络波动影响：一次超时不一定代表节点永久失效，建议结合节点质量历史观察。

它仍然**不测**带宽、倍率、流媒体/AI 解锁和晚高峰稳定性；这些能力需要实际下载或解锁探测，不在当前范围内。

### 本地/局域网混合代理

只要存在启用的输出配置，ClashRev 就会把该配置的节点、策略组和规则加载进外部内核：

- **控制台端口**：`8787`（保持原有行为，裸机默认只监听 `127.0.0.1`）；
- **代理端口**：默认 `18787`，可在控制台连续切换为 `18787-18797`；由 ClashRev 网关提供 HTTP/SOCKS5 认证与配额，再转发到 `127.0.0.1:18786` 的 mihomo；
- 代理默认监听 `0.0.0.0:18787`，局域网设备可直接使用；
- 默认使用第一个启用的输出配置，可用 `CLASHREV_CORE_PROFILE=<ID 或名称>` 固定；
- **出口订阅与模式**：可在“本地代理”页选择任一启用的输出订阅作为出口，并切换 `规则 / 全局 / 直连` 三种模式；
- **自定义分流规则**：规则模式下可在“本地代理 → 概览”维护一张本地分流表，每行填写域名或 IP（可带端口），并指定一个节点、策略组或 `DIRECT`。规则会插到内核规则最前面，因此可以覆盖局域网直连、SSH 直连和 GEO 规则；目标留空默认 `DIRECT`。只作用于本地代理，不会写入 `/sub/<token>` 输出订阅，也不会随客户端订阅下发；
- **认证与配额**：在“本地代理”页添加账号，设置 `quota_gb` 和到期时间；账号变更、停用、配额降低会立即断开现有连接；
- **节点选择与测速**：规则模式下提供类似 Clash 客户端的策略组/节点选择器；`Selector` 组未手动选择时使用组内第一项，手动选择会写入 mihomo 缓存并在内核重启后恢复；支持整组节点并发测速；`URLTest`/`Fallback`/`LoadBalance` 由内核自动选择；
- **流量监控与转发日志**：实时显示上下行速率、累计流量、连接数曲线，并按来源（端口代理 / 透明网关）、用户、状态和关键字筛选每条转发连接的目标、目标协议、转发分组与实际节点、流量、耗时与错误；连接建立即写入一条“进行中”记录，关闭后原地更新为最终状态、字节与错误；HTTP `CONNECT` 与 SOCKS5 的上游握手最多等待 15 秒，节点不可用时会以“上游异常”记录“建立隧道超时”或上游返回的 HTTP 状态，不会让连接一直停在“进行中”；日志和流量明细均支持服务端分页，避免一次性拉取过多数据；同网段客户端会补充 MAC 与主机名，跨路由 / NAT 的设备标注“非本网段”且不伪造 MAC；
- **流量记录（持久化）**：逐条连接的明细保存 24 小时，按小时聚合的站点流量保存 7 天；明细记录目标协议、转发分组与实际节点并支持分页，可按客户端 IP、站点（抖音、B 站、腾讯、Google 等）筛选，站点规则内置并支持本地 JSON 与远端拉取，分类时自动合并 `data/mihomo/GeoSite.dat` 中同名分类；
- 没有托管账号且未设置 `CLASHREV_CORE_AUTH` 时，代理不要求认证；
- 如果只想本机使用，设置 `CLASHREV_CORE_ALLOW_LAN=false`、`CLASHREV_CORE_BIND_ADDRESS=127.0.0.1`；
- **持久化流量记录**：SQLite 文件位于 `data/traffic.db`，逐条明细保留 24 小时，按小时聚合保留 7 天；按客户端 IP 与站点汇总，支持抖音、B 站、腾讯、微信、Google、YouTube 等内置分类；
- **站点规则**：内置常见站点，可通过 `data/traffic-sites.json` 追加或覆盖；配置里的 `remote_url` 可指向一个同格式 JSON，服务启动后和每 24 小时（可调）拉取一次，支持 ETag；分类时会读取 `data/mihomo/GeoSite.dat` 中与站点 id 同名的分类（如 `DOUYIN`、`BILIBILI`），随现有 GEO 更新自动生效；
- 输出订阅本身仍然由 `/sub/<token>` 提供，和本地代理互不影响。

本地代理自定义分流规则的匹配写法：

| 填写示例 | 生成的 mihomo 规则 | 说明 |
| --- | --- | --- |
| `example.com` | `DOMAIN-SUFFIX,example.com,目标` | 匹配域名本身及所有子域名，任意端口 |
| `api.example.com:8443` | `AND,((DOMAIN-SUFFIX,api.example.com),(DST-PORT,8443)),目标` | 域名 + 指定端口 |
| `1.2.3.4` | `IP-CIDR,1.2.3.4/32,目标` | 单个 IPv4 地址 |
| `1.2.3.4:443` | `AND,((IP-CIDR,1.2.3.4/32),(DST-PORT,443)),目标` | IPv4 + 指定端口 |
| `10.0.0.0/8` | `IP-CIDR,10.0.0.0/8,目标` | IPv4 CIDR |
| `2001:db8::1` | `IP-CIDR6,2001:db8::1/128,目标` | 单个 IPv6 地址 |
| `[2001:db8::1]:443` | `AND,((IP-CIDR6,2001:db8::1/128),(DST-PORT,443)),目标` | IPv6 带端口需加方括号 |

目标可以填策略组、具体节点或内置的 `DIRECT` / `REJECT` / `REJECT-DROP` / `PASS`，留空按 `DIRECT` 处理。规则按从上到下的顺序匹配，同一匹配项重复添加时保留第一条。如果目标节点或分组在重建配置时不存在（例如订阅刷新后节点消失），该条规则会回退为 `DIRECT` 并在服务日志中记录原因，不会让整份内核配置校验失败。

控制台和代理是两个独立监听：修改控制台端口或反向代理不会影响 `18787`，反之亦然。内核热重启/升级期间，`18787` 监听保持；已有连接可能中断，新连接在内核恢复后继续。

### 透明网关模式（实验性）

显式代理（`18787`）需要客户端自己填代理；透明网关则让下游路由器把默认网关/DNS 指向本机，客户端不需要任何配置。

```text
主路由 / 下游路由器
   └─ 默认网关 / DNS ──▶ ClashRev 主机（固定 IP）
                            ├─ nftables TPROXY :18785 ──▶ mihomo
                            ├─ DNS 重定向 :53 ──▶ mihomo DNS :1053
                            └─ 内部 mixed 监听 127.0.0.1:18786
```

控制台“本地代理 → 透明网关”可以直接切换开关、IP、入口网卡、TPROXY/DNS 端口和防火墙模式；保存后热生效并写入 `state.json`。下面的环境变量只作为**首次启动默认值**，之后以控制台保存的持久化设置为准。

首次启用方式（也可以直接在控制台操作）：

```bash
CLASHREV_GATEWAY_ENABLED=true
# tproxy（TCP+UDP，nftables）或 tun（TCP/UDP，mihomo TUN；QUIC 走 UDP 节点组）
CLASHREV_GATEWAY_MODE=tproxy
# 可选；留空时自动选择默认路由网卡上的私有 IPv4
CLASHREV_GATEWAY_IP=192.168.1.10
# 可选；多网卡时明确指定入口网卡
CLASHREV_GATEWAY_INTERFACE=eth0
# 默认值；如端口冲突可调整
CLASHREV_GATEWAY_TPROXY_PORT=18785
CLASHREV_GATEWAY_DNS_PORT=1053
# nftables（默认）或 off（完全交给外部防火墙）
CLASHREV_GATEWAY_FIREWALL=nftables
# 仅 tun 模式使用
CLASHREV_GATEWAY_TUN_DEVICE=clashrev0
CLASHREV_GATEWAY_TUN_STACK=mixed
```

要求：

- Linux 主机；需要 root 或 `CAP_NET_ADMIN`，以及 `nft`、`ip` 命令；程序会写入 `net.ipv4.ip_forward=1`，停止时恢复原值。
- 主机通过 DHCP 获取地址也可以，程序会读取网卡上的实际 IPv4；但建议在主路由做 **DHCP 静态保留**，否则租约变化后网关地址会漂移。也可以用 `CLASHREV_GATEWAY_IP` 指定固定地址。多网卡/VPN/TUN 环境程序会优先物理私网地址并避开 docker/veth/tun/tailscale 等虚拟网卡；仍建议用 `CLASHREV_GATEWAY_INTERFACE` 明确指定入口网卡。
- 下游路由器的 WAN/默认网关指向该 IP，DNS 也指向它；下游 LAN 客户端保持 DHCP 自动获取。程序按入口网卡透明接管，不按源网段过滤；下游路由器对客户端做 NAT 时不同网段也可用。若下游路由器不做 NAT 且 LAN 与主机不同网段，需要额外添加回程路由（程序不自动添加）。
- 默认只操作专用的 `inet clashrev` 表：`prerouting` 做 TPROXY、`dns_redirect` 把 53 重定向到 mihomo DNS、`postrouting` 只对公网目标做源地址伪装（TUN 模式下跳过 TUN 设备，不伪装下游客户端）；所有链 `policy accept`，不会阻断局域网或管理流量。设置 `CLASHREV_GATEWAY_FIREWALL=off` 可完全不改防火墙（包括不写 `ip_forward`），由外部系统自行配置 TPROXY 与转发。
- **QUIC（HTTP/3）选路**。输出订阅将声明支持 UDP 的节点放入 `📡 UDP 节点` 组。优先应用自定义和直连规则，然后将 UDP/443、8443 转给该组。有代理但没有 UDP 节点时，使用 `REJECT` 让客户端回落 TCP。「强制拒绝 QUIC」会在入口网卡拒绝转发的 UDP/443，暂停网关探测。
- **候选排序**。在规则模式、默认 `MATCH` 目标和自动 UDP 分组下，关闭「强制拒绝 QUIC」后，网关从当前自动策略组中筛选可用的 UDP 节点。排序参考 mihomo 最近 15 分钟内最多 5 次健康检查的中位延迟、慢请求、失败次数和原策略组顺序。双协议验证失败的候选降权 5 分钟，手动固定的主节点、自定义规则和直连规则优先。
- **优选共用出口**。每轮最多测试 6 个候选，找到两个合格节点后提前结束。候选经 TCP 和 QUIC 访问 Cloudflare，首轮双协议成功后补测到 3 次，每种协议至少成功 2 次才合格。优先选择总成功次数较多的节点，次数相同时比较较慢协议的中位耗时。已有共用出口优先复测，同等可靠的备选需快过 15% 才会替换它。未选出共用出口时，TCP 继续使用原主策略，QUIC 使用可用的 UDP 出口，自动策略组在下一轮重新尝试。
- **按站点选择协议**。通过共用节点向 `www.cloudflare.com`、`www.google.com`、`www.youtube.com` 分别发起 3 组 HTTPS 与 HTTP/3 HEAD 请求，单次超时 3 秒。Cloudflare 优先允许 QUIC。Google 和 YouTube 各自比较成功次数和耗时中位数。TCP 稳定且 HTTP/3 成功次数较少，或成功次数相同但 HTTP/3 同时慢过 15% 和 30 毫秒时，网关拒绝对应站点的 UDP/443，促使客户端回落 TCP。恢复时采用 5% 和 10 毫秒的较小阈值，减少频繁切换。YouTube 策略覆盖 `youtube.com`、`youtu.be`、`googlevideo.com` 和 `ytimg.com`。控制台「本地代理 → 透明网关」显示每站实测和决策。网关约每 30 秒检查主出口，成功结果最多复用 3 分钟。
- **DNS 缓存**。开启透明网关后，mihomo 把 fake-ip 和域名的映射保存在 `cache.db`，重启后可继续识别下级路由器和终端缓存的地址。
- **IPv6 与透明网关**：ClashRev 只接管 IPv4。入口网卡存在全局/ULA IPv6 时，控制台和体检报告会提示“IPv6 会绕过网关”；勾选「阻断局域网 IPv6」（或设置 `CLASHREV_GATEWAY_IPV6_BLOCK=true`）会额外安装 `table ip6 clashrev`，丢弃该网卡转发的 IPv6（链路本地/组播放行），让支持 AAAA 的国内站点回落到 IPv4 经网关转发。该 ip6 表单独下发，容器或内核不支持 IPv6 netfilter 时只告警，不会回滚 IPv4 转发规则。该开关默认关闭，只影响经本机转发的流量，不影响本机自身 IPv6。
- 网关模式启用且未显式设置 `CLASHREV_ADDR` 时，控制台默认监听 `0.0.0.0:8787`，因此 `http://<网关IP>:8787` 和本机 `http://127.0.0.1:8787` 都可访问；非回环监听仍强制要求 `CLASHREV_ADMIN_TOKEN`。如果 `.env` 里显式写了 `CLASHREV_ADDR=127.0.0.1:8787`，需要改成 `0.0.0.0:8787` 或具体网关 IP，否则只能本机访问。
- 控制台“本地代理 → 透明网关”会显示解析到的 IP、网卡/网段、TPROXY/DNS 端口、防火墙状态和错误；“转发日志”中来源为“网关”的记录就是透明流量，连接建立后即出现并标记“进行中”，关闭后更新为最终状态；显式代理连接同理（来源“代理”）。实时曲线按秒更新；“流量记录”只在连接关闭后落持久化明细，避免进行中的连接重复累计。

### TUN 模式（推荐 Docker / macvlan）

如果 TPROXY 在容器或 macvlan 环境下 assign 失败，可以在控制台把“网关模式”切到 **TUN**，或设置：

```bash
CLASHREV_GATEWAY_MODE=tun
CLASHREV_GATEWAY_TUN_DEVICE=clashrev0
CLASHREV_GATEWAY_TUN_STACK=mixed
```

TUN 模式的特点：

- mihomo 自己创建 TUN 接口，原 TCP/UDP（以及未被拒绝的 QUIC）全部进入内核；
- 不再使用 `tproxy-port`、`mark`、`ip rule`、`table 100`，绕开 TPROXY assign；
- 仍保留 DNS 重定向到 mihomo `1053`；源地址伪装只作用于主机自身出站流量，转发进 TUN 的客户端流量保留原始源地址，因此转发日志和流量记录能看到真实客户端 IP；
- 支持 TCP、UDP。QUIC 可与 TCP 共用通过探测的节点，Google 和 YouTube 可根据站点探测结果回落 TCP。
- 转发日志会把同网段客户端解析为 IP + MAC + 主机名（MAC 来自本机邻居表，主机名来自本机 dnsmasq 租约或反向 DNS）；经下游路由器 NAT 的设备只能看到路由器地址，MAC 不可见；
- 需要 `/dev/net/tun`、root 或 `CAP_NET_ADMIN`。

Docker 必须加：

```yaml
    devices:
      - /dev/net/tun:/dev/net/tun
    cap_add:
      - NET_ADMIN
      - NET_RAW
```

宿主机没有 `/dev/net/tun` 时先加载模块：

```bash
sudo modprobe tun
```

TUN 模式不依赖 TPROXY 的策略路由，适合飞牛/群晖等 Docker macvlan 场景；但如果容器内 TUN 仍无法创建，问题通常在 Docker 权限或 `/dev/net/tun` 未映射。

限制与注意事项：

- 当前只处理 IPv4；IPv6 流量不会被透明接管。可在控制台开启「阻断局域网 IPv6」（`CLASHREV_GATEWAY_IPV6_BLOCK=true`）把转发的 IPv6 丢弃，让客户端回落到 IPv4，或在下游路由器关闭 IPv6。
- 依赖 mihomo 的 TPROXY 与 fake-ip DNS。客户端使用 DoH/DoT 绕过 53 端口时，域名规则可能退化为 IP 规则。
- UDP/QUIC 取决于节点能力和实际网络。可在透明网关面板查看共用出口及站点回退情况。
- 下游路由器如果再 NAT 一层，会形成双 NAT；主机游戏/端口映射可能需要 DMZ 或改为旁路由网关模式。
- Docker 部署需要 `network_mode: host`、`cap_add: [NET_ADMIN, NET_RAW]`，并允许容器写 `/proc/sys/net/ipv4/ip_forward`；默认 compose 只发布显式代理端口，不启用网关模式。

### 版本与 GEO 数据

- **版本检测与升级**：界面显示当前外部 mihomo 版本；点击「检测版本」查询 GitHub Releases，发现新版本后点击「升级内核」下载、校验、替换并热重启。升级失败自动回滚旧二进制，无需重新编译 ClashRev；无外网时继续使用镜像内置/数据卷中的二进制。
- **GEO 数据**：GeoIP（MMDB）、GeoSite、ASN 文件存放在 `data/mihomo/`，界面可查看文件大小与更新时间，并支持远程大小比对和在线更新。首次启动遇到 `GEOIP`/`GEOSITE` 规则且文件缺失时会自动下载。下载和大小检测优先走本地网络；直连失败时会在内核运行时尝试本地 mihomo 混合端口，若仍失败且配置了 `HTTP_PROXY` / `HTTPS_PROXY`，再尝试环境代理，避免单一网络路径导致 GEO 永远缺失。
- 默认下载源是 `MetaCubeX/meta-rules-dat`。国内网络可通过 `CLASHREV_GEO_MMDB_URL`、`CLASHREV_GEOIP_URL`、`CLASHREV_GEOSITE_URL`、`CLASHREV_GEO_ASN_URL` 换成镜像。
- 自动更新默认开启，每 24 小时检查一次，可用 `CLASHREV_GEO_AUTO_UPDATE=false` 关闭，或用 `CLASHREV_GEO_UPDATE_INTERVAL=6h` 调整。
- GEO 更新完成后会自动重新加载内核；GeoIP/GeoSite/ASN 文件缺失或下载失败时，内核状态会显示具体错误，TCP 回退检测仍然可用。成功走过的备用路径会写入服务日志，便于排查本地网络与代理状态。

## 分组规则

新建输出配置时可以选择一个或多个分组维度：

- `国家/地区`：按节点名识别出的国家/地区分组。
- `订阅来源`：按机场/文件源分组，组名前缀 `📦`。如果上游 Clash 配置包含 `proxy-groups`，会保留这些原始策略组，并在外层增加来源组；没有上游策略组时回退为节点列表。
- `节点协议`：按 `ss` / `vmess` / `trojan` / `hysteria2` 等协议分组，组名前缀 `🧩`。

每个维度都会生成一组子组，`组内策略` 决定这些子组的类型：`select`（手动选择）、`url-test`（自动测速）、`fallback`（故障转移）、`load-balance`（负载均衡）或 `smart`（按稳定性排序的 fallback）。`smart` 评分综合 P50/P95 延迟、近期/历史成功率、抖动和连续失败次数；不选择任何维度时等价于原来的单节点池。

默认（仅选择「国家/地区」维度）会生成：

```text
🚀 节点选择   select   [🏠 本地网络, ♻️ 自动选择, 各地区组..., DIRECT]
🏠 本地网络   select   [DIRECT]
♻️ 自动选择   url-test [全部存活节点]
🔯 故障转移   fallback [全部存活节点]
🇭🇰 香港      select   [香港节点按延迟排序]
🇯🇵 日本      select   [日本节点按延迟排序]
...
```

同时选择多个维度时，同一节点可以出现在多个子组中，主选择组会依次列出所有子组。自定义分组是额外的覆盖组：每行填写 `分组名称, 正则`，按顺序 first-match 匹配节点名，未匹配到节点的组会被跳过。

在配置预览里还可以点击“新增分组”，从已有分组复制，或手动组合关键字、排除词、正则、地区、协议和订阅源来圈定节点；勾选节点可以固定加入或单独排除。这类手动分组保存为 `manual_groups`，每次生成订阅（包括订阅源刷新）都会按规则重新计算成员，新节点满足规则会自动加入，不需要重新编辑配置。

- `🏠 本地网络` 只包含 `DIRECT`，局域网与私有地址规则都指向它，确保本地流量不会误走代理；如果确实需要某个内网网段走代理，请用自定义规则单独指定。
- `🚀 节点选择` 默认选中 `🏠 本地网络`，因此新导入的配置默认直连，不会在用户未确认时把全部流量交给机场节点；需要代理时切换到 `♻️ 自动选择` 或任一子组。手动选择会写入 mihomo 缓存，订阅刷新、内核升级或 GEO 更新导致内核重启后仍会保留，不会回落到 `🏠 本地网络`。
- 内置规则会让局域网、本地域名（`.local` / `.lan` / `.home.arpa` / `.internal` / `.localdomain`）、IPv6 ULA/link-local 和 **SSH（TCP 22）** 默认走 `🏠 本地网络`。很多机场节点会阻断 22 端口，因此 SSH 默认直连；如果你确实需要 SSH 走代理，请在自定义规则里覆盖。
- 每个组内的节点按延迟从低到高排序，所以客户端默认选中的是组内延迟最低的节点。
- 国家/地区识别优先使用国旗 emoji，其次使用 ISO 代码、中文名、英文名和常见城市名。
- 同一节点在不同订阅中重复出现时，按协议/服务器/端口/凭据的规范化指纹去重。
- 节点名称冲突、与策略组同名、与 `DIRECT` 等内置名称冲突时自动重命名；组名中的逗号和换行会被清理并按需追加序号。
- 旧配置里的 `group_mode`（`region` / `region_auto` / `global`）会在服务启动时自动迁移，无需手工修改 state 文件。

自定义规则留空时使用内置规则；填写时由服务自动把 `MATCH` 放到最后。

### 配置预览与规则实验室

在输出订阅卡片点击“预览”会打开配置工作台，包含四个页签：

- **策略组**：查看每个策略组的类型、维度和成员；默认按组折叠，长列表不会一次铺满屏幕。
- **节点**：查看纳入输出的节点、地区、协议和延迟，用于确认筛选结果。
- **YAML**：只读查看完整配置，支持复制和下载核对；内容与 `/sub/<token>` 返回一致。
- **规则实验室**：输入域名、IP 或 URL 与端口，离线模拟会命中哪条规则、落到哪个策略组、最终走哪个节点。

规则实验室不发起 DNS 查询或真实连接，因此依赖 DNS 解析、GeoIP、GeoSite、规则集或进程名的规则会明确标记为“无法离线判定”，而不是给出猜测结果。预览中的“新增分组”和“复制分组”会写入 `manual_groups`，之后每次生成订阅都会重新匹配成员，详见上一节。

策略组预览会同时展示当前**没有可用节点**的自定义/手动分组（标记为“订阅中隐藏”），这些分组不会写入 `/sub/<token>` 的 YAML，但配置仍保留在 `custom_groups` / `manual_groups` 中，可以直接在预览里编辑规则或删除；规则型自定义分组和手动分组都支持编辑/删除，避免空分组从界面上消失后无法维护。

### 拉取代理

有的机场订阅地址只能经由特定网络或本地代理访问。编辑订阅源时，在“高级：拉取代理与自定义请求头”中填写：

```text
http://127.0.0.1:7890
socks5://127.0.0.1:1080
socks5h://user:password@127.0.0.1:1080
```

- 代理只用于 ClashRev 服务端拉取该订阅，不会出现在生成的 Clash 配置里。
- 留空时沿用进程环境变量 `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY`。
- 批量导入订阅地址时，可以在同一弹窗内为本次导入的所有地址统一设置代理。
- 代理地址会随订阅源一起写入 `data/state.json`（权限 `0600`），备份导出文件也会包含它；如果代理 URL 含密码，请按凭据保护备份文件。
- 如果订阅域名要求特定网络（例如机场只允许中国大陆直连），却把拉取代理指向一个无法访问该域名的节点，刷新会失败并记录“拉取代理建立隧道超时”或“拉取代理未能建立到订阅地址的隧道（上游 502）”。此时先在浏览器/客户端确认该节点能打开订阅地址，再清空拉取代理走直连，或换一个能访问该域名的节点；把 ClashRev 自己的 `18787` 作为拉取代理时，出口由当前输出订阅的策略组决定，节点被机场屏蔽就会返回 403 或超时。
- 每次拉取都使用独立的连接并在读取完成后关闭，不在拉取代理上保留空闲连接。这样“转发日志”里的一行对应一次真实拉取，拉取结束后立即落到最终状态，不会因为复用同一条 keep-alive 隧道而长时间停在“进行中”，也不会让后续点击看起来没有产生新连接。
- 同一个订阅源同一时间只允许一次拉取。拉取期间控制台会显示“刷新中…”并禁用刷新按钮；再次调用刷新接口会立即返回 `409`（“订阅源正在刷新，请等待本次刷新完成”），而不是静默排队。

## 配置

所有配置通过环境变量提供；在项目根目录直接运行时，也会自动读取 `.env`（已有环境变量优先）。带默认值的项目可以直接省略。`CLASHREV_GATEWAY_*` 是透明网关的首次默认值，控制台保存后会写入 `state.json`，后续重启以持久化设置为准。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `CLASHREV_ADDR` | `127.0.0.1:8787` | HTTP 监听地址 |
| `CLASHREV_DATA_DIR` | `./data` | 数据目录 |
| `CLASHREV_ADMIN_TOKEN` | 空 | 设置后 API 需要 `X-Admin-Token` 或 Bearer token |
| `CLASHREV_PUBLIC_BASE_URL` | 空 | 生成订阅地址时使用的公开前缀，如 `https://sub.example.com` |
| `CLASHREV_TIMEZONE` | `Local` | 每日刷新与时间显示使用的时区 |
| `CLASHREV_FETCH_TIMEOUT` | `20s` | 单次上游拉取总超时 |
| `CLASHREV_PROBE_TIMEOUT` | `3s` | TCP 回退探测超时 |
| `CLASHREV_PROBE_CONCURRENCY` | `64` | TCP 回退探测并发，1–512 |
| `CLASHREV_PROBE_TTL` | `10m` | 健康缓存有效期 |
| `CLASHREV_PROBE_WAIT` | `8s` | 生成订阅时等待增量探测的上限 |
| `CLASHREV_HEALTH_INTERVAL` | `5m` | 后台健康巡检间隔，最小 30s |
| `CLASHREV_SCHEDULER_INTERVAL` | `15s` | 刷新调度器 tick，最小 5s |
| `CLASHREV_REFRESH_CONCURRENCY` | `3` | 后台同时拉取的源数量，1–32 |
| `CLASHREV_MAX_BODY_MB` | `20` | 上游响应体上限（MiB），1–200 |
| `CLASHREV_ON_DEMAND_TIMEOUT` | `10s` | 按需刷新的等待预算 |
| `CLASHREV_SHUTDOWN_TIMEOUT` | `10s` | 优雅停机超时 |
| `CLASHREV_TRUST_PROXY` | `false` | 信任 `X-Forwarded-Proto` 推断公开 URL |
| `CLASHREV_USER_AGENT` | `clashrev/1.0` | 拉取上游时使用的默认 UA |
| `CLASHREV_CORE_ENABLED` | `true` | 启用外部 mihomo、真实检测和代理网关；设为 `false` 后只用 TCP 回退 |
| `CLASHREV_CORE_MIXED_PORT` | `18787` | 公开代理端口，`18787-18797` 连续可选；不能与内部端口相同 |
| `CLASHREV_CORE_INTERNAL_PORT` | `18786` | mihomo 内部混合端口，仅监听回环；不能与公开端口相同 |
| `CLASHREV_CORE_MODE` | `rule` | 初始路由模式：`rule` / `global` / `direct`，控制台可改 |
| `CLASHREV_CORE_BIND_ADDRESS` | `0.0.0.0` | 代理网关监听地址；只本机用可改 `127.0.0.1` |
| `CLASHREV_GATEWAY_ENABLED` | `false` | 启用透明网关：nftables TPROXY + mihomo DNS，让下游路由器把网关指向本机 |
| `CLASHREV_GATEWAY_IP` | 空 | 网关 IPv4；留空自动选择默认路由网卡上的私有地址 |
| `CLASHREV_GATEWAY_INTERFACE` | 空 | 入口网卡名；多网卡时建议显式指定 |
| `CLASHREV_GATEWAY_TPROXY_PORT` | `18785` | mihomo TPROXY 监听端口，不能与内部/公开端口冲突 |
| `CLASHREV_GATEWAY_DNS_PORT` | `1053` | mihomo DNS 监听端口，nftables 会把 53 重定向到这里 |
| `CLASHREV_GATEWAY_FIREWALL` | `nftables` | `nftables` 安装重定向/NAT 规则；`off` 完全交给外部防火墙 |
| `CLASHREV_GATEWAY_MODE` | `tproxy` | `tproxy` 用 nftables TPROXY（TCP+UDP）；`tun` 用 mihomo TUN（TCP/UDP，推荐 Docker/macvlan；QUIC 走 UDP 节点组） |
| `CLASHREV_GATEWAY_TUN_DEVICE` | `clashrev0` | TUN 模式创建的接口名 |
| `CLASHREV_GATEWAY_TUN_STACK` | `mixed` | TUN 栈：`mixed` / `gvisor` / `system` |
| `CLASHREV_GATEWAY_IPV6_BLOCK` | `false` | 丢弃入口网卡转发的 IPv6，迫使 AAAA 站点回落 IPv4 经透明网关；仅首次默认值，控制台可改 |
| `CLASHREV_GATEWAY_BLOCK_QUIC` | `false` | 手动强制拒绝入口网卡转发的 QUIC（UDP/443）并回落 TCP；默认关闭，HTTP/3 由「📡 UDP 节点」组自动补偿，仅当节点虚标 UDP 时使用；控制台可改 |
| `CLASHREV_CORE_ALLOW_LAN` | `true` | 是否允许局域网访问代理网关 |
| `CLASHREV_CORE_AUTH` | 空 | 可选的静态认证 `user:pass`，逗号分隔多个；托管账号优先 |
| `CLASHREV_CORE_PROFILE` | 空 | 固定使用的输出配置 ID 或名称；空为第一个启用配置 |
| `CLASHREV_CORE_TEST_URL` | `https://www.gstatic.com/generate_204` | 真实检测使用的测试地址；默认 HTTPS 以覆盖 TLS 握手，无法访问或需跳过证书校验时可显式改回 `http://www.gstatic.com/generate_204` |
| `CLASHREV_CORE_TEST_SAMPLES` | `3` | 每轮每个节点的真实探测次数，1–8；多次采样统计 TLS 握手/连接失败率并参与智能排序 |
| `CLASHREV_CORE_CONCURRENCY` | `16` | 真实检测并发，1–64 |
| `CLASHREV_CORE_TEST_TIMEOUT` | `5s` | 单节点真实检测超时 |
| `CLASHREV_MIHOMO_BIN` | 空 | 外部 mihomo 路径；空则使用 `data/mihomo/bin/mihomo` 并自动下载 |
| `CLASHREV_MIHOMO_AUTO_DOWNLOAD` | `true` | 数据目录无二进制时自动下载；官方镜像会先使用内置种子 |
| `CLASHREV_MIHOMO_DOWNLOAD_BASE` | GitHub Releases | 二进制下载镜像前缀 |
| `CLASHREV_MIHOMO_UPDATE_CHECK` | `true` | 允许检测 mihomo 新版本；升级在控制台运行时完成，无需重新编译 |
| `CLASHREV_GEO_AUTO_UPDATE` | `true` | 定时更新 GEO 数据 |
| `CLASHREV_GEO_UPDATE_INTERVAL` | `24h` | GEO 自动更新间隔，最小 1h |
| `CLASHREV_GEO_MMDB_URL` / `CLASHREV_GEOIP_URL` / `CLASHREV_GEOSITE_URL` / `CLASHREV_GEO_ASN_URL` | 官方源 | GEO 下载镜像 |

非法的时间、整数或布尔值会阻止启动，而不是静默回退。

## 反向代理

控制台和订阅共享同一个端口。公开部署时建议按路径拆分权限：

```nginx
server {
    listen 443 ssl;
    server_name sub.example.com;

    # 只公开订阅端点
    location /sub/ {
        proxy_pass http://127.0.0.1:8787;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 60s;
    }

    # 控制台建议加 Basic Auth / VPN / IP allowlist
    location / {
        auth_basic "ClashRev";
        auth_basic_user_file /etc/nginx/clashrev.htpasswd;
        proxy_pass http://127.0.0.1:8787;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

设置：

```bash
CLASHREV_ADMIN_TOKEN='long-random-token'
CLASHREV_PUBLIC_BASE_URL='https://sub.example.com'
```

`CLASHREV_PUBLIC_BASE_URL` 只影响界面复制的链接；`/sub/<token>` 路径本身不变。

## 数据与安全

- 控制台默认只监听回环地址；绑定到 `0.0.0.0` 等非回环地址时必须设置 `CLASHREV_ADMIN_TOKEN`，否则直接拒绝启动。
- `data/` 权限 `0700`，`state.json`、快照、`traffic.db` 权限 `0600`。但订阅 URL 和节点凭据仍是明文存储，请像保护 SSH 私钥一样保护数据目录；`traffic.db` 还包含客户端 IP 和访问目标，请按内部数据保护。
- 管理 API 使用 `X-Admin-Token` 或 `Authorization: Bearer ...`；token 使用常量时间比较。
- 节点矩阵 API 只返回协议、服务器和端口，不返回密码/UUID；完整凭据在管理端下载的 YAML、订阅输出和 `data/snapshots/` 中。
- `/api/sources/export` 生成的备份包含订阅 URL、token、拉取代理凭据、节点密码/UUID，请像私钥一样保管，不要提交到 Git 或公开分享。
- 控制台和代理是两个端口。控制台裸机默认只监听 `127.0.0.1:8787`；代理默认监听 `0.0.0.0:18787`，局域网设备可访问。
- 代理认证可选。没有托管账号且未设置 `CLASHREV_CORE_AUTH` 时，局域网内任何设备都能直接使用该代理；不需要局域网共享时，请设置 `CLASHREV_CORE_ALLOW_LAN=false`、`CLASHREV_CORE_BIND_ADDRESS=127.0.0.1`，或在控制台添加账号。
- ClashRev 不持久化连接日志、目标域名或流量明细，只保存订阅快照、真实检测结果和最近错误。
- mihomo 作为独立进程运行并使用 GPL-3.0 许可证，本项目原代码为 MIT。分发包含 mihomo 的二进制或镜像时，仍需满足 GPL-3.0 的源码与许可证义务；相关说明见 `THIRD_PARTY_NOTICES.md`。
- 订阅端点是公开的 capability URL：知道 `/sub/<token>` 的人即可读取配置。token 为 24 字节随机值；泄露后可在界面一键轮换。
- HTTP 访问日志会隐藏 `/sub/<token>`，且不记录查询参数。
- 前端不引用任何 CDN，CSP 默认为同源脚本。
- 不要将 `data/` 提交到 Git；`.gitignore` 已默认排除。

## API

完整接口、请求示例与错误格式见 [docs/API.md](docs/API.md)。所有 `/api/*` 接口在设置 `CLASHREV_ADMIN_TOKEN` 后都需要 `X-Admin-Token` 或 Bearer token；`/sub/*` 使用订阅自身的 token。

### 控制台与健康

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/healthz` | 健康检查 |
| `GET` | `/api/bootstrap` | 控制台一次性聚合数据（源、输出、总览、事件、内核、代理与账号） |
| `GET` | `/api/events` | 最近操作事件，支持 `limit`（最大 200） |
| `GET` | `/api/nodes` | 节点矩阵，支持 `q/status/country/source_id/limit`，含质量历史 |
| `GET` | `/api/report` | 体检报告、机场排行榜、地区分布、节点墓地与提醒 |
| `POST` | `/api/health/check` | 后台检测全部节点 |
| `POST` | `/api/health/check/stream` | 按筛选条件流式并发检测节点（NDJSON 进度） |

### 订阅源与输出配置

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/api/sources` | 添加订阅源（URL） |
| `GET` | `/api/sources/export` | 导出全部订阅源备份（含文件源快照） |
| `POST` | `/api/sources/import-bundle` | 导入订阅源备份 |
| `POST` | `/api/sources/import` | 导入单个本地订阅文件 |
| `POST` | `/api/sources/{id}/file` | 重新导入本地订阅文件 |
| `PUT` | `/api/sources/{id}` | 修改订阅源 |
| `DELETE` | `/api/sources/{id}` | 删除订阅源（被引用时 409） |
| `POST` | `/api/sources/{id}/refresh` | 强制拉取一个源 |
| `POST` | `/api/sources/{id}/check` | 检测一个源的节点 |
| `POST` | `/api/sources/refresh-all` | 后台刷新全部源 |
| `POST` | `/api/profiles` | 创建输出订阅 |
| `PUT` | `/api/profiles/{id}` | 修改输出订阅 |
| `DELETE` | `/api/profiles/{id}` | 删除输出订阅 |
| `POST` | `/api/profiles/{id}/rotate-token` | 轮换订阅 token |
| `POST` | `/api/profiles/{id}/refresh` | 刷新该配置引用的源并检测 |
| `GET` | `/api/profiles/{id}/preview` | 预览策略组、节点与完整 YAML |
| `POST` | `/api/profiles/{id}/simulate` | 规则实验室：模拟域名/IP 的分流路径 |
| `GET` | `/api/profiles/{id}/lucky` | 今日幸运节点与临时订阅路径 |
| `GET` | `/api/profiles/{id}/config` | 下载 YAML（需管理权限） |
| `GET` | `/sub/{token}` | **公开订阅地址** |
| `GET` | `/sub/{token}/meta` | 订阅摘要 JSON |
| `GET` | `/sub/{token}/lucky` | 今日幸运节点临时订阅 |

### 内核与本地代理

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/core` | 外部 mihomo 状态、版本、GEO 文件与升级进度 |
| `POST` | `/api/core/reload` | 用当前输出配置重建本地代理（异步） |
| `POST` | `/api/core/version/check` | 检测 mihomo 新版本 |
| `POST` | `/api/core/upgrade` | 下载、校验并热升级 mihomo，失败自动回滚 |
| `POST` | `/api/core/geo/check` | 比对 GEO 远端大小 |
| `POST` | `/api/core/geo/update` | 更新 GEO 数据并热重启内核（异步） |
| `GET` | `/api/gateway` | 读取透明网关状态与持久化设置 |
| `PUT` | `/api/gateway` | 修改开关、IP、网卡、TPROXY/DNS 端口和防火墙模式，保存并热应用 |
| `POST` | `/api/gateway/apply` | 重新解析 IP 并应用 nftables/策略路由规则 |
| `GET` | `/api/proxy/settings` | 读取出口订阅、路由模式、公开端口与本地自定义分流规则 |
| `PUT` | `/api/proxy/settings` | 热切换出口订阅、模式、`18787-18797` 端口或替换本地自定义分流规则 |
| `GET` | `/api/proxy/stats` | 实时上下行、连接数与最近约 180 秒采样 |
| `GET` | `/api/proxy/groups` | 内核当前策略组、当前选择和节点 |
| `PUT` | `/api/proxy/groups/{name}` | 切换 `Selector` 组的节点 |
| `POST` | `/api/proxy/groups/{name}/test` | 整组节点并发测速 |
| `GET` | `/api/proxy/logs` | 转发连接日志，分页（`page/page_size`），支持 `source/user/status/q`；连接建立即出现，关闭后原地更新；含目标协议、转发分组与实际节点 |
| `DELETE` | `/api/proxy/logs` | 清空内存中的转发日志 |
| `GET` | `/api/proxy/traffic` | 持久化流量明细，分页（`page/page_size`），支持 `ip/site/user/status/from/to`；含目标协议、转发分组与实际节点 |
| `GET` | `/api/proxy/traffic/summary` | 7 天站点/客户端/按天汇总，`group_by=site\|ip\|day` |
| `DELETE` | `/api/proxy/traffic` | 清空持久化明细与汇总 |
| `GET` | `/api/proxy/traffic/sites` | 当前生效的站点规则 |
| `PUT` | `/api/proxy/traffic/sites` | 保存站点规则、远端地址与刷新周期 |
| `POST` | `/api/proxy/traffic/sites/refresh` | 立即拉取远端站点规则 |
| `GET` | `/api/proxy/users` | 代理账号与配额 |
| `POST` | `/api/proxy/users` | 创建代理账号 |
| `PUT` | `/api/proxy/users/{username}` | 修改配额、到期时间或启停 |
| `DELETE` | `/api/proxy/users/{username}` | 删除代理账号 |
| `POST` | `/api/proxy/users/{username}/reset` | 重置账号已用流量 |

订阅响应包含：

- `Content-Type: text/yaml; charset=utf-8`
- `Profile-Update-Interval`
- `Subscription-Userinfo`
- `X-ClashRev-Nodes`
- `X-ClashRev-Regions`

## 开发与测试

```bash
make test       # go test ./...
make vet        # go vet ./...
make build      # bin/clashrev
make fmt        # gofmt
```

测试覆盖：

- Clash YAML / base64-wrapped YAML 解析、错误页与 URI 列表识别。
- 多源去重、筛选、命名冲突、地区识别。
- 健康节点筛选、地区组、自动组、自定义规则、空配置兜底。
- 规则实验室的域名/IP 匹配、端口规则、策略组递归解析与无法判定规则标注。
- 本地代理自定义规则的域名/IP/端口解析、DIRECT 默认值、目标失效回退与规则前置。
- 健康历史、智能排序、节点墓地、体检报告、幸运节点抽取和 doctor 输出。
- 条件请求、订阅过期头解析、响应体限制。
- 源调度、持久化重载、token 轮换。
- 管理 API 鉴权、静态页、公开订阅和下载响应头。

项目结构：

```text
cmd/clashrev/          入口、优雅停机
internal/config/       环境变量
internal/model/        持久化与 API 模型
internal/store/        原子 JSON 持久化
internal/fetch/        带条件请求的订阅拉取
internal/parser/       Clash YAML 解析
internal/region/       国旗/国家/城市识别
internal/health/       探测接口与 TCP 回退
internal/core/         外部 mihomo 进程、下载/升级、真实检测、GEO
internal/gateway/      18787 代理网关、认证、配额、热重启
internal/doctor/       终端体检报告与 cron 入口
internal/builder/      去重、筛选、分组、YAML 渲染
internal/service/      调度、CRUD、订阅生成
internal/server/       HTTP API、鉴权、静态资源
web/                   嵌入式前端（无构建步骤）
  generate-world-map.mjs  Natural Earth 110m → worldCountries.json 生成脚本
  worldCountries.json     离线内置的 176 国矢量轮廓
docs/                  架构与 API 文档
```

## 已知限制

- 只接受 Clash / Mihomo YAML（含 base64 包裹的 YAML，可从 URL 或文件导入）。暂不解析 base64 节点链接列表或 `proxy-providers`。
- 文件导入保存的是解析后的节点快照，不保留原始文件；文件源不会自动刷新，需要重新上传才能更新节点。
- 默认做真实代理检测，但仍不测带宽、倍率和流媒体/AI 解锁；一次超时也不代表节点永久失效。
- mihomo 作为独立进程运行并使用 GPL-3.0，分发二进制或镜像时仍需满足其许可证义务，见 `THIRD_PARTY_NOTICES.md`。
- 不内置 TLS。公网部署请使用反向代理。
- 控制台仍是单用户管理；代理账号配额只针对 18787 代理，不提供控制台多租户。
- 无法自动续期机场 token。
- 健康检测依赖服务端能直连节点；如果节点只能通过特定网络访问，检测结果会偏悲观。
- 健康历史保留最近 24 次样本；节点墓地保留 180 天，最多 5000 条记录；消失节点的健康详情保留 7 天。

## 参考与致谢

- [cutethotw/ClashRule](https://github.com/cutethotw/ClashRule)：分流规则与策略组使用方式参考。
- [liandu2024/clash](https://github.com/liandu2024/clash)：地区命名、自动组与配置组织方式参考。
- [gopkg.in/yaml.v3](https://gopkg.in/yaml.v3)：YAML 解析与渲染。
- [Natural Earth](https://www.naturalearthdata.com/)：世界地图轮廓数据（公有领域，110m Admin 0 Countries，生成后离线内置）。

本项目为独立实现，未复制上述仓库的代码。

## License

MIT
