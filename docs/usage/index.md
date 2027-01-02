# mosdns-neo 使用文档

mosdns-neo 是一个插件化、配置驱动的 DNS 转发器。监听协议、上游选择、缓存、分流、EDNS 客户端子网（ECS）、限速等行为，都通过配置文件中的插件和 `sequence` 规则组合实现。

本文档中的术语约定如下：

- DoH：DNS over HTTPS
- DoT：DNS over TLS
- DoQ：DNS over QUIC
- DoH3：基于 HTTP/3 的 DNS over HTTPS
- EDNS：DNS 扩展机制（RFC 6891）
- ECS：EDNS 客户端子网（EDNS Client Subnet）
- SNI：TLS 服务器名称指示（Server Name Indication）
- TTL：生存时间（Time to Live）

## 快速开始

### 构建

```bash
go build -o mosdns-neo .
```

Docker 镜像默认工作目录为 `/etc/mosdns`，暴露 `53/udp` 和 `53/tcp`，入口命令为：

```bash
mosdns-neo start --dir /etc/mosdns
```

因此只需将配置挂载到 `/etc/mosdns/config.yaml` 即可使用。

### 最小可用配置

```yaml
log:
  level: info

plugins:
  - tag: forward_google
    type: forward
    args:
      upstreams:
        - addr: https://8.8.8.8/dns-query

  - tag: udp_server
    type: udp_server
    args:
      entry: forward_google
      listen: 127.0.0.1:53

  - tag: tcp_server
    type: tcp_server
    args:
      entry: forward_google
      listen: 127.0.0.1:53
```

可以生成等效模板：

```bash
mosdns-neo config gen config.yaml
```

启动服务：

```bash
mosdns-neo start -c config.yaml
```

## 文档目录

| 页面 | 内容 |
| --- | --- |
| [命令行](./cli.md) | `start`、`version`、`service`、`config`、`probe` 子命令 |
| [配置与查询生命周期](./config.md) | 顶层配置、`include`、插件加载顺序、可配置插件类型、查询处理流程与 `ServerMeta`、API 与监控 |
| [规则与 sequence](./sequence.md) | `sequence` 规则语法、快速配置、`$tag` 引用、流程控制（`accept`、`reject`、`return`、`jump`、`goto`）、递归执行器与普通执行器分类 |
| [数据集合与匹配器](./matchers.md) | `domain_set`、`dynamic_domain_set`、`ip_set`、域名与 IP 表达式语法、全部匹配器、`string_exp`、`mark` |
| [forward — 上游转发](./forward.md) | 上游协议、拨号、引导解析（bootstrap）、每秒查询数（QPS）限流、选择算法、指标 |
| [cache — 缓存](./cache.md) | 缓存条件、生存时间（TTL）规则、淘汰算法（CLOCK/SIEVE/W-TinyLFU）、惰性缓存、持久化、API 与指标 |
| [DNS 选项、TTL 与双栈](./dns-options.md) | `ecs_handler`、`forward_edns0opt`、`ttl`、`prefer_ipv4` 与 `prefer_ipv6` |
| [本地应答与重定向](./local-answers.md) | `hosts`、`arbitrary`、`redirect`、`reverse_lookup` |
| [分流策略](./routing.md) | `rate_limiter`、`fallback` |
| [辅助执行器](./helpers.md) | `black_hole`、`drop_resp`、`debug_print`、`query_summary`、`metrics_collector`、`sleep` |
| [服务端插件](./servers.md) | `udp_server`、`tcp_server`（DoT）、`http_server`（DoH）、`quic_server`（DoQ） |
| [示例与注意事项](./examples.md) | 完整配置示例与常见约束 |
| [部署安全](./security.md) | 开放解析器、管理接口、TLS、权限与配置保护 |

## 阅读建议

1. 首次使用：先阅读本页「快速开始」，再阅读 [配置与查询生命周期](./config.md)。
2. 编排分流或缓存：阅读 [规则与 sequence](./sequence.md) 与 [数据集合与匹配器](./matchers.md)。
3. 选择上游或调优：阅读 [forward — 上游转发](./forward.md) 与 [cache — 缓存](./cache.md)。
4. 对外提供 DoH、DoT 或 DoQ 服务：阅读 [服务端插件](./servers.md)。
5. 查找完整可运行配置：参考 [示例与注意事项](./examples.md)。
6. 对外部署前：确认 [部署安全](./security.md) 中的事项。
