# 配置与查询生命周期

配置文件默认为 YAML 风格（经 Viper 解码，支持其支持的格式）。解码时开启 `ErrorUnused`，配置文件或插件参数中出现未知字段会直接报错。

## 顶层结构

```yaml
log:
  level: info          # debug | info | warn | warning | error | dpanic | panic | fatal，省略为 info
  file: ""             # 日志文件，省略或空则输出到 stderr
  production: false    # true 时使用 JSON 格式

include:               # 可选，包含其他配置文件（相对工作目录），最多 8 层
  - conf.d/plugins.yaml

api:
  http: 127.0.0.1:9091 # 可选，HTTP API/指标服务监听地址
  allow_public: false  # 默认只允许回环/私有(RFC 1918、ULA)/链路本地地址访问

max_jump_depth: 64     # 可选，sequence 中 jump/goto 嵌套深度上限，默认 64

plugins:               # 插件列表，按顺序初始化
  - tag: my_plugin     # 可选；省略时自动命名，无法被引用
    type: forward      # 必填
    args:              # 类型相关的参数
      ...
```

- `include` 中的文件先于当前文件加载；被包含文件只会加载它自己的 `include` 与 `plugins`，不会覆盖主配置的 `log`/`api`/`max_jump_depth`。
- `max_jump_depth` 是全局唯一的跳转深度上限，按一次顶层 sequence 执行计：`jump`/`goto` 跨 sequence 链嵌套调用时每层递增 1，`return` 或目标链正常结束后回退；超限产生执行错误（查询返回 `SERVFAIL`）。省略或设为 `0` 使用默认值 64，设为负数会在启动时报错。
- `plugins` 按声明顺序初始化。插件之间的引用在初始化时解析，因此**被引用的插件必须声明在引用者之前**（或位于更早加载的 `include` 中）。常见顺序：数据集合 → 上游/执行插件 → `sequence`/`fallback` → 服务端。
- `tag` 必须全局唯一，重复会导致启动失败。
- 未命名插件会得到形如 `anonymouse_<type>_<n>` 的内部 tag，无法在配置中引用。

## `plugins` 中可配置的 `type`

只有以下类型注册为可配置插件（可写进 `plugins` 的 `type`）：

| type | 类别 | 说明 |
| --- | --- | --- |
| `domain_set` | 数据集合 | 域名集合 |
| `ip_set` | 数据集合 | IP/CIDR 集合 |
| `forward` | 执行器 | 上游转发（同时提供 sequence 快速配置） |
| `cache` | 执行器 | DNS 缓存（同时提供 sequence 快速配置） |
| `hosts` | 执行器 | hosts 映射 |
| `arbitrary` | 执行器 | 静态 zone 记录应答 |
| `redirect` | 执行器 | 域名重定向并插入 CNAME |
| `ecs_handler` | 执行器 | EDNS Client Subnet 处理 |
| `reverse_lookup` | 执行器 | 反向记录缓存与 PTR 应答 |
| `fallback` | 执行器 | 主备/快速回退 |
| `rate_limiter` | 匹配器 | 按客户端网段限速（仅作为 `Matcher` 使用） |
| `sequence` | 执行器 | 规则链 |
| `sleep` | 执行器 | 延迟（同时提供 `_sleep_500ms` 预设 tag） |
| `udp_server` | 服务端 | UDP DNS |
| `tcp_server` | 服务端 | TCP / DoT DNS |
| `http_server` | 服务端 | DoH 服务端 |
| `quic_server` | 服务端 | DoQ 服务端 |

其余执行器/匹配器只通过 `sequence` 规则中的快速配置语法（`exec: <type> <args>` / `matches: ["<type> <args>"]`）使用，详见第 5 节。


---

## 查询生命周期与 ServerMeta

每个服务端插件通过一个 `entry`（可执行插件 tag）处理查询，处理流程：

1. 入口校验：查询必须是响应标志未置位、恰好 1 个问题、Answer/Ns 为空、Extra 数量 ≤ 1；不合法时直接丢弃/断开连接（UDP 不回复，TCP 断开，DoH 返回 500，DoQ 关闭流）。EDNS 版本非 0 时按 RFC 6891 返回 `BADVERS`（OPT 版本为 0），不执行 `entry`。
2. 为每个查询创建默认 **5 秒**超时的上下文。
3. 执行 `entry`：
   - `entry` 返回错误 → 返回 `SERVFAIL`。
   - `entry` 正常结束但没有响应 → 返回 `REFUSED`。
4. 响应统一设置 `RA=1` 并复制查询的 RD/CD 位；若客户端带 EDNS OPT，则附加 `RespOpt`。
5. UDP 响应按客户端声明的 EDNS UDP 大小截断（最小 512、最大 4096 字节）。

`ServerMeta` 中可被匹配器读取的字段：

| 字段 | 来源 | 使用场景 |
| --- | --- | --- |
| `ClientAddr` | UDP/TCP 对端地址；DoH 对端地址或 `src_ip_header` 指定请求头的首个 IP | `client_ip`、`rate_limiter`、`ecs_handler(send)` |
| `ServerName` | DoT/DoH TLS 握手中的 SNI（已转小写） | `string_exp server_name ...` |
| `UrlPath` | DoH 请求的 URL 路径 | `string_exp url_path ...` |
| `FromUDP` | 是否 UDP 入站 | 内部用于截断 |

查询上下文还会把客户端原始 OPT 与发往上游的 OPT 分离：`ClientOpt()` 为客户端原始 OPT（只读），`QOpt()` 为发往上游的 OPT；响应 OPT 通过 `RespOpt()` 输出。客户端的 EDNS DO 位会同时保留在发往上游的 `QOpt()` 和响应 `RespOpt()` 中，以支持 DNSSEC 请求透传。


---

## API 与监控

顶层配置 `api.http` 启动 HTTP 服务（如 `127.0.0.1:9091`）。默认仅允许回环、RFC 1918 私有地址、IPv6 ULA 和链路本地地址访问（其余来源返回 403）；如确需从公网访问，必须显式设置 `api.allow_public: true`，并自行在其前方增加认证/访问控制。服务端配置了读写超时与请求头上限。提供：

| 路径 | 说明 |
| --- | --- |
| `GET /metrics` | Prometheus 指标（含 Go/进程指标与各插件指标，统一前缀 `mosdns_neo_`）。 |
| `GET /debug/pprof/...` | Go pprof（`/debug/pprof/`、`cmdline`、`profile`、`symbol`、`trace`）。 |
| `/plugins/<tag>/...` | 插件自行注册的 API（如 `cache` 的 `POST /flush`、`GET /dump`、`POST /load_dump`；`reverse_lookup` 的 `GET /?ip=...`）。 |

访问未匹配路径时，会返回所有可用路由列表。
