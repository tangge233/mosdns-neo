# AGENTS.md

本文件面向在本仓库工作的语言模型与自动化代理。所有改动必须同时满足：正确性、可维护性、可验证性；不确定时选择更保守、更安全、更贴近现有代码的方案。

## 项目概览

- mosdns-neo 是基于上游 mosdns 的插件化、配置驱动 DNS 转发器，GPLv3 许可。
- 入口与生命周期：`main.go`、`coremain/`；日志：`mlog/`。
- 通用组件：`pkg/`（cache、matcher、server、upstream、transport、dnsutils、query_context 等）。
- 插件：`plugin/{data_provider,matcher,executable,server}/`，以及 `plugin/mark`。
- 使用文档：`docs/usage/`；安全策略：`SECURITY.md`；发布说明由 `cliff.toml` 根据提交历史生成。
- 运行环境：Go 1.26（`go.mod` 的 `go 1.26.0`），发布构建使用 `CGO_ENABLED=0`，需兼容 Linux、Darwin、FreeBSD、Windows 及多架构交叉编译（见 `release.py`）。

## 常用命令

```bash
gofmt -l .                       # 必须无输出
go build ./...                   # 构建全部包
go vet ./...                     # 静态检查
go test -race ./...              # 与 CI 一致（.github/workflows/test.yml）
go test -race ./pkg/cache        # 只测目标包，日常优先用这个
staticcheck ./...                # 若本机已安装
govulncheck ./...                # 依赖变更后执行
```

- `go test ./...`（含 `-race`）必须在离线、非特权环境稳定通过。测试遇到以下依赖时按对应路径改写，而不是跳过整个用例：
  - **公网/真实上游 DNS** → 实现 `upstream.Upstream` 的进程内假上游，或用 `dns.Server`/`dns.Client` 在 `127.0.0.1:0` 启动本地假服务器返回固定报文；禁止连接任何非 loopback 地址或解析测试域名。
  - **固定端口** → 绑定 `127.0.0.1:0`（IPv6 用 `[::1]:0`），从 `Listener.Addr()` / `PacketConn.LocalAddr()` 读取实际端口后再构造客户端；禁止写死 `53`、`853` 等端口，禁止复用未确认释放的端口。
  - **root / CAP_NET_ADMIN / 内核 nftables、ipset** → 优先把系统调用封装为可注入接口并测试参数生成与错误分支；无法注入时在用例开头检测权限/能力，缺失则调用 `t.Skip("requires CAP_NET_ADMIN")` 等并写明原因；禁止在测试中 `sudo` 或修改主机网络配置。
  - **真实时间/外部进程/仓库外路径** → 改为注入时钟或用有界 channel 同步；临时文件只用 `t.TempDir()`。
- 不得用环境变量或 build tag 让 CI 默认执行上述外网/特权测试；确需手工验证的场景写成文档中的独立步骤，不进入 `go test ./...`。
- 涉及服务端/CLI 的改动，除单元测试外至少做一次本地回环冒烟：在 `mktemp -d` 中生成仅监听 `127.0.0.1:0`、上游指向本地临时假 DNS 服务的配置，后台启动进程并从启动日志读取实际监听地址，用客户端请求该地址验证响应，随后终止进程并删除临时目录；若断言可自动化，将该步骤固化为 `*_test.go` 集成用例。

## 代码质量规范

### 通用原则

- 优先使用标准库和仓库已有依赖/工具函数；不引入重复职责的新库。
- 修改导出符号前先查全部引用（调用方、测试、文档），保持签名与行为一致；确需破坏兼容时按「破坏性变更」处理。
- 错误用 `fmt.Errorf("...: %w", err)` 包装并保留原因；对用户配置错误返回错误，不用 panic 代替校验。`panic` 仅用于注册冲突、不可能到达的编程不变量。
- 所有阻塞/网络/上游调用传递 `context.Context`，尊重超时与取消；禁止在热路径上无界启动 goroutine 或无界缓冲。
- 并发：共享状态用 mutex/atomic/channel 明确保护；`-race` 必须通过。需要清理的资源实现幂等 `Close()`（可配合 `sync.Once`/`WaitGroup`），并确保配置初始化失败路径不泄漏 socket、goroutine、timer、文件句柄。
- 警惕分配与拷贝：DNS 报文、缓存、匹配器、连接池等热路径避免不必要的大对象复制；只在必要时拷贝响应/请求，并保持 EDNS、DO 位等状态不被意外修改。
- 解析与反序列化（DNS 报文、规则文件、缓存 dump、HTTP 请求体）必须有大小/数量/时间上限，并对畸形输入返回错误而非崩溃或过量分配。
- 安全默认值不可回退：API 默认仅内网访问（`api.allow_public` 才放开）、服务器默认超时与请求头限制、缓存 dump 的大小与条目限制、上游响应校验与随机查询 ID 等，修改前确认 `docs/usage/security.md` 与 `SECURITY.md` 约束。
- 删除死代码与临时调试输出；不要留下占位实现、静默降级或吞掉错误。

