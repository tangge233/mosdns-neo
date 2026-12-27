# 命令行

```text
mosdns-neo
├── start [-c config_file] [-d working_dir] [--cpu N]
├── version
├── service install|uninstall|start|stop|restart|status ...
├── config gen|conv ...
└── probe conn-reuse|idle-timeout|pipeline ...
```

## `start`

| 参数 | 说明 |
| --- | --- |
| `-c, --config` | 配置文件路径。省略时在工作目录中自动查找名为 `config` 的配置文件，例如 `config.yaml`、`config.yml`、`config.json`、`config.toml` 等 Viper 支持的格式。 |
| `-d, --dir` | 启动前切换工作目录。配置中的相对路径（规则文件、证书、dump 文件等）都相对于此目录解析。 |
| `--cpu` | 设置 `GOMAXPROCS`，仅在取值大于 0 时生效。 |

- 支持通过 `SIGINT` 与 `SIGTERM` 信号优雅退出。
- 隐藏参数 `--as-service` 供系统服务调用。

## `version`

打印构建时注入的版本号。未注入时输出 `dev/unknown`。

## `service`

将 mosdns-neo 安装并托管为系统服务，底层使用 `kardianos/service` 库。

```bash
mosdns-neo service install [-d working_dir] [-c config_file]
mosdns-neo service uninstall
mosdns-neo service start
mosdns-neo service stop
mosdns-neo service restart
mosdns-neo service status
```

- `install` 未指定 `-d` 时，使用可执行文件所在目录作为工作目录，并转换为绝对路径。
- 服务实际以 `start --as-service -d <workdir> [-c <config>]` 启动。
- `status` 输出 `running`、`stopped` 或 `unknown`。

## `config`

```bash
mosdns-neo config gen output.yaml
mosdns-neo config conv -i input.yaml -o output.json
```

- `config gen <file>`：写出模板配置。
- `config conv -i <input> -o <output>`：转换配置文件格式，支持 Viper 支持的扩展名，例如 `yaml`、`yml`、`json`、`toml`、`hcl`、`ini`、`properties`、`props`、`prop`、`tfvars`、`dotenv`、`env` 等。

## `probe`

用于诊断上游或服务端能力的工具，仅支持 `tcp://` 与 `tls://` 地址。`tcp://` 默认端口为 53，`tls://` 默认端口为 853。使用 `tls://` 时会校验服务器证书。

```bash
mosdns-neo probe conn-reuse   tcp://127.0.0.1
mosdns-neo probe idle-timeout tls://dns.example.com
mosdns-neo probe pipeline     tcp://127.0.0.1
```

- `conn-reuse`：检查服务端对 RFC 1035 连接复用的支持。
- `idle-timeout`：等待对端关闭空闲连接，以测量空闲超时。
- `pipeline`：发送流水线查询，检查服务端对 RFC 7766 查询流水线的支持。
