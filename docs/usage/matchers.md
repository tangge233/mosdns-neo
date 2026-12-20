# 数据集合与匹配器

## 数据集合（Data Providers）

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

默认匹配类型为 `domain`（子域名匹配，包含自身）。

### `ip_set`

```yaml
- tag: private_ips
  type: ip_set
  args:
    ips:                     # 单个 IP 或 CIDR
      - 10.0.0.0/8
      - 192.168.1.1
    files:                   # 每行一个 IP/CIDR，支持 # 注释与行尾空格注释
      - rules/private.txt
    sets:
      - another_ip_set
```

域名/IP 集合本身不是匹配器，需被 `qname`、`cname`、`client_ip`、`resp_ip`、`ptr_ip`、`client_ecs` 等引用。

---

## 匹配器（Matchers）

匹配器只能用于 `sequence` 的 `matches` 中。

### 域名类匹配参数语法

适用于 `qname`、`cname`：

```text
[表达式 | $domain_set_tag | &domain_list_file] ...
```

- 不带前缀：域名表达式。
- `$tag`：引用 `domain_set` 插件。
- `&file`：从文件加载域名列表（默认 `domain` 匹配）。

域名表达式前缀（`domain` 为默认）：

| 前缀 | 含义 |
| --- | --- |
| `domain:example.com` | 匹配 `example.com` 及其任意子域名（默认，可省略前缀）。 |
| `full:example.com` | 仅精确匹配该域名。 |
| `keyword:ads` | 规范化后的域名中包含该子串。 |
| `regexp:^ad[0-9]+\.` | 正则匹配规范化后的域名。 |

规范化规则：转小写、去掉末尾 `.`。列表中 `#` 后为注释，空行忽略。

同一条匹配规则中，`full`、`domain`、`regexp`、`keyword` 依次求值；多条 `keyword` 或多条 `regexp` 同时命中时，按配置/文件中的加入顺序选择第一条，重复添加同一模式只更新其值、不改变顺序。

### IP 类匹配参数语法

适用于 `client_ip`、`client_ecs`、`resp_ip`、`ptr_ip`：

```text
[ip | cidr | $ip_set_tag | &ip_list_file] ...
```

文件每行一个 IP/CIDR，支持 `#` 注释；行内第一个空格后的内容也会被丢弃。

### 匹配器一览

| 匹配器 | 写法与参数 | 说明 |
| --- | --- | --- |
| `qname` | `qname [域名表达式\|$set\|&file]...` | 匹配查询名（任一 question 命中）。 |
| `qtype` | `qtype <int>...` | 匹配查询类型数值（如 `1` A、`28` AAAA、`12` PTR、`65` HTTPS）。 |
| `qclass` | `qclass <int>...` | 匹配查询类数值（如 `1` IN）。 |
| `rcode` | `rcode <int>...` | 匹配响应 rcode 数值（无响应则为 false）。 |
| `has_resp` | `has_resp` | 当前是否已有响应。 |
| `has_wanted_ans` | `has_wanted_ans` | 响应 Answer 中是否有与问题 qtype/qclass 相同的记录。 |
| `cname` | `cname [域名表达式\|$set\|&file]...` | 响应 Answer 中的 CNAME 目标是否命中。 |
| `ptr_ip` | `ptr_ip [ip\|$set\|&file]...` | 查询为 PTR 时，将 PTR 名称解析为 IP 后匹配。 |
| `resp_ip` | `resp_ip [ip\|$set\|&file]...` | 响应 Answer 中的 A/AAAA 是否命中。 |
| `client_ip` | `client_ip [ip\|$set\|&file]...` | 匹配客户端地址（`ServerMeta.ClientAddr`）。 |
| `client_ecs` | `client_ecs [ip\|$set\|&file]...` | 匹配客户端原始 OPT 中 ECS 地址（按 `SourceNetmask` 掩码后匹配；忽略源掩码为 0 或非法的项）。 |
| `env` | `env <KEY> [VALUE]` | 启动构建规则时检查环境变量是否存在；给出 `VALUE` 时要求相等。 |
| `random` | `random <probability>` | 以概率返回 true，例如 `random 0.1`；概率必须在 `[0, 1]` 内。 |
| `string_exp` | 见下文 | 对 `url_path` / `server_name` / 环境变量做字符串匹配。 |
| `mark` | `mark <uint32>...` | 匹配查询上下文中的标记。 |
| `_true` | `_true` | 恒为真。 |
| `_false` | `_false` | 恒为假。 |
| `$tag`（插件） | `$rl` | 引用实现了 `Matcher` 的插件，当前为 `rate_limiter`。 |

### `string_exp` 详解

```text
string_exp <source> <op> [operand]...
```

- `source`：
  - `url_path`：DoH 请求路径（仅 `http_server` 有值，其余为空）。
  - `server_name`：TLS SNI（DoT/DoH，方案内部已转小写）。
  - `$ENV_NAME`：任意环境变量，匹配时实时读取。
- `op`：
  - `zl`：源字符串为空（无需操作数）。
  - `eq`：等于任一操作数。
  - `prefix` / `suffix` / `contains`：前缀/后缀/子串匹配任一操作数。
  - `regexp`：任一正则可匹配。
- 多个操作数之间为 OR。
- `server_name` 的非正则操作数会转小写后比较，`regexp` 原样编译。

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

- 标记为每查询独立的 `uint32` 集合。
- `mark` 作为执行器会设置所有列出的标记；作为匹配器，只要有任一标记存在即命中。
- 数值按十进制 `uint32` 解析，多个值用空格分隔。
