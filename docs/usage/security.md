# 部署安全

mosdns-neo 直接面向网络流量，实际安全性取决于部署方式。建议在对外提供服务前确认以下事项：

- **不要将未受限制的 DNS 服务直接暴露到公网**：避免服务成为开放解析器而被滥用。请使用防火墙、访问控制列表（ACL）或上游侧限制来约束来源地址。
- **谨慎开放管理接口**：顶层 `api.http` 默认仅允许来自回环地址、RFC 1918 私有地址、IPv6 唯一本地地址（ULA）和链路本地地址的访问。除非确有需要，不要设置 `api.allow_public: true`。如果必须从公网访问，请在服务前方增加认证与访问控制。Go 性能分析接口（pprof）、缓存 `dump` 与 `load_dump` 以及插件 API 会暴露运行时信息或允许修改状态，详情见 [配置与查询生命周期](./config.md#api-与监控)。
- **公网服务启用 TLS（传输层安全）**：`tcp_server` 和 `http_server` 使用 TLS 时必须同时配置 `cert` 与 `key`，`quic_server` 必须配置证书。协议与参数详见 [服务端插件](./servers.md)。不要依赖明文协议承载公网 DNS。
- **最小权限运行**：`SO_MARK` 和 `SO_BINDTODEVICE` 等 Linux 集成项可能需要 root 权限或相应能力（例如 `CAP_NET_ADMIN`）。不需要时，请以普通用户运行，只授予实际需要的能力。
- **保护配置与证书**：配置文件可能包含上游地址、SOCKS5 凭据、证书路径等敏感信息。建议限制文件权限（例如 `0600`），并妥善保管私钥。
- **及时更新**：关注 [Releases](https://github.com/tangge233/mosdns-neo/releases) 与安全公告，并升级到最新版本。漏洞报告流程见仓库中的 [SECURITY.md](../../SECURITY.md)。
