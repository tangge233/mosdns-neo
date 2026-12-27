# 服务端插件

所有服务端插件都通过 `entry`（或 `entries[].exec`）指定处理请求的可执行插件。

## `udp_server`

```yaml
- tag: udp_in
  type: udp_server
  args:
    entry: main
    listen: 127.0.0.1:53   # 建议显式配置，支持 SO_REUSEPORT
```

- 默认监听地址为 `127.0.0.1:53`，建议显式配置。仅支持 UDP 地址，不支持 Unix domain socket。
- 同时处理的查询数量有上限，默认 4096。超过上限时丢弃新到达的 UDP 报文。
- 响应按客户端声明的 EDNS（DNS 扩展机制，RFC 6891）UDP 载荷大小截断，最小 512 字节，最大 4096 字节。客户端未携带 EDNS 时按 512 字节处理。

## `tcp_server`（TCP 与 DoT，即 DNS over TLS）

```yaml
- tag: tcp_in
  type: tcp_server
  args:
    entry: main
    listen: 127.0.0.1:53
    idle_timeout: 10       # 秒，省略或 <= 0 时默认 10 秒
    cert: /etc/mosdns/cert.pem   # 同时配置 cert 与 key 时启用 TLS（DoT）
    key: /etc/mosdns/key.pem
```

- 默认监听地址为 `127.0.0.1:53`。`idle_timeout` 默认 10 秒，建议显式配置。
- 支持 TCP 连接复用与查询流水线。全局并发查询数默认 4096，响应写入超时 10 秒。
- 当客户端半关闭写方向（发送 TCP FIN）时，服务端会先写完已接收查询的响应，再关闭连接。
- 监听地址以 `@` 开头时使用 Unix domain socket，例如 `@mosdns-dns`。
- 启用 TLS（传输层安全）后，TLS 服务器名称指示（SNI，已转为小写）会写入 `ServerMeta.ServerName`，可用于 `string_exp server_name ...`。

## `http_server`（DoH，DNS over HTTPS）

```yaml
- tag: doh_in
  type: http_server
  args:
    listen: 127.0.0.1:443
    cert: /etc/mosdns/cert.pem
    key: /etc/mosdns/key.pem
    src_ip_header: X-Forwarded-For
    idle_timeout: 30
    entries:
      - path: /dns-query
        exec: main
```

- 支持 HTTP/1.1 与 HTTP/2。同时配置 `cert` 和 `key` 时启用 HTTPS，否则使用明文 HTTP。证书会在启动监听前加载并校验。不支持 HTTP/3 服务端。
- `listen` 为必填项，没有内置默认地址。
- `entries` 会将每个路径映射到独立的 `exec`。路径必须非空且以 `/` 开头，不能重复。
- 支持 RFC 8484 定义的 DoH 请求格式：
  - `GET /dns-query?dns=<base64url>`，需要 `Accept` 包含 `application/dns-message`。
  - `POST /dns-query`，需要 `Content-Type: application/dns-message`，允许带参数（例如 `charset`）。请求体超过 65535 字节时返回 400。
  - 响应的 `Content-Type` 为 `application/dns-message`。请求无效时返回 400，处理无响应时返回 500。
- `src_ip_header` 指定从哪个请求头读取客户端地址，取得第一个逗号分隔的 IP 地址并忽略首尾空白。解析失败时返回 400。未配置时使用连接对端地址。只有当连接对端是回环、私有或链路本地地址（或 Unix domain socket）时，才信任该请求头。公网来源伪造的转发头会被忽略。
- `idle_timeout` 默认 30 秒。服务另设 5 秒请求头超时、10 秒读取超时、15 秒写入超时和 16 KiB 请求头上限，并限制并发查询数，超出上限时返回 503。
- DoH 请求路径会写入 `ServerMeta.UrlPath`，TLS SNI（已转为小写）会写入 `ServerMeta.ServerName`。
- 监听地址以 `@` 开头时使用 Unix domain socket。

## `quic_server`（DoQ，DNS over QUIC）

```yaml
- tag: doq_in
  type: quic_server
  args:
    entry: main
    listen: 127.0.0.1:853
    cert: /etc/mosdns/cert.pem
    key: /etc/mosdns/key.pem
    idle_timeout: 30       # 秒
```

- 必须同时配置 `cert` 与 `key`。`listen` 为必填项，没有内置默认地址。
- 应用层协议协商（ALPN）为 `doq`，禁用 0-RTT（零往返）与单向流。`idle_timeout` 默认 30 秒。并发连接数默认 1024，流数量全局默认 512、单连接默认 64。超过限制时使用 `DOQ_EXCESSIVE_LOAD` 关闭连接或重置流。
- 按 RFC 9250 校验查询消息 ID 必须为 0，否则以 `DOQ_PROTOCOL_ERROR` 关闭连接。响应消息 ID 强制置为 0。
- TLS 服务器名称指示（SNI，已转为小写）会写入 `ServerMeta.ServerName`，可用于 `string_exp server_name ...`。
- 仅支持 UDP 地址。
