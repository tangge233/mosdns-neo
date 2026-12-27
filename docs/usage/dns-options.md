# DNS 选项、TTL 与双栈

## `ecs_handler` — EDNS 客户端子网（ECS）

```yaml
- tag: ecs
  type: ecs_handler
  args:
    forward: true     # 转发客户端自带的 ECS
    send: true        # 用客户端真实地址生成 ECS
    preset: 1.2.3.4   # 固定 ECS 地址，优先级低于 forward，高于 send
    override: false   # 是否覆盖查询中已有的 ECS
    mask4: 24         # 默认 24
    mask6: 48         # 默认 48
```

行为：

1. 仅处理 `IN` 类查询，其他类别直接跳过。
2. 生成候选 ECS 的优先级如下：
   - `forward: true` 且客户端原始 OPT 记录带有 ECS：使用客户端 ECS，并保留原前缀长度。
   - 设置了 `preset`：使用 `preset`，按 `mask4` 或 `mask6` 生成。
   - `send: true` 且 `ClientAddr` 有效：使用客户端地址，按 `mask4` 或 `mask6` 生成。
3. 如果查询中已经存在 ECS 且 `override: false`，则不处理。`override: true` 时移除旧 ECS，并写入新候选。
4. 递归执行后续规则。如果本次写入的是转发的客户端 ECS，则会把上游响应 OPT 记录中的 ECS 复制到 `RespOpt` 并返回给客户端。

快速配置已废弃，仅保留兼容：`ecs [ip/mask] [ip2/mask]`。该写法只取第一个 IP 作为 `preset`，忽略掩码值并使用默认的 24/48，同时忽略第二个 IP。

---

## `ttl` — 修正响应 TTL

- 固定值：`ttl 60` 会把所有记录的 TTL（生存时间）设为 60，支持 `ttl 0`。
- 范围：`ttl 300-600` 会把低于 300 的 TTL 提升到 300，高于 600 的 TTL 降到 600。下界大于上界时会报配置错误。

只对已有响应生效，并忽略 EDNS0 OPT 记录。

---

## `forward_edns0opt` — 透传指定 EDNS0 选项

```yaml
exec: "forward_edns0opt 10"
```

- 参数为一个或多个十进制的 EDNS0 选项码。
- 这是递归执行器。执行前会把客户端 OPT 记录中匹配选项码的选项复制到查询 OPT。执行后会把上游响应 OPT 中匹配的选项复制到 `RespOpt`。如果目标 OPT 中已经存在相同选项码，则不会重复追加。
- 用于原样透传缓存插件没有专门处理的 EDNS 选项，例如 COOKIE 选项（编号 10）。

---

## `prefer_ipv4` 与 `prefer_ipv6` — 双栈优选

```yaml
- exec: prefer_ipv4
- exec: "$forward"
```

- 这是递归执行器，只处理恰好包含一个问题且类型为 `A` 或 `AAAA` 的查询。
- 当查询类型就是优选类型（`prefer_ipv4` 为 A，`prefer_ipv6` 为 AAAA）时，正常执行后续规则。如果响应中包含优选类型的记录，则将该域名标记 1 小时。
- 当查询类型不是优选类型时：
  - 如果已知该域名存在优选类型记录（缓存命中），直接返回空的 `NOERROR`（无错误）响应，并附带伪 SOA（起始授权）记录。
  - 否则并发执行原查询和一条优选类型的参考查询。如果参考查询命中优选记录，则屏蔽当前查询并返回空的 `NOERROR` 响应。否则返回原查询结果。等待参考查询的时间最多为 500 毫秒。
- 其他类型或多问题查询直接交给后续规则处理。
