# 规则与 sequence

## `sequence` 插件

```yaml
- tag: main
  type: sequence
  args:
    - matches:                 # 可选，多个条件为 AND；省略或空列表表示始终匹配
        - "qname $my_domain_set"
        - "!has_resp"
      exec: "$forward_a"       # 必填，可以是 $tag 或 <type> args
```

规则按顺序逐条执行：

- 先依次判断 `matches`，任一条件为 false 则跳过该规则。
- 条件全部满足则执行 `exec`。
- 普通执行器（`Executable`）执行后继续下一条规则。
- 递归执行器（`RecursiveExecutable`，如 `cache`、`ecs_handler`、`prefer_ipv4`、`redirect` 等）会接收剩余规则链 `next`，自行决定何时调用 `next.ExecNext(...)`；若它未调用，链在此结束。
- `exec` 返回错误时整个查询以 `SERVFAIL` 返回。

### 引用已有插件

- `$tag`：引用已定义插件（`exec` 中要求插件可执行；`matches` 中要求插件实现 `Matcher`）。
- `exec: "$forward_tag upstream_tag1 upstream_tag2"`：`forward` 支持快速配置，只从该 forward 的指定 upstream 中选取（不带 tag 表示使用全部）。
- `matches: ["$rl"]`：引用 `rate_limiter` 插件等实现了 `Matcher` 的插件。
- 对支持 `QuickConfigurableMatch` 的插件可在 `$tag` 后追加参数；当前只有 `forward` 实现了 `QuickConfigurableExec`。

### 快速配置语法

- 匹配：`[!] <matcher_type> [args]`；前缀 `!` 表示对结果取反。
- 执行：`<exec_type> [args]`。
- 参数是单个字符串，按空格切分；使用 YAML 引号包裹整条规则。

### 流程控制内建执行器

| 写法 | 行为 |
| --- | --- |
| `accept` | 正常结束整个链（忽略剩下规则与 jump 返回点）。 |
| `reject [rcode]` | 直接生成响应并结束链。默认 `rcode=5`（REFUSED），可指定 0~4095 的整数（如 `reject 0` 为 NOERROR，`reject 3` 为 NXDOMAIN）。 |
| `return` | 结束当前 `jump` 调用并返回到跳转点之后；若不在 `jump` 中则结束链。 |
| `jump <sequence_tag>` | 执行目标 sequence，目标执行完毕或遇到 `return` 后继续当前链的下一条规则。 |
| `goto <sequence_tag>` | 转去执行目标 sequence，不再返回当前链的后续规则。 |

> `jump`/`goto` 的参数是目标 `sequence` 插件的 tag，**不要加 `$`**；目标必须已在此前定义。
>
> 跨链嵌套的 `jump`/`goto` 共用顶层配置 `max_jump_depth`（默认 64）限制，超过上限会返回执行错误（查询 `SERVFAIL`），详见 [config.md](config.md)。

内建匹配器：`_true`、`_false`。


---

## 结构说明：递归执行器与规则顺序

以下插件实现了 `RecursiveExecutable`，需要在其内部调用后续规则链：

`accept`、`reject`、`return`、`goto`、`jump`、`cache`、`ecs_handler`、`forward_edns0opt`、`metrics_collector`、`query_summary`、`redirect`、`reverse_lookup`、`prefer_ipv4`、`prefer_ipv6`。

普通执行器执行后自动进入下一条规则：

`forward`、`fallback`、`hosts`、`arbitrary`、`ttl`、`black_hole`、`drop_resp`、`debug_print`、`sleep`、`ipset`、`nftset`、`mark`。
