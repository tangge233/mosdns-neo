# forward — 上游转发

```yaml
- tag: forward_main
  type: forward
  args:
    algorithm: smart_weighted  # random(默认) | serial | parallel | rtt_weighted | success_rate_weighted | smart_weighted；省略时默认 random
    algorithm_args:            # 仅传递当前 algorithm 的参数；不适用于该算法的字段会被忽略
      learning_rate: 0.2       # 加权算法，(0,1]，默认 0.2
      concurrent_when_low: 1   # 加权算法，>=0，默认 1；0 表示关闭对冲
      low_weight_ratio: 0.5    # 加权算法，(0,1]，默认 0.5
    # 以下为全局默认值，可被单个 upstream 覆盖
    socks5: "127.0.0.1:1080"
    so_mark: 255
    bind_to_device: eth0
    bootstrap: 223.5.5.5
    bootstrap_exec: my_bootstrap_seq
    bootstrap_version: 4       # 0/4 使用 A，6 使用 AAAA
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

**上游地址 `addr` 格式**：`[protocol://]host[:port][/path]`，省略协议时为 `udp`。

| 协议 | 默认端口 | 说明 |
| --- | --- | --- |
| `udp://` | 53 | UDP 查询；响应被截断（TC）时自动回退到 TCP。地址必须是 IP。 |
| `tcp://` | 53 | TCP DNS（支持连接复用；`enable_pipeline` 或 `tcp+pipeline://` 开启流水线）。 |
| `tls://` | 853 | DoT（`enable_pipeline` 或 `tls+pipeline://` 开启流水线）。 |
| `https://` | 443 | DoH（HTTP/1.1 + HTTP/2；`enable_http3` 或 `h3://` 使用 HTTP/3）。 |
| `quic://` 或 `doq://` | 853 | DoQ。 |

**上游通用参数**：

| 参数 | 说明 |
| --- | --- |
| `tag` | 上游标签，用于快速选择（`$forward_tag <tag...>`）、日志和指标。 |
| `addr` | 必填，上游地址。 |
| `dial_addr` | 实际拨号地址（可覆盖域名解析）；不改变 TLS SNI / HTTP Host。 |
| `idle_timeout` | 长连接空闲超时（秒）。TCP/DoT 默认 10s，DoH/DoH3/DoQ 默认 30s。 |
| `qps` | 该上游令牌桶限速（每秒查询数），0 表示不限速。 |
| `burst` | 令牌桶突发容量；`qps > 0` 且 `burst = 0` 时自动设为 1。 |
| `socks5` | SOCKS5 代理地址（UDP、DoH3、DoQ 不支持）。 |
| `so_mark` / `bind_to_device` | Linux 套接字选项 `SO_MARK` / `SO_BINDTODEVICE`。 |
| `bootstrap` | 用于解析上游域名的明文 DNS 服务器地址（`IP[:port]`，默认端口 53）。`system` 表示清空并使用系统解析。 |
| `bootstrap_exec` | 使用一个可执行插件（通常为 sequence）作为 bootstrap 解析器；与 `bootstrap` 互斥。 |
| `bootstrap_version` | `0`/`4`：解析 A；`6`：解析 AAAA。 |
| `enable_pipeline` | TCP/DoT 查询流水线（RFC 7766）；无回退，需确认上游支持。 |
| `enable_http3` | DoH 使用 HTTP/3；无回退。 |
| `insecure_skip_verify` | DoT/DoH/DoQ 跳过 TLS 证书校验。 |
| `max_conns` | 已废弃，无效果。 |

Bootstrap 说明：当上游 host 是域名时生效；解析结果按 TTL 更新（最短刷新间隔 5 分钟，失败 2 秒后重试，TTL 上限 3600 秒）。旧地址过期后会等待正在进行的刷新结果，刷新失败或超过宽限窗口则拒绝继续使用。DoH/DoQ 的 SNI/Host 仍使用 `addr` 中的域名。

DoH3 与 DoQ 客户端均使用标准 1-RTT 握手，不启用 0-RTT。DoQ 查询按 RFC 9250 使用 2 字节长度前缀并将消息 ID 置 0；若服务端返回非 0 消息 ID，会以 `DOQ_PROTOCOL_ERROR` 关闭连接。

**算法行为**：

| `algorithm` | 行为 |
| --- | --- |
| `random`（默认） | 随机打乱上游顺序后按顺序串行尝试，直到获得可用响应。 |
| `serial` | 按配置顺序串行尝试。 |
| `parallel` | 打乱后同时最多发起 `algorithm_args.concurrent` 个请求，采用第一个返回的可用响应（NOERROR 或 NXDOMAIN）。 |
| `rtt_weighted` | 按每个上游的 EWMA 延迟权重随机选择；低权重时按需对冲并发备用请求，失败后继续尝试其他上游。 |
| `success_rate_weighted` | 按每个上游的 EWMA 成功率权重随机选择；低权重时按需对冲并发备用请求，失败后继续尝试其他上游。 |
| `smart_weighted` | 按延迟权重与成功率权重的乘积随机选择；低权重时按需对冲并发备用请求，失败后继续尝试其他上游。 |

- 旧的 `algorithm: weighted` 已移除（破坏性配置变更），不再作为别名；请改用 `rtt_weighted`、`success_rate_weighted` 或 `smart_weighted`。
- 原顶层 `concurrent` 配置已移除（破坏性配置变更），请迁移到 `parallel` 的 `algorithm_args.concurrent`。
- `algorithm` 字段是算法选择的唯一依据，省略或为空时固定使用 `random`；`algorithm_args` 只提供参数，不参与算法推断。
- `algorithm_args` 承载当前 `algorithm` 所需的参数：`parallel` 使用 `concurrent`（默认 3），三个加权算法使用 `learning_rate`、`concurrent_when_low`、`low_weight_ratio`，`random`/`serial` 不使用任何参数。不适用于当前算法的字段会被忽略（例如加权算法下写 `concurrent` 不生效也不报错）；省略的字段使用默认值；当前算法适用参数的非法取值会导致启动失败。

**`algorithm_args` 参数**：

| 参数 | 适用算法 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `concurrent` | `parallel` | `3` | 同时发起的请求数，必须 `> 0`。 |
| `learning_rate` | 三个加权算法 | `0.2` | EWMA 更新系数 α，取值范围 `(0, 1]`。 |
| `concurrent_when_low` | 三个加权算法 | `1` | 触发对冲时额外并发发起的备用上游数量（取当前可用上游中权重最高者）；`>= 0`，`0` 表示关闭对冲。 |
| `low_weight_ratio` | 三个加权算法 | `0.5` | 主选权重 `<= low_weight_ratio × 当前可用最高权重` 时触发对冲；取值范围 `(0, 1]`。 |

**加权算法统计与权重**（内存态，进程重启后重置）：

- RTT EWMA：首次成功直接以样本初始化，此后按 `α × 新样本 + (1-α) × 旧值` 更新；默认 `α = 0.2`。失败不改变 RTT。
- 成功率 EWMA：初始先验为 `1.0`；成功记 `1`、失败记 `0`，按 `α × 结果 + (1-α) × 旧值` 更新。
- 延迟权重：`minRTT / ewmaRTT`（无 RTT 样本的上游取 `1`，即乐观探索）。
- 成功率权重：`max(successRate, 0.01)`（无记录的上游取 `1`）。
- `smart_weighted` 的权重为延迟权重与成功率权重的乘积。
- 对冲：加权算法先按权重随机选出主上游；若主选权重 `<= low_weight_ratio × 当前可用最高权重`，则同时向最多 `concurrent_when_low` 个权重最高的其他未尝试上游发起请求（权重相同按配置顺序），采纳首个可用响应，其余请求随查询取消。主选权重高于该比例时不发起备用请求。
- 可用响应定义为 `Rcode == NOERROR` 或 `NXDOMAIN`；其他 rcode 视为失败并尝试下一个上游，若所有上游都未返回可用响应，则返回最后一个收到的响应；全部网络失败时返回错误（入口表现为 SERVFAIL）。
- 每次查询整体受 5 秒超时约束；所有上游都被限速时会在截止时间内等待令牌，超时则失败。
- 上游响应会校验事务 ID、QR、opcode、question 等，非法响应按失败处理并记录日志。

**快速配置**：

```yaml
exec: forward 223.5.5.5 https://1.1.1.1/dns-query   # 匿名 forward，仅 addr
exec: "$forward_main ali cloudflare"                 # 选用已有 forward 的指定上游
exec: "$forward_main"                                # 使用全部上游
```

**指标**（仅 `tag` 非空的上游注册）：`mosdns_neo_forward_query_total`、`mosdns_neo_forward_err_total`、`mosdns_neo_forward_thread`、`mosdns_neo_forward_response_latency_millisecond`、`mosdns_neo_forward_conn_opened_total`、`mosdns_neo_forward_conn_closed_total`，标签 `tag`（forward 插件 tag）与 `upstream`（上游 tag）。
