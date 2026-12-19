# 分流策略

## `rate_limiter` — 客户端限速（匹配器）

```yaml
- tag: rl
  type: rate_limiter
  args:
    qps: 20       # 默认 20
    burst: 40     # 默认 40
    mask4: 32     # IPv4 聚合掩码，默认 32（按单 IP）
    mask6: 48     # IPv6 聚合掩码，默认 48
```

在 sequence 中作为匹配器使用，允许请求时命中为 true，超限为 false：

```yaml
- matches: ["$rl"]
  exec: reject 5
```

- 按掩码后的客户端地址分桶做令牌桶限流。
- 无法获取客户端地址时直接返回 true（放行）。
- 该插件只实现 `Matcher`，不能作为 `exec` 执行。


---

## `fallback` — 主备回退

```yaml
- tag: fallback_main
  type: fallback
  args:
    primary: seq_primary       # 主可执行插件 tag
    secondary: seq_secondary   # 备用可执行插件 tag
    threshold: 500             # 快速回退阈值（毫秒），默认 500
    always_standby: false      # 备用是否立即并发执行
```

- `primary` / `secondary` 是已定义的可执行插件 tag（通常是 `sequence`，也可以是 `forward` 等）。
- 主备各自在独立副本上执行，各自最多 5 秒（或调用方更短的截止时间）；返回错误或没有响应视为失败。
- `always_standby: false` 时，备用分支等待主分支失败（错误或无响应）或超过 `threshold` 毫秒后才启动。
- `always_standby: true` 时备用分支立即并发执行，但在主分支成功/失败或超过 `threshold` 毫秒之后才提交其结果参与竞争。
- 主分支成功时优先采用主分支响应；主分支失败或超过阈值仍未完成并产生备用响应时采用备用响应（备用的完整上下文，包括查询/响应 EDNS 状态，会复制回当前查询）。都失败时返回错误（入口表现为 SERVFAIL）。
