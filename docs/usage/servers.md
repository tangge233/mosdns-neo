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

- 仅支持 UDP 地址，不支持 Unix socket。
- 响应按客户端 EDNS UDP 大小截断；无 EDNS 时最小 512 字节。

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

- 支持 TCP 连接复用与查询流水线。
- `listen` 以 `@` 开头时使用 Unix domain socket（如 `@mosdns-dns`）。
- 启用 TLS 后，TLS SNI 写入 `ServerMeta.ServerName`，可用于 `string_exp server_name ...`。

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

- 支持 HTTP/1.1 与 HTTP/2；配置 `cert`/`key` 时启用 HTTPS（否则明文 HTTP）。不支持 HTTP/3 服务端。
- `entries` 中每个路径映射到独立 `exec`；路径必须为合法 URL 路径（如 `/dns-query`）。
- 同时支持 RFC 8484：
  - `GET /dns-query?dns=<base64url>`，需 `Accept: application/dns-message`。
  - `POST /dns-query`，需 `Content-Type: application/dns-message`。
  - 响应 `Content-Type: application/dns-message`；请求无效返回 400，处理无响应返回 500。
- `src_ip_header`：从指定请求头（取第一个逗号分隔的 IP）读取客户端地址；解析失败返回 400。不配置时使用连接对端地址。
- `IdleTimeout` 未配置时为 0，而内部 `ReadTimeout` 固定 1 秒（Go HTTP 服务的空闲超时在 `IdleTimeout=0` 时会回退到 `ReadTimeout`），因此**建议显式设置较大的 `idle_timeout`**。
- DoH 请求路径写入 `ServerMeta.UrlPath`，TLS SNI 写入 `ServerMeta.ServerName`。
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

- 必须配置 `cert` 与 `key`。
- ALPN 为 `doq`，禁用 0-RTT 与单向流；空闲超时默认 30 秒（quic-go 默认值）。
- 仅支持 UDP 地址。
