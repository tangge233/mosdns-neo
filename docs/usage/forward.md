# forward — 上游转发

```yaml
- tag: forward_main
  type: forward
  args:
    algorithm: smart_weighted  # random（默认） | serial | parallel | rtt_weighted | success_rate_weighted | smart_weighted，省略时为 random
    algorithm_args:            # 只传递当前 algorithm 需要的参数，不适用于该算法的字段会被忽略
      learning_rate: 0.2       # 加权算法，取值 (0, 1]，默认 0.2
      concurrent_when_low: 1   # 加权算法，取值 >= 0，默认 1，0 表示关闭对冲
      low_weight_ratio: 0.5    # 加权算法，取值 (0, 1]，默认 0.5
    # 以下为全局默认值，可被单个 upstream 覆盖
    socks5: "127.0.0.1:1080"
    so_mark: 255
    bind_to_device: eth0
    bootstrap: 223.5.5.5
    bootstrap_exec: my_bootstrap_seq
    bootstrap_version: 4       # 0 或 4 查询 A 记录，6 查询 AAAA 记录
    upstreams:
      - tag: ali
        addr: udp://223.5.5.5
      - tag: cloudflare
        addr: https://1.1.1.1/dns-query
        dial_addr: 1.1.1.1
        idle_timeout: 30
        qps: 50
        burst: 100
        enable_pipeline: false
        enable_http3: false
        insecure_skip_verify: false
        bootstrap: 223.5.5.5
```

**上游地址 `addr` 格式**：`[protocol://]host[:port][/path]`，省略协议时默认为 `udp`。

| 协议 | 默认端口 | 说明 |
| --- | --- | --- |
| `udp://` | 53 | UDP DNS 查询。当响应中的截断（TC）标志为 1 时，自动回退到 TCP。地址必须是 IP 地址。 |
| `tcp://` | 53 | TCP DNS。支持连接复用。使用 `enable_pipeline` 或 `tcp+pipeline://` 开启查询流水线。 |
| `tls://` | 853 | DoT（DNS over TLS）。使用 `enable_pipeline` 或 `tls+pipeline://` 开启查询流水线。 |
| `https://` | 443 | DoH（DNS over HTTPS）。使用 HTTP/1.1 与 HTTP/2。使用 `enable_http3` 或 `h3://` 时切换到 HTTP/3，即 DoH3。 |
| `quic://` 或 `doq://` | 853 | DoQ（DNS over QUIC）。 |

**上游通用参数**：

| 参数 | 说明 |
| --- | --- |
| `tag` | 上游标签，用于快速选择（`$forward_tag <tag...>`）、日志和指标。 |
| `addr` | 必填，上游地址。 |
| `dial_addr` | 实际拨号地址，用于覆盖默认的域名解析结果。该选项不会改变 TLS（传输层安全）服务器名称指示（SNI）或 HTTP 的 `Host` 请求头。 |
| `idle_timeout` | 长连接空闲超时，单位为秒。TCP 与 DoT 默认 10 秒，DoH、DoH3 与 DoQ 默认 30 秒。 |
| `qps` | 该上游的令牌桶限速，即每秒查询数（QPS），0 表示不限速。 |
| `burst` | 令牌桶突发容量。`qps > 0` 且 `burst = 0` 时会自动设为 1。 |
| `socks5` | SOCKS5 代理地址。UDP、DoH3 与 DoQ 上游不支持该选项。 |
| `so_mark`、`bind_to_device` | Linux 套接字选项 `SO_MARK` 与 `SO_BINDTODEVICE`。 |
| `bootstrap` | 用于解析上游域名地址的明文 DNS 服务器地址，格式为 `IP[:port]`，默认端口 53。设为 `system` 表示清空该配置并使用系统解析。 |
| `bootstrap_exec` | 使用可执行插件（通常为 `sequence`）作为引导解析器，与 `bootstrap` 互斥。 |
| `bootstrap_version` | `0` 或 `4` 查询 A 记录，`6` 查询 AAAA 记录。 |
| `enable_pipeline` | TCP 与 DoT 查询流水线（RFC 7766）。不会自动回退，使用前需确认上游支持。 |
| `enable_http3` | DoH 使用 HTTP/3。不会自动回退到 HTTP/1.1 或 HTTP/2。 |
| `insecure_skip_verify` | DoT、DoH 与 DoQ 上游跳过 TLS 证书校验。 |
| `max_conns` | 已废弃，不产生任何效果。 |