### 插件约定

- 每个插件在自身包内 `init()` 调用 `coremain.RegNewPluginFunc(PluginType, Init, func() any { return new(Args) })`；需要出现在配置中的插件必须在 `plugin/enabled_plugins.go` 中空导入注册。
- `Args` 字段使用 `yaml` tag；默认值集中在 `args.init()`（`utils.SetDefault*`）；未知字段由 `utils.WeakDecode`（`ErrorUnused: true`）拒绝，不要绕过它手工解码。
- 在 `Init`/构造函数中完成参数校验（非空、范围、互斥项、地址格式、重复项等），失败时返回清晰错误；不要在运行期才暴露可提前发现的配置错误。
- 实现对应接口（如 `sequence.Executable`、`sequence.Matcher`、`sequence.RecursiveExecutable`、`data_provider` 等），需要快捷配置或 `sequence` 语法支持时同步注册（如 `sequence.MustRegExecQuickSetup`）。
- 日志使用注入的 `bp.L()`（zap），禁用全局日志；不要在日志中输出敏感配置或完整用户数据。
- 涉及指标时通过 `bp.M().GetMetricsReg()` 注册并带稳定前缀/标签，避免重复注册。
- 保持现有文件头：源自上游的文件保留 GPLv3 许可证头；不要删除或改写已有版权声明。新文件遵循所在包的现有风格。

### 兼容性与行为变更

- 修改配置字段默认值、行为语义、API 路由/方法/权限、错误结果或 `sequence` 语法时，视为用户可见变更，必须同步文档并在提交中说明影响与迁移方式。
- 破坏性变更在提交标题使用 `!`（如 `feat(sequence)!: ...`）并在正文写 `BREAKING CHANGE:` 说明。

## 测试覆盖与测试类型

测试文件与源码同目录，命名 `*_test.go`，默认同包测试；只有需要验证公开契约时才用 `_test` 包。优先表驱动测试，每个用例命名清晰，断言具体值/错误/状态，而不是只断言 `err != nil`。

### 需要的测试类型

| 类型 | 要求 |
| --- | --- |
| 单元测试 | 覆盖正常路径、边界值、空/nil、非法输入、错误路径与状态转换；表驱动为主。 |
| 配置解析/校验测试 | 插件参数解码、默认值、未知字段拒绝、非法值报错、兼容旧配置格式。 |
| 回归测试 | 每个 bug 修复都要增加能在修复前失败的用例，覆盖触发条件与相邻边界。 |
| 集成/端到端测试 | 用 `127.0.0.1:0` 临时端口启动真实 UDP/TCP/DoT/DoH/DoQ server，用进程内假上游（`testUpstream`/本地 DNS handler）验证请求-响应链路；必须关闭所有 listener/client 并等待 goroutine 退出。 |
| 并发测试 | 对缓存、连接复用、限速、sequence、matcher 等共享状态构造并发读写，配合 `go test -race`；使用 channel/WaitGroup 同步，避免靠长时间 `time.Sleep` 碰运气。 |
| 模糊测试 | 适合解析器、规则匹配、DNS 报文编解码、缓存 dump 解码等安全敏感入口；使用固定 seed 与有界输入，不依赖外部资源。 |
| 基准测试 | 性能相关改动（匹配器、缓存、连接池、上游选择、序列执行）提供 `Benchmark*`，关注 `-benchmem` 分配次数/字节数；不要在普通单测中断言墙钟耗时。 |
| 受限功能测试 | ipset/nftset/特权操作优先通过可注入的系统调用封装测试参数与错误分支；无法注入时检测权限/内核能力，缺失则 `t.Skip("requires ...")` 并写明所需能力，不得以 root 运行测试或改动主机网络配置。 |

### 覆盖与稳定性要求

- 覆盖新增/修改代码的所有行为分支、错误路径与配置校验分支；覆盖率数字不是目标，但不得用删测试、跳过断言或放宽边界来换取通过。
- 测试不得访问非 loopback 地址、不得监听固定端口、不得写入仓库外路径；网络用例从 `127.0.0.1:0` 监听并读取实际端口，临时文件用 `t.TempDir()`，并在 `t.Cleanup`/`defer` 中关闭 listener、client、goroutine 与文件句柄。
- 测试必须确定性、相互隔离、可并行安全；禁止依赖执行顺序、真实时间精度或系统时钟跳变。
- 只运行受影响的包即可快速迭代（`go test -race ./plugin/executable/cache`）；提交前至少验证 CI 同等的 `go build ./...` 与相关包 `go test -race ./...`。
- 需要新增测试时，只针对真实行为与可被消费者观察到的缺陷；不要写只验证常量、日志文案、接线或恒真断言的测试。

