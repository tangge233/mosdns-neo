# mosdns-neo

基于 [mosdns](https://github.com/IrineSistiana/mosdns) 的 DNS 转发器衍生版本。

## 文档

完整的配置说明、插件参数与使用方式见：[使用文档](docs/usage/index.md)

上游项目的历史文档：[mosdns wiki](https://irine-sistiana.gitbook.io/mosdns-wiki/)

## 快速开始

### Docker 镜像

镜像地址：`ghcr.io/tangge233/mosdns-neo:latest`

```bash
docker pull ghcr.io/tangge233/mosdns-neo:latest
```

准备配置目录，例如 `/etc/mosdns/config.yaml`，然后运行：

```bash
docker run -d --name mosdns-neo \
  --restart unless-stopped \
  -p 53:53/udp -p 53:53/tcp \
  -v /etc/mosdns:/etc/mosdns \
  ghcr.io/tangge233/mosdns-neo:latest
```

镜像默认工作目录为 `/etc/mosdns`，入口命令等价于 `mosdns-neo start --dir /etc/mosdns`。若需自定义参数，可在镜像名后追加，例如：

```bash
docker run ... ghcr.io/tangge233/mosdns-neo:latest start --dir /etc/mosdns -c config.yaml
```

### 预编译二进制

从 [release](https://github.com/tangge233/mosdns-neo/releases) 下载对应平台的文件，生成配置并启动：

```bash
./mosdns-neo config gen config.yaml
./mosdns-neo start -c config.yaml
```

### 源码构建

```bash
go build -o mosdns-neo .
./mosdns-neo start -c config.yaml
```

### 常用命令

```bash
mosdns-neo start [-c config.yaml] [-d working_dir] [--cpu N]
mosdns-neo version
mosdns-neo config gen config.yaml
mosdns-neo config conv -i config.yaml -o config.json
mosdns-neo service install [-d working_dir] [-c config.yaml]
mosdns-neo probe conn-reuse tcp://127.0.0.1
```

更多命令行、配置与插件用法详见 [使用文档](docs/usage/index.md)。

## 功能

- 多协议服务端：UDP、TCP、DoT、DoH（HTTP/1.1 + HTTP/2）、DoQ
- 多协议上游：UDP（TC 回退 TCP）、TCP、DoT、DoH、DoH3、DoQ
- 上游选择：random / serial / parallel / weighted，支持 QPS 限流、bootstrap、SOCKS5
- 规则链：`sequence`、域名/IP 分流、缓存、ECS、fallback、双栈优选、限速、hosts、redirect、静态 zone 应答
- Linux 集成：ipset / nftset、`SO_MARK`、`SO_BINDTODEVICE`
- 运维能力：Prometheus 指标、pprof、缓存 dump/load、系统服务管理

## 致谢

感谢 [IrineSistiana](https://github.com/IrineSistiana) 及 [mosdns](https://github.com/IrineSistiana/mosdns) 项目。mosdns-neo 的架构、插件接口与大量实现源自上游 mosdns，在此向原作者和所有贡献者致谢。

## 许可证

本项目基于 GPLv3 许可证发布，详见 [LICENSE](LICENSE)。