引导解析（bootstrap）说明：当实际拨号主机为域名时生效。解析结果按生存时间（TTL）更新，最短刷新间隔为 5 分钟，失败后每 2 秒重试，TTL 上限为 3600 秒。旧地址过期后，调用会等待正在进行的刷新结果。如果刷新失败或超过宽限窗口，则拒绝继续使用旧地址。DoH 与 DoQ 的 SNI 仍使用 `addr` 中的域名，DoH 的 HTTP 主机名同样使用 `addr` 中的域名。

DoH3 与 DoQ 客户端使用常规的 1-RTT（一次往返）QUIC 握手，不启用 0-RTT（零往返）数据。DoQ 查询按 RFC 9250 使用 2 字节长度前缀，并将 DNS 消息 ID 置为 0。若服务端返回非 0 的消息 ID，客户端会以 `DOQ_PROTOCOL_ERROR` 关闭连接。

**算法行为**：

| `algorithm` | 行为 |
| --- | --- |
| `random`（默认） | 随机打乱上游顺序，然后按顺序串行尝试，直到获得可用响应。 |
| `serial` | 按配置顺序串行尝试。 |
| `parallel` | 打乱顺序后同时最多发起 `algorithm_args.concurrent` 个请求，采用第一个返回的可用响应（`NOERROR` 或 `NXDOMAIN`）。 |
| `rtt_weighted` | 根据每个上游的往返时延（RTT）指数加权移动平均（EWMA）计算权重，再随机选择上游。低权重时按需向备用上游并发发起查询（对冲），失败后继续尝试其他上游。 |
| `success_rate_weighted` | 根据每个上游的 EWMA 成功率计算权重，再随机选择上游。低权重时按需向备用上游并发发起查询（对冲），失败后继续尝试其他上游。 |
| `smart_weighted` | 根据延迟权重与成功率权重的乘积随机选择上游。低权重时按需向备用上游并发发起查询（对冲），失败后继续尝试其他上游。 |

- 旧的 `algorithm: weighted` 已移除，这是一项破坏性配置变更，不再作为别名保留。请改用 `rtt_weighted`、`success_rate_weighted` 或 `smart_weighted`。
- 原顶层 `concurrent` 配置已移除，这是一项破坏性配置变更。请迁移到 `parallel` 的 `algorithm_args.concurrent`。
- `algorithm` 字段是算法选择的唯一依据。省略或为空时固定使用 `random`。`algorithm_args` 只提供参数，不参与算法推断。
- `algorithm_args` 承载当前 `algorithm` 所需的参数。`parallel` 使用 `concurrent`（默认 3）。三个加权算法使用 `learning_rate`、`concurrent_when_low` 和 `low_weight_ratio`。`random` 与 `serial` 不使用任何参数。不适用于当前算法的字段会被忽略，例如在加权算法下配置 `concurrent` 不会生效，也不会报错。省略的字段使用默认值。当前算法适用的参数取值非法时，启动会失败。

**`algorithm_args` 参数**：

| 参数 | 适用算法 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `concurrent` | `parallel` | `3` | 同时发起的请求数，必须 `> 0`。 |
| `learning_rate` | 三个加权算法 | `0.2` | EWMA 更新系数 α，取值范围 `(0, 1]`。 |
| `concurrent_when_low` | 三个加权算法 | `1` | 触发对冲时额外并发发起的备用上游数量，取当前可用上游中权重最高者。取值 `>= 0`，0 表示关闭对冲。 |
| `low_weight_ratio` | 三个加权算法 | `0.5` | 主选权重 `<= low_weight_ratio × 当前可用最高权重` 时触发对冲，取值范围 `(0, 1]`。 |

**加权算法统计与权重**，数据保存在内存中，进程重启后重置：

