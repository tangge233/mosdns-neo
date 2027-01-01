# 示例与注意事项

下面的完整示例使用了 EDNS 客户端子网（ECS）功能。ECS 指 EDNS Client Subnet。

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

  # ---------- 缓存、ECS 与限速 ----------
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

- `seq_cn` 对不匹配 `cn_domains` 的查询不产生响应，`fallback_main` 会视为主分支失败并触发 `seq_intl`。
- `cache` 命中后仍会执行后续规则，因此后面紧跟 `has_resp` 和 `accept`。
- `ecs` 是递归执行器，会包裹缓存与后续转发，并在返回前把上游响应中的 ECS 复制给客户端。
- 插件引用必须位于被引用插件声明之后，顺序不能颠倒。

---

## 常见注意事项

1. **配置严格模式**：顶层配置和插件 `args` 中出现未知字段都会导致启动失败。
2. **插件顺序**：引用型插件（`sequence` 中的 `$tag`、`fallback` 的 `primary` 与 `secondary`、`domain_set` 与 `ip_set` 的 `sets`、服务端的 `entry`、`forward` 的 `bootstrap_exec` 等）必须在引用之前定义。`include` 中的文件先于主文件加载。
3. **全局超时**：入口查询、`forward` 单次转发与 `cache` 惰性刷新共用顶层 `query_timeout`（默认 10 秒，可通过配置调整，范围 1~300 秒）。`cache` 的惰性刷新另受 `lazy_update_qps`（默认 20 次/秒）、`lazy_update_concurrent`（默认 16）与失败冷却 `lazy_update_retry_interval`（默认 30 秒）、连续失败上限 `lazy_max_retry`（默认 3，耗尽后令该缓存槽过期走前台回源）约束。
4. **缓存与后续规则**：`cache` 命中后仍会执行后续规则，必须显式安排 `has_resp` 匹配后接 `accept`。
5. **快速执行器与插件类型区分**：`black_hole`、`ttl`、`debug_print`、`drop_resp`、`query_summary`、`metrics_collector`、`forward_edns0opt`、`prefer_ipv4` 与 `prefer_ipv6` 以及 `mark` 没有独立的 `type` 注册，只能在 `sequence` 中内联使用。`rate_limiter` 只能作为具名插件定义，并通过 `$tag` 作为匹配器引用。
6. **平台差异**：`so_mark` 和 `bind_to_device` 仅在 Linux 上生效。
7. **TLS（传输层安全）证书**：`tcp_server` 和 `http_server` 只有在同时配置 `cert` 与 `key` 时才启用 TLS。`quic_server` 必须配置证书。
8. **服务端默认值**：建议始终显式配置 `udp_server`、`tcp_server`、`http_server` 和 `quic_server` 的 `listen`。`tcp_server` 的 `idle_timeout` 省略时为 10 秒。`http_server` 的 `idle_timeout` 省略时为 30 秒，建议显式配置。
9. **DoH（DNS over HTTPS）请求要求**：GET 请求必须携带 `Accept: application/dns-message`，POST 请求必须携带 `Content-Type: application/dns-message`。
10. **ECS 优先级**：ECS 候选来源的优先级为 `forward` 高于 `preset`，`preset` 高于 `send`。只处理 `IN` 类查询。`override` 决定是否替换已有 ECS 选项。只有转发客户端原始 ECS 时，才会回传上游的 ECS 应答。
