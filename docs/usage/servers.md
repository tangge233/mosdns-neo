# 服务端插件

所有服务端均通过 `entry`（或 `entries[].exec`）指定一个可执行插件处理请求。

## `udp_server`

```yaml
- tag: udp_in
  type: udp_server
  args:
    entry: main
    listen: 127.0.0.1:53   # 建议显式配置；支持 SO_REUSEPORT
```

- 默认 `listen` 为 `127.0.0.1:53`（建议显式配置）；仅支持 UDP 地址，不支持 Unix socket。
- 并发处理查询数有上限（默认 4096），超载时丢弃新到达的 UDP 报文。
- 响应按客户端 EDNS UDP 大小截断（最小 512、最大 4096 字节）；无 EDNS 时按 512 字节处理。

## `tcp_server`

```yaml
- tag: tcp_in
  type: tcp_server
  args:
    entry: main
    listen: 127.0.0.1:53
    idle_timeout: 10       # 秒；省略或 ≤0 时默认 10 秒
    cert: /etc/mosdns/cert.pem   # 同时配置 cert 与 key 时启用 TLS（DoT）
    key: /etc/mosdns/key.pem
```

- 默认 `listen` 为 `127.0.0.1:53`，`idle_timeout` 默认 10 秒（建议显式配置）。
- 支持 TCP 连接复用与查询流水线；全局限并发查询数（默认 4096），响应写超时 10 秒。
- 客户端半关闭（FIN）时会先写完已接收查询的响应，再关闭连接。
- `listen` 以 `@` 开头时使用 Unix domain socket（如 `@mosdns-dns`）。
- 启用 TLS 后，TLS SNI（转小写）写入 `ServerMeta.ServerName`，可用于 `string_exp server_name ...`。

## `http_server`（DoH）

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

- 支持 HTTP/1.1 与 HTTP/2；同时配置 `cert`/`key` 时启用 HTTPS（否则明文 HTTP），证书在启动前加载校验。不支持 HTTP/3 服务端。
- `listen` 必填（无内置默认地址）。
- `entries` 中每个路径映射到独立 `exec`；路径必须为非空且以 `/` 开头，不能重复。
- 同时支持 RFC 8484：
  - `GET /dns-query?dns=<base64url>`，需 `Accept` 包含 `application/dns-message`。
  - `POST /dns-query`，需 `Content-Type: application/dns-message`（允许带参数，如 `charset`）；请求体超过 65535 字节返回 400。
  - 响应 `Content-Type: application/dns-message`；请求无效返回 400，处理无响应返回 500。
- `src_ip_header`：从指定请求头（取第一个逗号分隔的 IP，忽略首尾空白）读取客户端地址；解析失败返回 400。不配置时使用连接对端地址。仅当连接对端是回环/私有/链路本地地址（或 Unix socket）时才信任该请求头，公网来源伪造的转发头会被忽略。
- `idle_timeout` 默认 30 秒；服务另设 `5s` 请求头超时、`10s` 读取超时、`15s` 写入超时、`16 KiB` 请求头上限，并限制并发查询数（超出返回 503）。
- DoH 请求路径写入 `ServerMeta.UrlPath`，TLS SNI（转小写）写入 `ServerMeta.ServerName`。
- `listen` 以 `@` 开头时使用 Unix domain socket。

## `quic_server`（DoQ）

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

- 必须配置 `cert` 与 `key`；`listen` 必填（无内置默认地址）。
- ALPN 为 `doq`，禁用 0-RTT 与单向流；`idle_timeout` 默认 30 秒；限制并发连接数（默认 1024）与流数量（全局 512、单连接 64），超限使用 `DOQ_EXCESSIVE_LOAD` 关闭连接或重置流。
- 按 RFC 9250 校验查询消息 ID 必须为 0，非 0 时以 `DOQ_PROTOCOL_ERROR` 关闭连接；响应消息 ID 强制置 0。
- 仅支持 UDP 地址。
