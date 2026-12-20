# 示例与注意事项

```yaml
log:
  level: info

api:
  http: 127.0.0.1:9091

plugins:
  # ---------- 数据集合 ----------
  - tag: cn_domains
    type: domain_set
    args:
      exps:
        - example.cn
      files:
        - /etc/mosdns/rule/cn_domains.txt

  - tag: local_hosts
    type: hosts
    args:
      entries:
        - router.lan 192.168.1.1
      files:
        - /etc/mosdns/rule/hosts.txt

  # ---------- 缓存 / ECS / 限速 ----------
  - tag: shared_cache
    type: cache
    args:
      size: 40960
      lazy_cache_ttl: 86400
      dump_file: /etc/mosdns/cache.dump
      dump_interval: 600

  - tag: ecs
    type: ecs_handler
    args:
      forward: true
      send: true
      override: false
      mask4: 24
      mask6: 48

  - tag: rl
    type: rate_limiter
    args:
      qps: 50
      burst: 100
      mask4: 32
      mask6: 48

  # ---------- 上游 ----------
  - tag: forward_cn
    type: forward
    args:
      algorithm: parallel
      algorithm_args:
        concurrent: 2
      upstreams:
        - tag: ali
          addr: udp://223.5.5.5
          qps: 100
          burst: 200
        - tag: dnspod
          addr: tls://1.12.12.12

  - tag: forward_intl
    type: forward
    args:
      algorithm: smart_weighted
      algorithm_args:
        learning_rate: 0.2
        concurrent_when_low: 1
        low_weight_ratio: 0.5
      upstreams:
        - tag: cloudflare
          addr: https://1.1.1.1/dns-query
        - tag: google
          addr: h3://8.8.8.8/dns-query

  # ---------- 分流 sequence ----------
  - tag: seq_cn
    type: sequence
    args:
      - matches:
          - qname $cn_domains
        exec: "$forward_cn"

  - tag: seq_intl
    type: sequence
    args:
      - matches: []
        exec: "$forward_intl"

  - tag: fallback_main
    type: fallback
    args:
      primary: seq_cn
      secondary: seq_intl
      threshold: 500
      always_standby: false

  # ---------- 主链 ----------
  - tag: main
    type: sequence
    args:
      - matches: ["$rl"]
        exec: reject 5
      - matches: []
        exec: "$ecs"
      - matches: []
        exec: "$shared_cache"
      - matches: [has_resp]
        exec: accept
      - matches: []
        exec: "$local_hosts"
      - matches: [has_resp]
        exec: accept
      - matches: []
        exec: "$fallback_main"

  # ---------- 服务端 ----------
  - tag: udp_in
    type: udp_server
    args:
      entry: main
      listen: 127.0.0.1:53

  - tag: tcp_in
    type: tcp_server
    args:
      entry: main
      listen: 127.0.0.1:53
      idle_timeout: 10
```

说明：

- `seq_cn` 对非 `cn_domains` 查询不产生响应，`fallback_main` 会视为主分支失败并触发 `seq_intl`。
- `cache` 命中后仍执行后续规则，因此紧接 `has_resp` → `accept`。
- `ecs` 是递归执行器，会包裹缓存与后续转发，并在返回前把上游 ECS 应答复制给客户端。
- 插件引用位于声明之后，顺序不能颠倒。


---

## 常见注意事项

1. **配置严格模式**：顶层和插件 `args` 的未知字段都会导致启动失败。
2. **插件顺序**：引用型插件（`sequence` 中的 `$tag`、`fallback` 的 primary/secondary、`domain_set`/`ip_set` 的 `sets`、服务端 `entry`、`forward` 的 `bootstrap_exec` 等）必须在引用之前定义；`include` 文件先于主文件加载。
3. **全局超时**：入口查询固定 5 秒超时；`forward` 单次查询也受 5 秒约束；`cache` 惰性刷新独立使用 5 秒超时。
4. **缓存与后续规则**：`cache` 命中后仍会执行后续规则，必须显式 `has_resp → accept`。
5. **快速执行器与插件类型区分**：`black_hole`、`ttl`、`debug_print`、`drop_resp`、`query_summary`、`metrics_collector`、`forward_edns0opt`、`prefer_ipv4`/`prefer_ipv6`、`mark` 没有独立的 `type` 注册，只能在 `sequence` 中内联使用；`rate_limiter` 只能作为具名插件并用 `$tag` 引用为匹配器。
6. **平台差异**：`so_mark`/`bind_to_device` 仅在 Linux 生效。
7. **TLS 证书**：`tcp_server`/`http_server` 同时配置 `cert` 与 `key` 才启用 TLS；`quic_server` 必须配置。
8. **服务端默认值**：`udp_server`/`tcp_server`/`http_server`/`quic_server` 建议始终显式写 `listen`；`tcp_server` 的 `idle_timeout` 省略时为 10 秒，`http_server` 建议显式配置 `idle_timeout`（否则空闲超时会回退到内部 1 秒 `ReadTimeout`）。
9. **DoH 客户端要求**：GET 必须带 `Accept: application/dns-message`，POST 必须带 `Content-Type: application/dns-message`。
10. **ECS 优先级**：`forward` > `preset` > `send`；仅处理 IN 类查询；`override` 决定是否替换已有 ECS；只有转发客户端原始 ECS 时才回传上游 ECS 应答。
