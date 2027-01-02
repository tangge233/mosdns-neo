# mosdns-neo

基于 [mosdns](https://github.com/IrineSistiana/mosdns) 的 DNS 转发器衍生版本。

## 实际工作情况

![](docs/images/production1.webp)

## 文档

本项目在 MosDNS 的基础上有比较大的改动，配置、部署等请参考仓库的[使用文档](docs/usage/index.md)。

## 快速开始

### Docker 镜像

镜像地址为 `ghcr.io/tangge233/mosdns-neo:latest`。Podman/Docker 均可使用。

```bash
# Docker
docker pull ghcr.io/tangge233/mosdns-neo:latest

# Podman
podman pull ghcr.io/tangge233/mosdns-neo:latest
```

软件的相对目录路径从 `/etc/mosdns` 开始，建议配置文件、DNS 缓存 dump 等配置在此目录下。
软件默认读取容器内 `/etc/mosdns/config.yaml` 作为配置文件。

```bash
docker run -d --name mosdns-neo \
  --restart unless-stopped \
  -p 53:53/udp -p 53:53/tcp \
  -v ./mosdns:/etc/mosdns \
  ghcr.io/tangge233/mosdns-neo:latest
```
如需自定义参数，可在镜像名后追加，例如：

```bash
docker run ... ghcr.io/tangge233/mosdns-neo:latest start --dir /etc/mosdns -c config.yaml
```

### Compose 文件

此外，还可以使用 Compose 方便管理和维护。将以下内容保存为 `compose.yaml`。

```yaml
services:
  mosdns-neo:
    image: ghcr.io/tangge233/mosdns-neo:latest
    container_name: mosdns-neo
    restart: unless-stopped
    ports:
      - "53:53/udp"
      - "53:53/tcp"
    volumes:
      - ./mosdns:/etc/mosdns
```

然后在保存 `compose.yaml` 的目录中运行：

```bash
# Docker
docker compose up -d

# Podman (需要额外安装 podman-compose)
podman compose up -d
```

### 预编译二进制

从 [Releases](https://github.com/tangge233/mosdns-neo/releases) 下载对应平台的文件，生成配置并启动：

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

更多命令行、配置与插件用法见 [使用文档](docs/usage/index.md)。

## 致谢

感谢 [IrineSistiana](https://github.com/IrineSistiana) 及 [mosdns](https://github.com/IrineSistiana/mosdns) 项目。mosdns-neo 的架构、插件接口与大量实现源自上游 mosdns，在此向原作者和所有贡献者致谢。

## 许可证

本项目基于 GNU 通用公共许可证第 3 版（GPLv3）发布，详见 [LICENSE](LICENSE)。
