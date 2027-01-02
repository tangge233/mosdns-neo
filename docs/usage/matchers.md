# 数据集合与匹配器

## 数据集合

### `domain_set`

```yaml
- tag: cn_domains
  type: domain_set
  args:
    exps:                    # 直接写域名表达式
      - example.cn
      - full:only.example.com
      - regexp:^ads?\.example\.com$
    files:                   # 域名列表文件，每行一条表达式，支持 # 注释
      - rules/cn_domains.txt
    sets:                    # 合并其他 domain_set 插件
      - another_domain_set
```

默认匹配类型为 `domain`，即匹配该域名及其子域名，并包含域名自身。

### `dynamic_domain_set`

远程拉取 AdGuard DNS 过滤规则，并使用 AdGuard 官方匹配引擎（`github.com/AdguardTeam/urlfilter`）提供域名集合，可直接被 `qname`/`cname` 以 `$tag` 或 `domain_sets` 引用。

```yaml
- tag: dynamic_ads
  type: dynamic_domain_set
  args:
    files:                      # 必填，至少一个 http/https URL
      - https://adguardteam.github.io/AdGuardSDNSFilter/Filters/filter.txt
    update_interval: 86400      # 可选，秒。0（默认）仅启动时加载；>0 定时刷新，范围 [60, 315360000]
    timeout: 30                 # 可选，单次下载超时秒数，默认 30，范围 [1, 300]
```

在 `sequence` 中引用：

```yaml
- matches:
    - "qname $dynamic_ads"
  exec: reject 3
```

- **启动加载**：初始化时同步下载所有 `files`。任一 URL 请求失败、返回非 200 状态、响应超过 16 MiB、响应内容以 `<` 开头（疑似 HTML 错误页）或未解析出任何可用于 DNS 主机名匹配的规则时，初始化失败，服务不会带着空集合启动。
- **定时刷新**：`update_interval > 0` 时在后台按间隔刷新；同一时间只运行一轮刷新。支持 `ETag`/`Last-Modified` 条件请求，收到 `304` 时保留原规则且不重建引擎。单个 URL 刷新失败时保留该 URL 上次成功的内容，其余健康 URL 正常更新并原子切换快照；全部 URL 都无有效更新时保持当前快照。失败不会覆盖旧数据，详情见日志与指标。
- **匹配语义**：匹配结果是 AdGuard DNS 引擎的拦截判定，而不是“域名是否出现在文本中”。规则由 urlfilter 原生解析和匹配，支持 `||example.com^`、裸域名（仅精确匹配自身）、hosts 格式、`@@` 例外、`$important` 优先级、`$badfilter`、`$denyallow`、正则、通配符与注释等 AdGuard DNS 规则语法。命中非白名单基础规则或 hosts 规则时视为匹配；仅命中 `@@` 例外规则，或仅命中 `$dnsrewrite` 等重写规则时不视为匹配。
- **元数据限制**：域名匹配只提供规范化后的主机名（转小写并去掉末尾 `.`，DNS 报文已为 punycode 形式），无法提供查询类型、客户端 IP/标签或响应信息，因此 `$dnstype`、`$client`、`$ctag`、`$respgeo` 等修饰符按空请求元数据求值（例如 `$dnstype=AAAA` 不命中，`$dnstype=~AAAA` 命中）。需要在特定查询类型或客户端下生效的规则，请在 `sequence` 中结合 `qtype`、`client_ip` 等匹配器分流。
- **网络与资源限制**：单个响应体上限 16 MiB（流式读取，超限即失败）；最多跟随 5 次重定向，仅允许 `http`/`https`，禁止 `https` 降级到 `http`；每个 URL 独立超时并可在关闭时取消。日志和错误信息只包含来源序号与主机名，不输出完整 URL（避免泄露 query 中的 token）。
- **指标**（前缀 `mosdns_neo_dynamic_domain_set_`，标签 `tag`）：`refresh_total`、`refresh_err_total`、`last_success_timestamp_seconds`、`rules_current`；按配置顺序的 `source` 细分 `source_rules_current`、`source_fetch_err_total`、`source_last_success_timestamp_seconds`。`refresh_err_total` 统计存在任一来源失败或构建失败的刷新轮次，`last_success_timestamp_seconds` 仅在所有来源均成功的刷新后更新。

### `ip_set`

```yaml
- tag: private_ips
  type: ip_set
  args:
    ips:                     # 单个 IP 地址或 CIDR 网段
      - 10.0.0.0/8
      - 192.168.1.1
    files:                   # 每行一个 IP 地址或 CIDR 网段，支持 # 注释
      - rules/private.txt
    sets:
      - another_ip_set
```

域名集合和 IP 地址集合本身不是匹配器，需要被 `qname`、`cname`、`client_ip`、`resp_ip`、`ptr_ip`、`client_ecs` 等匹配器引用。

---

## 匹配器

匹配器只能用于 `sequence` 的 `matches` 中。

### 域名类匹配参数语法

适用于 `qname` 和 `cname`：

```text
[表达式 | $domain_set_tag | &domain_list_file] ...
```

- 不带前缀时，表示域名表达式。
- `$tag`：引用 `domain_set` 插件。
- `&file`：从文件加载域名列表，默认使用 `domain` 匹配。

域名表达式前缀如下，`domain` 为默认类型：

