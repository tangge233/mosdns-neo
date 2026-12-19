# 辅助执行器

## `black_hole` — 直接应答

```yaml
exec: "black_hole 0.0.0.0 ::"
```

- 参数为至少一个 IPv4/IPv6 地址。
- 对单问题且为 `IN` 类的查询：`A` 且有 IPv4 时返回所有 IPv4（TTL 300）；`AAAA` 且有 IPv6 时返回所有 IPv6（TTL 300）。
- 其他情况不设置响应，继续后续规则。


---

## `drop_resp` — 丢弃已有响应

清空当前响应（`qCtx.R() = nil`），继续后续规则。通常与 `has_resp` 判断配合，用于在特定条件下走后续链路重新获取响应。


---

## `debug_print` — 调试打印

```yaml
exec: "debug_print some message"
```

作为普通执行器，在当前位置以 INFO 级别打印当前查询；若已有响应也打印响应。省略消息时为 `debug print`。


---

## `query_summary` — 查询摘要日志

```yaml
exec: "query_summary my summary"
```

递归执行器：先执行后续规则，完成后以 INFO 级别输出摘要（`uqid`、client、`qname`、`qtype`、`qclass`、`rcode`、`elapsed`）及执行错误。省略标题时为 `query summary`。


---

## `metrics_collector` — 链路指标

```yaml
exec: "metrics_collector my_chain"
```

递归执行器：统计后续链路的请求总数、错误数、并发线程数和响应延迟。`name` 必填且在同一注册表中唯一。

指标（标签 `name`）：`mosdns_neo_metrics_collector_query_total`、`mosdns_neo_metrics_collector_err_total`、`mosdns_neo_metrics_collector_thread`、`mosdns_neo_metrics_collector_response_latency_millisecond`。


---

## `sleep` — 延迟

```yaml
exec: "sleep 200"   # 毫秒
```

- 作为插件配置：`type: sleep`，`args.duration`（毫秒）。
- 预设插件 tag：`_sleep_500ms`，在 sequence 中用 `exec: "$_sleep_500ms"` 引用。
- 阻塞期间响应上下文取消会提前返回。
