# 分流策略

## `rate_limiter` — 客户端限速（匹配器）

```yaml
- tag: rl
  type: rate_limiter
  args:
    qps: 20       # 每秒查询数（QPS），默认 20
    burst: 40     # 突发容量，默认 40
    mask4: 32     # IPv4 聚合掩码，默认 32，即按单个 IP 地址限速
    mask6: 48     # IPv6 聚合掩码，默认 48
```

在 `sequence` 中作为匹配器使用。请求被允许时返回真，超过限制时返回假：

```yaml
- matches: ["$rl"]
  exec: reject 5
```

- 按掩码聚合后的客户端地址分桶，执行令牌桶限流。
- 无法获取客户端地址时直接返回真，即放行请求。
- 该插件只实现 `Matcher` 接口，不能作为 `exec` 执行。

---

## `fallback` — 主备回退

```yaml
- tag: fallback_main
  type: fallback
  args:
    primary: seq_primary       # 主可执行插件 tag
    secondary: seq_secondary   # 备用可执行插件 tag
    threshold: 500             # 快速回退阈值（毫秒），默认 500
    always_standby: false      # 备用分支是否立即并发执行
```

- `primary` 与 `secondary` 是已定义的可执行插件 tag，通常是 `sequence`，也可以是 `forward` 等。
- 主分支和备用分支分别在独立的上下文副本上执行，各自最多执行 5 秒，或受调用方更短截止时间的限制。返回错误或没有响应都视为失败。
- `always_standby: false` 时，备用分支会等待主分支失败（返回错误或没有响应），或者等待超过 `threshold` 毫秒后才启动。
- `always_standby: true` 时，备用分支立即并发执行，但它的结果要等到主分支成功、失败或超过 `threshold` 毫秒后，才提交参与比较。
- 主分支成功时，优先采用主分支响应。若主分支失败，或在超过阈值后仍未完成而备用分支已产生响应，则采用备用响应。备用分支的完整上下文，包括查询与响应的 EDNS（DNS 扩展机制）状态，会复制回当前查询。两个分支都失败时返回错误，入口最终表现为 `SERVFAIL`（服务器故障）。