| 前缀 | 含义 |
| --- | --- |
| `domain:example.com` | 匹配 `example.com` 及其任意子域名。这是默认类型，前缀可以省略。 |
| `full:example.com` | 仅精确匹配该域名。 |
| `keyword:ads` | 规范化后的域名中包含该子串时匹配。 |
| `regexp:^ad[0-9]+\.` | 正则表达式匹配规范化后的域名。 |

规范化规则为：转换为小写，并去掉末尾的 `.`。列表中 `#` 后的内容为注释，空行会被忽略。

同一条匹配规则中，`full`、`domain`、`regexp`、`keyword` 会依次求值。多条 `keyword` 或多条 `regexp` 同时命中时，按配置或文件中的加入顺序选择第一条。重复添加同一模式只会更新其值，不会改变顺序。

### IP 类匹配参数语法

适用于 `client_ip`、`client_ecs`、`resp_ip` 和 `ptr_ip`：

```text
[ip | cidr | $ip_set_tag | &ip_list_file] ...
```

文件每行一个 IP 地址或 CIDR（无类别域间路由）网段，支持 `#` 注释。行内第一个空格及其后的内容会被丢弃。

### 匹配器一览

| 匹配器 | 写法与参数 | 说明 |
| --- | --- | --- |
| `qname` | `qname [域名表达式\|$set\|&file]...` | 匹配查询名，任意一个问题（Question）命中即可。 |
| `qtype` | `qtype <int>...` | 匹配查询类型数值，例如 `1` 为 A 记录、`28` 为 AAAA 记录、`12` 为 PTR 记录、`65` 为 HTTPS 记录。 |
| `qclass` | `qclass <int>...` | 匹配查询类数值，例如 `1` 为 IN（互联网类）。 |
| `rcode` | `rcode <int>...` | 匹配响应码（RCODE）数值。无响应时返回假。 |
| `has_resp` | `has_resp` | 当前查询上下文是否已有响应。 |
| `has_wanted_ans` | `has_wanted_ans` | 响应回答（Answer）中是否存在与问题类型和问题类相同的记录。 |
| `cname` | `cname [域名表达式\|$set\|&file]...` | 响应回答部分中的 CNAME 记录目标是否命中。 |
| `ptr_ip` | `ptr_ip [ip\|$set\|&file]...` | 查询类型为 PTR 时，将 PTR 名称解析为 IP 地址后匹配。 |
| `resp_ip` | `resp_ip [ip\|$set\|&file]...` | 响应回答部分中的 A 或 AAAA 记录地址是否命中。 |
| `client_ip` | `client_ip [ip\|$set\|&file]...` | 匹配客户端地址，来源为 `ServerMeta.ClientAddr`。 |
| `client_ecs` | `client_ecs [ip\|$set\|&file]...` | 匹配客户端原始 OPT 记录中的 EDNS 客户端子网（ECS）地址，先按 `SourceNetmask` 掩码再匹配。源掩码为 0 或非法的项会被忽略。 |
| `env` | `env <KEY> [VALUE]` | 启动并构建规则时检查环境变量是否存在。给出 `VALUE` 时还要求值相等。 |
| `random` | `random <probability>` | 按给定概率返回真，例如 `random 0.1`。概率必须在 `[0, 1]` 范围内。 |
| `string_exp` | 见下文 | 对 URL 路径、TLS 服务器名称指示或环境变量做字符串匹配。 |
| `mark` | `mark <uint32>...` | 匹配查询上下文中的标记。 |
| `_true` | `_true` | 恒为真。 |
| `_false` | `_false` | 恒为假。 |
| `$tag`（插件） | `$rl` | 引用实现了 `Matcher` 接口的插件。当前只有 `rate_limiter` 提供该用法。 |

### `string_exp` 详解

```text
string_exp <source> <op> [operand]...
```

- `source` 可选值：
  - `url_path`：DoH（DNS over HTTPS）请求路径。只有 `http_server` 会提供该值，其余服务端该值为空。
  - `server_name`：TLS 服务器名称指示（SNI）。只有 DoT（DNS over TLS）、DoH（DNS over HTTPS）与 DoQ（DNS over QUIC）服务提供该值，内部已转换为小写。
  - `$ENV_NAME`：任意环境变量，匹配时实时读取。
- `op` 可选值：
  - `zl`：源字符串为空时返回真，不需要操作数。
  - `eq`：源字符串等于任一操作数时返回真。
  - `prefix`、`suffix`、`contains`：源字符串按前缀、后缀或子串匹配任一操作数时返回真。
  - `regexp`：任一正则表达式可以匹配源字符串时返回真。
- 多个操作数之间为逻辑或关系，满足任意一个即可。
- `server_name` 的非正则操作数会先转换为小写再比较，`regexp` 按原样编译。

示例：

```yaml
matches:
  - "string_exp url_path eq /dns-query /other"
  - "string_exp server_name suffix example.com"
  - "string_exp $MY_FLAG eq 1"
```

### `mark`

```yaml
- matches: ["$rl"]
  exec: "mark 1001 1002"

- matches: ["mark 1001"]
  exec: "accept"
```

- 标记是每个查询独立的无符号 32 位整数（`uint32`）集合。
- `mark` 作为执行器时会设置所有列出的标记。作为匹配器时，只要任一标记存在即命中。
- 数值按十进制 `uint32` 解析，多个值之间用空格分隔。
