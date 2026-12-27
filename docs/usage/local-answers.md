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

- 默认匹配类型为 `full`，即完整域名匹配。也支持 `domain:`、`keyword:` 和 `regexp:` 前缀。
- 行格式为 `<pattern> <ip> [ip...]`。文件中支持 `#` 注释。
- 只处理恰好包含一个问题、类别为 `IN` 且类型为 `A` 或 `AAAA` 的查询。
- 命中时返回对应记录类型的地址，TTL（生存时间）为 10。如果域名存在但没有所请求的地址类型，则返回空的 `NOERROR` 响应，并附带伪 SOA（起始授权）记录，TTL 为 300。
- 未命中时不设置响应，继续执行后续规则。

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

- `rules` 和 `files` 使用标准 DNS zone（区域）文件语法。省略 TTL 时默认 3600。
- 按 `(name, qtype, qclass)` 精确匹配，域名大小写不敏感。匹配到的资源记录（Resource Record，RR）集合会放入响应的回答（Answer）部分返回。未匹配时不设置响应，继续执行后续规则。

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

- 每行包含两个字段：`<匹配模式> <目标域名>`。默认使用 `full` 匹配，支持 `domain:`、`keyword:` 和 `regexp:` 前缀。目标域名会自动补全为完全限定域名（FQDN）。
- 仅处理恰好包含一个问题且类别为 `IN` 的查询。
- 命中时将查询名改写为目标名，然后递归执行后续规则。返回响应时恢复响应中的问题名，并在回答（Answer）部分头部插入一条 CNAME（规范名称）记录，格式为 `原域名 CNAME 目标域名`，TTL 为 1。

---

## `reverse_lookup` — IP 反查缓存

```yaml
- tag: reverse_lookup
  type: reverse_lookup
  args:
    size: 65536       # 缓存条目数，默认 64 * 1024
    handle_ptr: true  # 是否直接应答 PTR 查询
    ttl: 7200         # 缓存时长（秒），默认 7200
```

- 放在后续规则之前使用。若 `handle_ptr: true` 且查询类型为 PTR（反向解析），先尝试从缓存中按 IP 地址查找域名。命中时直接返回 PTR 应答，TTL 为 5。
- 否则执行后续规则。拿到响应后，记录响应中所有 A 与 AAAA 记录的 `IP -> 域名` 映射。单问题时使用问题名，否则使用记录的所有者（owner）名称。同时把响应中这些记录的 TTL 截断到不超过 `ttl`。
- 没有快速配置。

**API**：

```text
GET /plugins/<tag>/?ip=1.2.3.4
```

返回该 IP 最近记录的域名，格式为纯文本。未命中时返回空内容。缺少或非法 `ip` 参数时返回 400。
