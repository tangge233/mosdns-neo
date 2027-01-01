# cache — 缓存

```yaml
- tag: cache
  type: cache
  args:
    size: 40960             # 最大条目数，默认 1024，内部按分片精确分配总容量
    algorithm: sieve        # 淘汰算法：sieve（默认） | clock | wtinylfu
    lazy_cache_ttl: 86400   # 记录 TTL 过期后的额外惰性缓存时长（秒），0 或未设置表示关闭
    lazy_update_qps: 20      # 后台惰性刷新速率上限（次/秒），默认 20，显式设为 0 可关闭后台刷新
    lazy_update_concurrent: 16 # 后台惰性刷新最大并发数，默认 16，范围 [1, 64]
    lazy_update_retry_interval: 30 # 刷新失败后同一键的冷却时间（秒），默认 30
    lazy_max_retry: 3       # 同一键连续后台刷新失败次数上限，默认 3，耗尽后令缓存槽过期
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
  - 实际记录 TTL 和缓存保留时间最多被截断到 10 年，与 dump 的安全校验上限一致。
- 当 `lazy_cache_ttl > 0` 时，它表示**记录 TTL 过期后额外保留的时间**（不是缓存总寿命）：缓存槽位的保留时间为 `记录 TTL + lazy_cache_ttl`，适用于所有可缓存响应（包括 `NXDOMAIN`、`SERVFAIL` 和空回答的 `NOERROR`）。命中过期条目时返回旧响应，并将响应 TTL 改为 5 秒，同时在后台按缓存键去重刷新，刷新超时取顶层 `query_timeout`（默认 10 秒）。为避免大量过期条目同时刷新冲垮上游，后台刷新受三重限制：按 `lazy_update_qps` 限速（默认 20 次/秒，显式 `0` 表示完全关闭后台刷新，仅返回旧响应）、按 `lazy_update_concurrent` 限制并发（默认 16，上限 64）、按 `lazy_update_retry_interval` 对失败键冷却（默认 30 秒，避免故障期间反复重试），并按 `lazy_max_retry` 限制同一键连续失败次数（默认 3）。冷却期内被跳过的命中仍返回旧响应；连续失败达到 `lazy_max_retry` 时会直接令该缓存槽过期，后续查询按普通缓存未命中走前台回源，不再为该键启动后台刷新；前台成功写回新响应会重置失败计数。关闭时会取消并等待正在执行的刷新任务。
- 常规命中会按存储时间递减记录 TTL。
- 命中后仍会执行后续规则链。**因此常见写法是在 cache 之后检查 `has_resp` 并执行 `accept`**，否则后续 forward 会再次查询：

```yaml
- exec: "$cache"
- matches: [has_resp]
  exec: accept
