# cache — 缓存

```yaml
- tag: cache
  type: cache
  args:
    size: 40960             # 最大条目数，默认 1024（内部按分片精确分配总容量）
    lazy_cache_ttl: 86400   # 过期后的惰性缓存时长（秒），0/不设置表示关闭
    dump_file: cache.dump   # 可选，持久化文件
    dump_interval: 600      # 自动 dump 间隔（秒），默认 600
```

- 仅缓存：`Opcode == QUERY`、恰好 1 个问题、非响应包。
- 缓存键包含发往上游的完整查询报文（问题、flags、此前插件添加的 EDNS 选项如 ECS）以及客户端原始 OPT；不同 ECS/DO/EDNS 请求相互隔离。
- 不缓存 `TC=1` 的响应。
- 缓存 TTL 规则：
  - `NOERROR` 且有 Answer：取所有记录最小 TTL。
  - `NOERROR` 且 Answer 为空：取 `min(最小TTL, 300)` 秒；没有任何记录时为 0，不缓存。
  - `NXDOMAIN`：固定 30 秒。
  - `SERVFAIL`：固定 5 秒。
  - 其他 rcode：不缓存。
- `lazy_cache_ttl > 0` 时，缓存条目在记录 TTL 过期后仍保留；命中过期条目时返回旧响应（TTL 改为 5 秒），并在后台按 key 去重刷新（刷新超时 5 秒）。同一 key 同时只刷新一次，全局最多 64 个刷新任务并发执行；达到上限时该次命中仍返回旧响应，但不启动新的刷新，等待下次查询再触发。
- 常规命中会按存储时间递减记录 TTL。
- 命中后仍会执行后续规则链；**因此常见写法是在 cache 后检查 `has_resp` 并 `accept`**，否则后续 forward 会再次查询：

```yaml
- exec: "$cache"
- matches: [has_resp]
  exec: accept
- exec: "$forward"
```

- 容量达到 `size` 时，优先淘汰已过期条目，否则按近似 CLOCK 采样淘汰。
- 配置 `dump_file` 时：启动加载 dump；每 `dump_interval` 秒（有至少 1024 个变更键时）自动 dump；退出时总是 dump。dump 为 gzip 压缩 protobuf，文件头标记 `mosdns_neo_cache_v3`；写文件先写同目录临时文件再原子重命名。
- 快速配置：`cache [size]`（不注册指标和 API，不支持 lazy/dump）。

**API**（配置为具名插件时）：

| 方法与路径 | 功能 |
| --- | --- |
| `POST /plugins/<tag>/flush` | 清空缓存。 |
| `GET /plugins/<tag>/dump` | 下载当前缓存 dump（application/octet-stream）。 |
| `POST /plugins/<tag>/load_dump` | 上传 dump 载入缓存；请求体上限 128 MiB，解压后数据上限 512 MiB、最多 1,048,576 条。 |

**指标**：`mosdns_neo_cache_query_total`、`mosdns_neo_cache_hit_total`、`mosdns_neo_cache_lazy_hit_total`、`mosdns_neo_cache_size_current`（标签 `tag`）。