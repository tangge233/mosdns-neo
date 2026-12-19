# DNS 选项、TTL 与双栈

## `ecs_handler` — EDNS Client Subnet

```yaml
- tag: ecs
  type: ecs_handler
  args:
    forward: true     # 转发客户端自带的 ECS
    send: true        # 用客户端真实地址生成 ECS
    preset: 1.2.3.4   # 固定 ECS 地址（优先级低于 forward，高于 send）
    override: false   # 是否覆盖查询中已有的 ECS
    mask4: 24         # 默认 24
    mask6: 48         # 默认 48
```

行为：

1. 仅处理 `IN` 类查询；其他类直接跳过。
2. 生成候选 ECS 的优先级：
   - `forward: true` 且客户端原始 OPT 带 ECS：使用客户端 ECS（保留原前缀长度）。
   - 设置了 `preset`：用 `preset` 按 `mask4`/`mask6` 生成。
   - `send: true` 且 `ClientAddr` 有效：用客户端地址按 `mask4`/`mask6` 生成。
3. 若查询中已存在 ECS 且 `override: false`，不处理；`override: true` 时移除旧 ECS 并写入新候选。
4. 递归执行后续规则；若本次写入的是转发的客户端 ECS，会把上游响应 OPT 中的 ECS 复制到 `RespOpt` 返回给客户端。

快速配置（已废弃，仅保留兼容）：`ecs [ip/mask] [ip2/mask]` —— 只取第一个 IP 作为 `preset`，掩码值被忽略（使用默认 24/48），第二个 IP 被忽略。


---

## `ttl` — 修正响应 TTL

- 固定值：`ttl 60`（所有记录 TTL 设为 60，支持 `ttl 0`）。
- 范围：`ttl 300-600`（低于 300 提升到 300，高于 600 降到 600；下界大于上界会报配置错误）。

只对已有响应生效，忽略 OPT 记录。


---

## `forward_edns0opt` — 透传指定 EDNS0 选项

```yaml
exec: "forward_edns0opt 10"
```

- 参数为一个或多个十进制 EDNS0 Option Code。
- 递归执行器：执行前将客户端 OPT 中匹配选项码的选项复制到查询 OPT；执行后将上游响应 OPT 中匹配的选项复制到 `RespOpt`。若目标 OPT 中已有相同 code，则不会重复追加。
- 用于原样透传缓存不具备专属处理的 EDNS 选项（如 COOKIE code 10）。


---

## `prefer_ipv4` / `prefer_ipv6` — 双栈优选

```yaml
- exec: prefer_ipv4
- exec: "$forward"
```

- 递归执行器，只处理单问题且为 `A`/`AAAA` 的查询。
- 当查询类型就是优选类型（`prefer_ipv4` 为 A，`prefer_ipv6` 为 AAAA）时：正常执行后续规则，若响应中含优选类型记录，则把该域名标记 1 小时。
- 当查询类型不是优选类型时：
  - 若已知该域名存在优选类型（缓存命中），直接返回空的 NOERROR 响应（附伪 SOA）。
  - 否则并发执行原查询和一条优选类型参考查询：参考查询命中优选记录则屏蔽当前查询并返回空 NOERROR；否则返回原查询结果。等待参考查询最多 500ms。
- 其他类型/多问题查询直接交给后续规则。
