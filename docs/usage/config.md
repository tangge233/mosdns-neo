# 配置与查询生命周期

配置文件默认采用 YAML 风格，经由 Viper 解码，并支持 Viper 支持的其他格式。解码时开启 `ErrorUnused`，配置文件或插件参数中出现未知字段时会直接报错。

## 顶层结构

```yaml
log:
  level: info          # debug | info | warn | warning | error | dpanic | panic | fatal，省略时为 info
  file: ""             # 日志文件，省略或为空时输出到 stderr
  production: false    # 为 true 时使用 JSON 格式

include:               # 可选，包含其他配置文件（相对工作目录），最多 8 层
  - conf.d/plugins.yaml

api:
  http: 127.0.0.1:9091 # 可选，HTTP API 与指标服务监听地址
  allow_public: false  # 默认只允许回环、私有（RFC 1918、IPv6 唯一本地地址 ULA）和链路本地地址访问

max_jump_depth: 64     # 可选，sequence 中 jump/goto 嵌套跳转的深度上限，默认 64
query_timeout: 10       # 可选，基础查询周期超时（秒），默认 10，范围 [1, 300]

plugins:               # 插件列表，按声明顺序初始化
  - tag: my_plugin     # 可选，省略时自动命名且无法被引用
    type: forward      # 必填
    args:              # 类型相关参数
      ...
```

- `include` 中的文件先于当前文件加载。被包含的文件只会加载自身的 `include` 与 `plugins`，不会覆盖主配置中的 `log`、`api`、`max_jump_depth` 和 `query_timeout`。
- `max_jump_depth` 是全局唯一的跳转深度上限，按一次顶层 `sequence` 执行计数。`jump` 与 `goto` 跨 `sequence` 链嵌套调用时，每层递增 1。`return` 或目标链正常结束后深度回退。超过上限会产生执行错误，查询返回 `SERVFAIL`。省略或设为 `0` 时使用默认值 64。设为负数会在启动时报错。
- `query_timeout` 是全局基础查询周期超时（单位：秒），同时约束服务端查询上下文、`forward` 单次转发与 `cache` 后台惰性刷新。省略或设为 `0` 时使用默认值 `10` 秒（从旧版 5 秒提高到 2 倍）；取值范围为 `[1, 300]`，超出范围或为负数会在启动时报错。调大该值可给冷连接 TLS 握手与慢上游留出余量，但客户端等待 `SERVFAIL` 的时间也会相应延长。
- `plugins` 按声明顺序初始化。插件之间的引用在初始化时解析，因此**被引用的插件必须声明在引用者之前**，或者位于更早加载的 `include` 文件中。常见顺序为：数据集合、上游与执行插件、`sequence`/`fallback`、服务端。
- `tag` 必须全局唯一，重复会导致启动失败。
- 未命名插件会得到形如 `anonymouse_<type>_<n>` 的内部 tag，无法在配置中引用。

## `plugins` 中可配置的 `type`

只有以下类型注册为可配置插件，可以写入 `plugins` 的 `type`：

| type | 类别 | 说明 |
| --- | --- | --- |
| `domain_set` | 数据集合 | 域名集合 |
| `dynamic_domain_set` | 数据集合 | 远程 AdGuard DNS 规则域名集合，支持定时刷新 |
| `ip_set` | 数据集合 | IP 地址与无类别域间路由（CIDR）网段集合 |
| `forward` | 执行器 | 上游转发，同时提供 `sequence` 快速配置 |
| `cache` | 执行器 | DNS 缓存，同时提供 `sequence` 快速配置 |
| `hosts` | 执行器 | 本地 hosts 映射 |
| `arbitrary` | 执行器 | 静态 DNS 区域（zone）记录应答 |
| `redirect` | 执行器 | 域名重定向并插入 CNAME 记录 |
| `ecs_handler` | 执行器 | EDNS 客户端子网（ECS）处理 |
| `reverse_lookup` | 执行器 | 反向记录缓存与 PTR 记录应答 |
| `fallback` | 执行器 | 主备与快速回退 |
| `rate_limiter` | 匹配器 | 按客户端网段限速，仅作为匹配器使用 |
| `sequence` | 执行器 | 规则链 |
| `sleep` | 执行器 | 延迟，同时提供 `_sleep_500ms` 预设 tag |
| `udp_server` | 服务端 | UDP DNS 服务 |
| `tcp_server` | 服务端 | TCP 与 DoT DNS 服务 |
| `http_server` | 服务端 | DoH 服务端 |
| `quic_server` | 服务端 | DoQ 服务端 |