- RTT EWMA：首次成功时直接用样本初始化，之后按 `α × 新样本 + (1-α) × 旧值` 更新，默认 `α = 0.2`。失败不会改变 RTT。
- 成功率 EWMA：初始先验值为 `1.0`。成功记为 `1`，失败记为 `0`，按 `α × 结果 + (1-α) × 旧值` 更新。
- 延迟权重：`minRTT / ewmaRTT`。没有 RTT 样本的上游取 `1`，作为乐观探索。
- 成功率权重：`max(successRate, 0.01)`。没有记录的上游取 `1`。
- `smart_weighted` 的权重为延迟权重与成功率权重的乘积。
- 对冲：加权算法先按权重随机选出主上游。若主选权重 `<= low_weight_ratio × 当前可用最高权重`，则同时向最多 `concurrent_when_low` 个权重最高的其他未尝试上游发起请求，权重相同时按配置顺序选择。采用首个可用响应，其余请求随查询取消。主选权重高于该比例时不发起备用请求。
- 可用响应：响应码为 `NOERROR`（无错误）或 `NXDOMAIN`（域名不存在）的响应视为可用。其他响应码视为失败，继续尝试下一个上游。若所有上游都没有返回可用响应，则返回最后收到的响应。若所有上游都发生网络失败，则返回错误，入口最终表现为 `SERVFAIL`。
- 每次查询整体受顶层 `query_timeout`（默认 10 秒）约束。所有上游都被限速时，会在截止时间前等待令牌。超过截止时间则失败。
- 上游响应会校验 DNS 消息 ID、响应（QR）标志、操作码（Opcode）和问题（Question）等字段。非法响应按失败处理并记录日志。

**快速配置**：

```yaml
exec: forward 223.5.5.5 https://1.1.1.1/dns-query   # 匿名 forward，仅指定 addr
exec: "$forward_main ali cloudflare"                 # 选用已有 forward 的指定上游
exec: "$forward_main"                                # 使用全部上游
```

**指标**：所有指标带 `tag`（forward 插件 tag）与 `upstream`（上游 tag）标签；插件级指标仅带 `tag`。带 `source` 的指标取值固定为 `foreground`、`lazy`（缓存后台刷新）或 `bootstrap`（`bootstrap_exec` 解析）。

| 指标 | 类型 | 标签 | 说明 |
| --- | --- | --- | --- |
| `mosdns_neo_forward_requests_total` | Counter | `tag`、`source` | 进入 `forward` 的转发次数（按来源拆分，可结合上游 `query_total` 观察放大系数） |
| `mosdns_neo_forward_rate_limited_total` | Counter | `tag`、`source` | 因所有上游令牌桶耗尽且等待超过截止时间而失败的次数 |
| `mosdns_neo_forward_query_total` | Counter | `tag`、`upstream`、`source` | 单个上游收到的尝试次数 |
| `mosdns_neo_forward_err_total` | Counter | `tag`、`upstream`、`source`、`reason` | 失败的尝试次数；`reason` 为 `timeout`、`caller_timeout`（调用方截止时间耗尽）、`canceled`、`invalid_response`（解包或响应校验失败）或 `transport` |
| `mosdns_neo_forward_response_latency_millisecond` | Histogram | `tag`、`upstream`、`source`、`outcome` | 每次尝试的耗时（毫秒），`outcome` 为 `ok` 或 `error`；分桶覆盖 1ms~15s |
| `mosdns_neo_forward_thread` | Gauge | `tag`、`upstream` | 当前正在处理的上游请求数 |
| `mosdns_neo_forward_hedge_total` | Counter | `tag`、`upstream` | 加权选择触发对冲（`concurrent_when_low`）时额外发起的尝试次数 |
| `mosdns_neo_forward_upstream_rtt_millisecond` | Gauge | `tag`、`upstream` | 加权选择使用的成功 RTT EWMA（毫秒），`0` 表示尚无样本 |
| `mosdns_neo_forward_upstream_success_rate` | Gauge | `tag`、`upstream` | 加权选择使用的成功率 EWMA，`0` 表示尚无样本 |
| `mosdns_neo_forward_conn_opened_total`、`mosdns_neo_forward_conn_closed_total` | Counter | `tag`、`upstream` | 连接打开/关闭次数（QUIC 与 DoH3 不计入） |

> 与旧版相比：`query_total`、`err_total`、`response_latency_millisecond` 改为带 `source` 的标签向量，`err_total` 增加 `reason` 且包含响应校验失败与调用方取消，`response_latency_millisecond` 改为记录所有尝试并用 `outcome` 区分成功/失败，同时扩展分桶上限至 15000ms。
