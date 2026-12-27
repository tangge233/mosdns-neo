# 辅助执行器

## `black_hole` — 直接应答

```yaml
exec: "black_hole 0.0.0.0 ::"
```

- 参数为至少一个 IPv4 或 IPv6 地址。
- 对恰好包含一个问题且类别为 `IN` 的查询：如果类型为 `A` 且配置了 IPv4 地址，则返回所有 IPv4 地址，TTL（生存时间）为 300。如果类型为 `AAAA` 且配置了 IPv6 地址，则返回所有 IPv6 地址，TTL 为 300。
- 其他情况不设置响应，继续执行后续规则。

---

## `drop_resp` — 丢弃已有响应

清空当前查询上下文中的响应，然后继续执行后续规则。通常与 `has_resp` 匹配器配合使用，用于在特定条件下走后续链路重新获取响应。

---

## `debug_print` — 调试打印

```yaml
exec: "debug_print some message"
```

作为普通执行器，在当前位置以 INFO（信息）级别打印当前查询。如果已有响应，也会打印响应。省略消息时标题为 `debug print`。

---

## `query_summary` — 查询摘要日志

```yaml
exec: "query_summary my summary"
```

这是递归执行器：先执行后续规则，完成后以 INFO（信息）级别输出摘要及执行错误。摘要字段包括查询唯一标识（`uqid`）、客户端地址、查询名、查询类型、查询类别、响应码和耗时。省略标题时标题为 `query summary`。

---

## `metrics_collector` — 链路指标

```yaml
exec: "metrics_collector my_chain"
```

这是递归执行器，用于统计后续链路的请求总数、错误数、并发处理中的查询数和响应延迟。`name` 为必填项，且在同一注册表中必须唯一。

指标标签为 `name`，指标包括 `mosdns_neo_metrics_collector_query_total`、`mosdns_neo_metrics_collector_err_total`、`mosdns_neo_metrics_collector_thread`、`mosdns_neo_metrics_collector_response_latency_millisecond`。

---

## `sleep` — 延迟

```yaml
exec: "sleep 200"   # 毫秒
```

- 作为插件配置时，类型为 `sleep`，通过 `args.duration` 指定毫秒数。
- 预设插件 tag 为 `_sleep_500ms`，在 `sequence` 中可用 `exec: "$_sleep_500ms"` 引用。
- 等待期间如果查询上下文被取消，会提前返回。