其余执行器与匹配器只能通过 `sequence` 规则中的快速配置语法（`exec: <type> <args>` 或 `matches: ["<type> <args>"]`）使用，详见 [规则与 sequence](./sequence.md)。

---

## 查询生命周期与 ServerMeta

每个服务端插件通过 `entry`（可执行插件 tag）处理查询，处理流程如下：

1. 入口校验：查询必须满足以下条件：响应标志未置位，恰好包含 1 个问题，回答（Answer）与权威（Ns）记录为空，附加（Extra）记录不超过 1 条。不合法时直接丢弃或断开连接：UDP 不回复，TCP 断开，DoH 返回 500，DoQ 关闭流。如果查询携带非 0 版本的 EDNS（DNS 扩展机制），则按 RFC 6891 返回 `BADVERS`（不支持的 EDNS 版本错误），响应中的 OPT 记录版本为 0，并且不执行 `entry`。
2. 为每个查询创建默认 **10 秒**（`query_timeout`）超时的上下文。
3. 执行 `entry`：
   - `entry` 返回错误时，响应为 `SERVFAIL`。
   - `entry` 正常结束但没有产生响应时，响应为 `REFUSED`。
4. 响应统一设置递归可用（RA）标志，并复制查询中的递归期望（RD）与检查禁用（CD）标志。如果客户端携带 EDNS0 OPT 记录，则附加 `RespOpt`。
5. UDP 响应按客户端声明的 EDNS UDP 载荷大小截断，最小 512 字节，最大 4096 字节。

`ServerMeta` 中可供匹配器读取的字段：

| 字段 | 来源 | 使用场景 |
| --- | --- | --- |
| `ClientAddr` | UDP 或 TCP 对端地址。DoH 使用对端地址，或使用 `src_ip_header` 指定请求头中的首个 IP 地址 | `client_ip`、`rate_limiter`、`ecs_handler(send)` |
| `ServerName` | DoT、DoH 或 DoQ 的 TLS 服务器名称指示（SNI），已转换为小写 | `string_exp server_name ...` |
| `UrlPath` | DoH 请求的 URL 路径 | `string_exp url_path ...` |
| `FromUDP` | 是否为 UDP 入站查询，内部用于截断响应 | |

查询上下文会把客户端原始 EDNS0 OPT 记录与发往上游的 OPT 记录分开保存：`ClientOpt()` 返回客户端原始 OPT，内容只读。`QOpt()` 返回发往上游的 OPT。响应使用的 OPT 通过 `RespOpt()` 输出。客户端的 DNSSEC OK（DO）标志会同时保留在发往上游的 `QOpt()` 与响应的 `RespOpt()` 中，用于透传 DNSSEC 请求。

---

## API 与监控

顶层配置项 `api.http` 用于启动 HTTP 服务，例如监听 `127.0.0.1:9091`。默认仅允许来自回环地址、RFC 1918 私有地址、IPv6 唯一本地地址（ULA）和链路本地地址的访问，其余来源返回 403。如果确需从公网访问，必须显式设置 `api.allow_public: true`，并在服务前方自行部署认证与访问控制。服务端已配置读写超时与请求头大小上限。提供的接口如下：

| 路径 | 说明 |
| --- | --- |
| `GET /metrics` | Prometheus 指标，包含 Go 运行时、进程指标以及各插件指标，统一前缀为 `mosdns_neo_`。 |
| `GET /debug/pprof/...` | Go 性能分析接口（pprof），包含 `/debug/pprof/`、`cmdline`、`profile`、`symbol`、`trace`。 |
| `/plugins/<tag>/...` | 插件自行注册的 API。例如 `cache` 提供 `POST /flush`、`GET /dump`、`POST /load_dump`，`reverse_lookup` 提供 `GET /?ip=...`。 |

访问未匹配路径时，服务会返回所有可用路由的列表。
