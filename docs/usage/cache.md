# cache — 缓存

```yaml
- tag: cache
  type: cache
  args:
    size: 40960             # 最大条目数，默认 1024，内部按分片精确分配总容量
    lazy_cache_ttl: 86400   # 过期后的惰性缓存时长（秒），0 或未设置表示关闭
    dump_file: cache.dump   # 可选，持久化文件
    dump_interval: 600      # 自动 dump 间隔（秒），默认 600
```

- 仅缓存操作码（Opcode）为 `QUERY`、恰好包含 1 个问题且不是响应报文的查询。
- 缓存键包含发往上游的完整查询报文（问题、标志位，以及此前插件添加的 EDNS（DNS 扩展机制）选项，例如 EDNS 客户端子网（ECS））和客户端原始 EDNS0 OPT 记录。不同的 ECS 选项、DNSSEC OK（DO）标志或 EDNS 请求相互隔离。
- 不缓存截断（TC）标志为 1 的响应。
- 缓存 TTL（生存时间）规则：
  - `NOERROR` 且存在回答（Answer）记录：取所有记录中最小的 TTL。
  - `NOERROR` 且回答为空：取 `min(最小 TTL, 300)` 秒。没有任何记录时取 0，不缓存。
  - `NXDOMAIN`：固定 30 秒。
  - `SERVFAIL`：固定 5 秒。
  - 其他响应码：不缓存。
- 当 `lazy_cache_ttl > 0` 时，缓存条目在记录 TTL 过期后仍会保留。命中过期条目时返回旧响应，并将 TTL 改为 5 秒，同时在后台按缓存键去重刷新，刷新超时为 5 秒。同一个缓存键同时只允许一个刷新任务，全局最多有 64 个刷新任务并发执行。达到全局上限时，本次命中仍返回旧响应，但不启动新的刷新，等待后续查询再触发。
- 常规命中会按存储时间递减记录 TTL。
- 命中后仍会执行后续规则链。**因此常见写法是在 cache 之后检查 `has_resp` 并执行 `accept`**，否则后续 forward 会再次查询：

```yaml
- exec: "$cache"
- matches: [has_resp]
  exec: accept
- exec: "$forward"
```

- 容量达到 `size` 时，优先淘汰已过期条目。如果没有过期条目，则按近似 CLOCK（时钟）算法采样淘汰。
- 配置 `dump_file` 时，启动会加载 dump 文件。每隔 `dump_interval` 秒，在至少 1024 个键发生变化时自动执行 dump。退出时总是执行 dump。dump 文件采用 gzip 压缩的 Protocol Buffers（Protobuf）格式，文件头标记为 `mosdns_neo_cache_v3`。写入时先写入同目录临时文件，再进行原子重命名。
- 快速配置：`cache [size]`。该方式不注册指标和 API，也不支持惰性缓存与 dump。

**API**（仅在配置为具名插件时提供）：

| 方法与路径 | 功能 |
| --- | --- |
| `POST /plugins/<tag>/flush` | 清空缓存。 |
| `GET /plugins/<tag>/dump` | 下载当前缓存 dump 文件，类型为 `application/octet-stream`。 |
| `POST /plugins/<tag>/load_dump` | 上传 dump 文件并载入缓存。请求体上限 128 MiB。解压后数据上限为 512 MiB，最多 1,048,576 条。 |

**指标**：`mosdns_neo_cache_query_total`、`mosdns_neo_cache_hit_total`、`mosdns_neo_cache_lazy_hit_total`、`mosdns_neo_cache_size_current`。标签为 `tag`。