- exec: "$forward"
```

- 容量达到 `size` 时按 `algorithm` 选择淘汰策略；三种算法使用同一套 TTL 过期语义和分片结构：

| 算法 | 行为 | 命中路径 | 适用于 |
| --- | --- | --- | --- |
| `sieve`（默认） | 单 FIFO 队列 + visited 位，命中只置位，淘汰手从队尾向队头清位并淘汰首个未访问条目 | 读锁 + 原子位，不移动队列 | 平衡命中率、实现复杂度和吞吐 |
| `clock` | 环形队列 + reference 位，命中只置位，淘汰手循环给第二次机会；新条目 reference 位置 1 | 读锁 + 原子位，不移动环形队列 | 追求极致吞吐和较低元数据开销 |
| `wtinylfu` | 约 1% LRU 窗口 + 主缓存 SLRU（protected 上限约 80%，其余 probation）；主缓存未满时窗口淘汰候选直接进入 probation，主缓存满时需在 4-bit Count-Min Sketch 频率估计上严格高于 probation 淘汰候选才准入；频率草图按当前分片容量约每缓存条目 4~8 字节，并在约 10 倍容量的访问样本后减半老化；每分片窗口大小为 `max(1, ceil(分片容量/100))` | 分片写锁 + 更新 LRU/SLRU 链表与频率草图 | 追求更高命中率，可接受低于 CLOCK/SIEVE 的吞吐和额外草图内存 |

- 不支持 `arc`；旧配置若写 `algorithm: arc` 会在启动时得到明确错误，请改用 `wtinylfu`、`sieve` 或 `clock`。省略 `algorithm` 时默认使用 `sieve`；如需优先吞吐可显式配置 `clock`。
- 读取过期条目按 miss 处理；后台每 10 秒每个分片增量扫描最多 1024 个槽位回收过期条目。容量淘汰严格按所选算法进行，不保证在淘汰前全局扫描所有已过期条目；被策略选中的过期条目也可能直接淘汰。
- 配置 `dump_file` 时，启动会加载 dump 文件。每隔 `dump_interval` 秒，在至少 1024 个键发生变化时自动执行 dump。退出时总是执行 dump（会等待正在执行的 lazy 刷新取消或完成）。dump 文件采用 gzip 压缩的 Protocol Buffers（Protobuf）格式，文件头标记为 `mosdns_neo_cache_v3`。写入时先写入同目录临时文件，再进行原子重命名。
- 读取 dump 时校验过期时间范围（拒绝负数、超过当前时间 10 年的值），已过期条目会被跳过；所有块校验成功后才提交到缓存，加载失败不会留下部分数据。dump 不持久化算法内部状态（窗口/SLRU 分段、访问位、频率草图），重启后按加载时的 `put` 顺序重建当前 `algorithm` 的状态；旧版本中缓存保留时间早于记录过期时间的条目会在加载时按缓存保留时间截断。
- `lazy_cache_ttl` 与 `dump_interval` 的上限均为 `315360000` 秒（10 年）；`lazy_cache_ttl` 不能为负数，超过上限会在启动时报错。`lazy_update_qps` 须为 `>= 0` 的有限数；`lazy_update_concurrent` 须在 `[1, 64]`；`lazy_update_retry_interval` 须在 `[1, 3600]`；`lazy_max_retry` 须在 `[1, 100]`，非法值会在启动时报错。
- 快速配置：`cache [size]`。该方式使用默认 `sieve` 算法，不注册指标和 API，也不支持惰性缓存与 dump。

**API**（仅在配置为具名插件时提供）：

| 方法与路径 | 功能 |
| --- | --- |
| `POST /plugins/<tag>/flush` | 清空缓存（同时重置所选算法状态）。 |
| `GET /plugins/<tag>/dump` | 下载当前缓存 dump 文件，类型为 `application/octet-stream`。 |
| `POST /plugins/<tag>/load_dump` | 上传 dump 文件并载入缓存。请求体上限 128 MiB。解压后数据上限为 512 MiB，最多 1,048,576 条；校验失败时不会部分载入。 |

**指标**：均带 `tag` 标签。

| 指标 | 类型 | 额外标签 | 说明 |
| --- | --- | --- | --- |
| `mosdns_neo_cache_query_total` | Counter | — | 进入缓存插件的查询总数 |
| `mosdns_neo_cache_hit_total` | Counter | — | 命中总数（包含 lazy hit） |
| `mosdns_neo_cache_lazy_hit_total` | Counter | — | 命中过期但仍在 `lazy_cache_ttl` 保留期内的条目数 |
| `mosdns_neo_cache_size_current` | Gauge | — | 当前缓存条目数 |
| `mosdns_neo_cache_lazy_update_total` | Counter | — | 启动的后台刷新总数 |
| `mosdns_neo_cache_lazy_update_err_total` | Counter | — | 失败的后台刷新总数 |
| `mosdns_neo_cache_lazy_update_exhausted_total` | Counter | — | 因达到 `lazy_max_retry` 而被过期的缓存槽数量 |
| `mosdns_neo_cache_lazy_update_skipped_total` | Counter | `reason` | 未启动的后台刷新；`reason` 为 `disabled`、`cooldown`、`inflight`（同键已有刷新）、`concurrency`（达到并发上限）、`rate_limit`（限速）或 `closing` |
| `mosdns_neo_cache_lazy_update_inflight` | Gauge | — | 当前正在执行的后台刷新数量 |

> 与旧版相比：`lazy_update_skipped_total` 新增 `reason` 标签；新增 `lazy_update_inflight`。
