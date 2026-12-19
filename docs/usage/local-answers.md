# 本地应答与重定向

## `hosts` — 本地 hosts

```yaml
- tag: local_hosts
  type: hosts
  args:
    entries:
      - "router.lan 192.168.1.1"
      - "domain:example.internal 10.0.0.1 10.0.0.2"
    files:
      - hosts.txt
```

- 默认匹配类型为 `full`（完整域名匹配），也可使用 `domain:`/`keyword:`/`regexp:` 前缀。
- 行格式：`<pattern> <ip> [ip...]`；文件中支持 `#` 注释。
- 只处理单个问题、`IN` 类、`A` 或 `AAAA` 查询。
- 命中返回对应类型地址，TTL 10；若域名存在但没有所请求的地址类型，返回 NOERROR 空应答并附带伪 SOA 记录（TTL 300）。
- 未命中不设置响应，继续后续规则。


---

## `arbitrary` — 静态 zone 应答

```yaml
- tag: static_records
  type: arbitrary
  args:
    rules:
      - "example.com. 300 IN A 192.0.2.1"
      - "example.com. 300 IN AAAA 2001:db8::1"
    files:
      - extra.zone
```

- `rules`/`files` 使用标准 DNS zone 文件语法；省略 TTL 时默认 3600。
- 按 `(name, qtype, qclass)` 精确匹配（域名大小写不敏感），把匹配到的 RR 集合放入响应 Answer 返回；未匹配时不设置响应，继续后续规则。


---

## `redirect` — 域名重定向

```yaml
- tag: redirect_rule
  type: redirect
  args:
    rules:
      - "old.example.com new.example.com"
      - "domain:old.example.net target.example.net"
    files:
      - redirect.txt
```

- 每行两个字段：`<匹配模式> <目标域名>`；默认 `full` 匹配，支持 `domain:`/`keyword:`/`regexp:` 前缀；目标会自动补全为 FQDN。
- 仅处理单个问题且为 `IN` 类的查询。
- 命中时把查询名改写为目标名后递归执行后续规则；返回响应时恢复响应中的问题名，并在 Answer 头部插入一条 `原域名 CNAME 目标域名` 记录（TTL 1）。


---

## `reverse_lookup` — IP 反查缓存

```yaml
- tag: reverse_lookup
  type: reverse_lookup
  args:
    size: 65536       # 缓存条目数，默认 64*1024
    handle_ptr: true  # 是否直接应答 PTR 查询
    ttl: 7200         # 缓存时长（秒），默认 7200
```

- 放在后续规则之前：若 `handle_ptr: true` 且查询为 PTR，先尝试从缓存中按 IP 查域名，命中直接返回 PTR 应答（TTL 5）。
- 否则执行后续规则；拿到响应后，记录响应中所有 A/AAAA 的 `IP -> 域名` 映射（单问题时使用问题名，否则使用记录 owner 名称），同时把响应中这些记录的 TTL 截断到不超过 `ttl`。
- 快速配置：无。

**API**：

```text
GET /plugins/<tag>/?ip=1.2.3.4
```

返回该 IP 最近记录的域名（纯文本），未命中返回空内容；缺少或非法 `ip` 参数返回 400。
