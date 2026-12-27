# 规则与 sequence

## `sequence` 插件

```yaml
- tag: main
  type: sequence
  args:
    - matches:                 # 可选，多个条件之间为逻辑与关系，省略或空列表表示始终匹配
        - "qname $my_domain_set"
        - "!has_resp"
      exec: "$forward_a"       # 必填，可以是 $tag 或 <type> args
```

规则按顺序逐条执行：

- 先依次判断 `matches` 中的条件。任一条件为假时跳过该规则。
- 所有条件都为真时执行 `exec`。
- 普通执行器（`Executable`）执行后继续执行下一条规则。
- 递归执行器（`RecursiveExecutable`，例如 `cache`、`ecs_handler`、`prefer_ipv4`、`redirect` 等）会接收剩余规则链 `next`，并自行决定何时调用 `next.ExecNext(...)`。如果它没有调用，规则链在此结束。
- `exec` 返回错误时，整个查询以 `SERVFAIL`（服务器故障）结束。

### 引用已有插件

- `$tag`：引用已定义的插件。用于 `exec` 时要求插件可执行，用于 `matches` 时要求插件实现 `Matcher` 接口。
- `exec: "$forward_tag upstream_tag1 upstream_tag2"`：`forward` 支持快速配置，只从该 forward 的指定上游中选取。省略上游 tag 时使用全部上游。
- `matches: ["$rl"]`：引用 `rate_limiter` 等实现了 `Matcher` 接口的插件。
- 对支持 `QuickConfigurableMatch` 接口的匹配器插件，可以在 `$tag` 后追加参数。当前只有 `forward` 实现了 `QuickConfigurableExec` 接口。

### 快速配置语法

- 匹配规则写法为 `[!] <matcher_type> [args]`。前缀 `!` 表示对匹配结果取逻辑反。
- 执行规则写法为 `<exec_type> [args]`。
- 参数是单个字符串，按空格切分。整条规则需要使用 YAML 引号包裹。

### 流程控制内建执行器

| 写法 | 行为 |
| --- | --- |
| `accept` | 正常结束整个规则链，忽略剩余规则和 `jump` 返回点。 |
| `reject [rcode]` | 直接生成响应并结束规则链。默认响应码为 `rcode=5`，即 `REFUSED`（拒绝）。可以指定 0 到 4095 的整数，例如 `reject 0` 为 `NOERROR`（无错误），`reject 3` 为 `NXDOMAIN`（域名不存在）。 |
| `return` | 结束当前 `jump` 调用并返回到跳转点之后。若当前不在 `jump` 调用中，则结束规则链。 |
| `jump <sequence_tag>` | 执行目标 `sequence`。目标执行完毕或遇到 `return` 后，继续执行当前链的下一条规则。 |
| `goto <sequence_tag>` | 转去执行目标 `sequence`，不再返回当前链的后续规则。 |

> `jump` 和 `goto` 的参数是目标 `sequence` 插件的 tag，**不要加 `$`**。目标插件必须在此前已经定义。
>
> 跨链嵌套的 `jump` 与 `goto` 共用顶层配置 `max_jump_depth` 限制（默认 64）。超过上限会返回执行错误，查询结果为 `SERVFAIL`，详见 [配置与查询生命周期](./config.md)。

内建匹配器有 `_true`（恒为真）和 `_false`（恒为假）。

---

## 结构说明：递归执行器与规则顺序

以下插件实现了 `RecursiveExecutable`，需要在内部调用后续规则链：

`accept`、`reject`、`return`、`goto`、`jump`、`cache`、`ecs_handler`、`forward_edns0opt`、`metrics_collector`、`query_summary`、`redirect`、`reverse_lookup`、`prefer_ipv4`、`prefer_ipv6`。

普通执行器执行后会自动进入下一条规则：

`forward`、`fallback`、`hosts`、`arbitrary`、`ttl`、`black_hole`、`drop_resp`、`debug_print`、`sleep`、`mark`。
