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