## 依赖审查

新增、升级、删除依赖时必须评估并记录理由：

1. 是否有必要：优先标准库或仓库已有依赖；不接受功能重叠、仅用一两个小函数却引入大依赖树的库。
2. 许可证：必须与 GPLv3 兼容；拒绝许可不明、AGPL 或附加限制性条款的依赖。
3. 安全与维护：检查最近发布/提交、维护活跃度、已知 CVE（`govulncheck ./...`）、是否废弃；升级时修复的漏洞写入提交说明。
4. 构建影响：保持 `CGO_ENABLED=0` 可构建，检查传递依赖数量、二进制体积、Go 1.26 兼容性以及对 `release.py` 各 GOOS/GOARCH 交叉编译的影响。
5. 模块卫生：使用 `go mod tidy` 更新 `go.mod`/`go.sum`，禁止手改 `go.sum`；非必要不新增 `replace`，已有例外需在提交说明中解释来源与安全性。
6. 提交隔离：依赖变更使用独立提交（`chore(deps): ...` / `build(deps): ...`），不与功能修复混在一起；相关安全修复可单独说明。

## 文档更新

用户可见变更必须与代码同一提交或同一 PR 中更新文档，不允许“后续补文档”：

- 配置字段、默认值、校验规则、错误结果、行为变化：更新对应 `docs/usage/*.md`（`config.md`、`sequence.md`、`forward.md`、`cache.md`、`servers.md` 等）。
- 新增页面或插件大类：同步更新 `docs/usage/index.md` 目录表与阅读建议。
- CLI 命令/参数/输出示例：更新 `docs/usage/cli.md`，并保持实际 `--help` 与文档一致。
- 安全默认值、权限、监听、API 暴露相关变更：同步更新 `docs/usage/security.md` 与 `SECURITY.md`（如涉及策略/范围）。
- 快速开始、特性列表、构建/运行方式变化：更新 `README.md`。
- 文档使用中文，代码标识符/配置键/命令保持英文原文；给出可直接运行的配置片段、默认值、边界限制与失败时的结果（如查询返回 `SERVFAIL`）。
- 发布说明由 `cliff.toml` 自动生成，不要手工维护 CHANGELOG；用规范提交信息保证分组正确。

## 提交规范

采用 Conventional Commits，与 `cliff.toml` 的解析规则一致：

```text
<type>(<scope>): <简短主题>

<正文：为什么改、改了什么、影响与风险>

<footer：BREAKING CHANGE / Refs #123>
```

- 允许的 `type`：`feat`、`fix`、`perf`、`refactor`、`docs`、`test`、`build`、`ci`、`chore`、`revert`。
- `scope` 可选，建议使用模块/插件名：`sequence`、`cache`、`forward`、`server`、`http`、`upstream`、`transport`、`dnsutils`、`api`、`matcher`、`bootstrap`、`deps`、`docs` 等。
- 主题使用简短祈使句（仓库历史以英文为主，可延续英文；不要只写“update”“fix bug”）。
- 一个提交只做一件事：功能、修复、依赖、格式化、文档尽量拆分；不得夹带无关重构或临时文件。
- 破坏性变更：标题加 `!` 且正文/ footer 写 `BREAKING CHANGE: <影响与迁移方式>`。
- 提交正文说明动机、行为变化、验证命令与结果；涉及安全修复时说明影响范围，但不要把未公开漏洞细节写进公开提交（按 `SECURITY.md` 协调披露）。

## 完成前检查清单

- [ ] `gofmt -l .` 无输出，`go vet ./...` 通过。
- [ ] `go build ./...` 通过；相关包 `go test -race ./...` 通过。
- [ ] 新行为/修复均有对应测试，错误路径、边界输入与并发场景已覆盖。
- [ ] 导出符号变更已检查全部调用方、测试与文档。
- [ ] 资源（listener、连接、goroutine、文件、timer）在成功和失败路径都正确关闭。
- [ ] 配置校验、安全默认值与大小/超时限制未被削弱。
- [ ] `docs/usage/`、`SECURITY.md`、`README.md` 已按需同步。
- [ ] 依赖变更已做许可证/CVE/交叉编译审查，并使用规范提交类型。
- [ ] 提交信息符合 Conventional Commits，且只包含本次相关改动。
