<p align="center">
  <img src="assets/logo.png" width="96" height="96" alt="CPA QwenWork logo">
</p>

<h1 align="center">CPA QwenWork</h1>

<p align="center">
  把 <b>千问办公（QwenWork）</b> 接入 <a href="https://github.com/router-for-me/CLIProxyAPI">CLIProxyAPI</a> 的原生插件
</p>

<p align="center">
  <a href="https://github.com/MrLiuGangQiang/cpa-qwenwork-plugin/releases"><img src="https://img.shields.io/github/v/release/MrLiuGangQiang/cpa-qwenwork-plugin?label=release" alt="Release"></a>
  <img src="https://img.shields.io/badge/platform-macOS%20%7C%20Linux%20%7C%20Windows-0078d4" alt="macOS, Linux, Windows">
  <img src="https://img.shields.io/badge/CLIProxyAPI-plugin-4f46e5" alt="CLIProxyAPI plugin">
  <img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license">
</p>

<p align="center">
  <a href="CHANGELOG.md">更新日志</a> ·
  <a href="docs/ARCHITECTURE.md">架构说明</a> ·
  <a href="NOTICE.md">来源说明</a>
</p>

千问办公没有公开的模型 API，也没有可以长期保存的厂商 Key：它通过 OAuth 登录，再按需换取 2 小时有效的 MaaS 临时票。本项目将这套链路实现为 CLIProxyAPI 原生插件，提供 OAuth 设备码登录、本机客户端登录态导入、按账号动态发现模型（静态兜底）、流式与工具调用、图片输入、账号级额度查询，以及独立的账号管理控制面板。

> [!WARNING]
> 本项目仅供学习与技术交流。请使用你自己有权使用的账号，并遵守千问办公的服务条款。项目与阿里、通义千问无隶属关系，使用后果由使用者自行承担。

## 特性

| 能力 | 说明 |
| --- | --- |
| `model_provider` | 按账号动态获取千问办公模型目录并缓存，失败时回退 14 个内置模型；默认 `qwenwork/` 前缀 |
| `auth_provider` | OAuth 设备码登录（PKCE）与自动续期、本机客户端登录态导入，支持多账号 |
| `executor` | `chat-completions`：SSE 流式、工具调用、图片输入、思考标签过滤 |
| `quota_provider` | 个人钱包额度、企业共享额度、重置时间与历史峰值进度 |
| `management_api` | 独立账号控制面板：账号列表、额度、动态模型、OAuth 登录、启停、导入导出，以及鉴权管理接口 |

Responses 与 Anthropic Messages 请求由 CLIProxyAPI 内核转换，插件实现 `chat-completions`。

## 工作原理

```text
CPA 模型列表请求
  └─ model.for_auth
       ├─ GET {origin}/algo/api/v2/model/list?Encode=1   → COSY 签名
       ├─ GET {origin}/api/desktop/chat-modes
       └─ 合并并按账号缓存 → 接口失败时回退内置模型

CPA 请求
  └─ executor
       ├─ 取凭据（OAuth 文件 / 本机客户端登录态）
       ├─ POST /api/desktop-sessions   → 2 小时 sk-mm 票（按 token 缓存）
       └─ POST {base_url}/v1/chat/completions
            └─ SSE 回传 → host.stream.emit
```

插件只把 OAuth/设备令牌发送给千问办公网关和换票返回的 MaaS 地址，不向第三方转发凭据。

## 安装

### 通过 CPA 插件市场

在 CLIProxyAPI 的插件市场搜索并安装 `CPA QwenWork`（插件 ID：`cpa-qwenwork`）。

### 手动安装

1. 从 [Releases](https://github.com/MrLiuGangQiang/cpa-qwenwork-plugin/releases) 下载对应平台的压缩包，例如：

```text
cpa-qwenwork_0.4.3_linux_amd64.zip
```

2. 解压得到平台动态库：

- Linux：`cpa-qwenwork.so`
- macOS：`cpa-qwenwork.dylib`
- Windows：`cpa-qwenwork.dll`

3. 放到 CPA 插件目录：

```text
<CPA 数据目录>/plugins/<goos>/<goarch>/cpa-qwenwork-v<版本>.<ext>
```

例如 Linux amd64：

```text
<CPA 数据目录>/plugins/linux/amd64/cpa-qwenwork-v0.4.3.so
```

4. 在 `config.yaml` 启用：

```yaml
plugins:
  enabled: true
  configs:
    cpa-qwenwork:
      enabled: true
```

5. 重启 CPA，或在插件页停用再启用。

> 插件 ID 为 `cpa-qwenwork`；内部 provider ID 保持 `qwenwork`，以复用已有凭证、筛选标签和 `qwenwork/` 模型前缀。请不要同时启用 `qwork-oauth` 与本插件。

## 独立控制面板

安装并启用插件后，在 CPA 侧栏的插件菜单中打开 **QwenWork**，即可进入 **QwenWork 控制面板**：

- 查看每个账号的启用状态、套餐、Token 过期状态、个人钱包或企业共享额度，并在顶部汇总剩余总积分与总额度；
- 支持在「卡片」和「列表」视图之间切换；列表视图使用单一整体容器并记住当前视图偏好；
- 通过 OAuth 设备码登录添加账号，支持多账号管理；
- 按账号查看动态发现的模型目录、上下文长度、输出上限、视觉与推理能力，并可手动刷新模型缓存；
- 启用/禁用账号；当前插件 ABI 没有 `host.auth.delete`，彻底删除仍请在 CPA 凭证页操作；
- 导入/导出千问办公凭证 JSON，导入前提供脱敏预览，覆盖已有账号时保留未出现在导入内容中的字段。

### 使用与运维

- **概览与账号**：点版本号查看更新说明或立即重查。只在点击时查询公开的 GitHub 正式版，成功结果缓存 6 小时，手动重查最小间隔 10 秒。不自动下载安装。
- 点账号的「刷新」只重查该账号；「低额度」「将到期」可与搜索组合使用。点总额度查看按时间排序的到期与重置明细。将到期只计算提醒期内的每日积分和其他积分，不计月度或共享池重置。个人账号没有额度上限时，百分比基于观察到的峰值，仅作参考。
- 卡片和列表都在账号名下显示续期状态与下次检查倒计时。绿色「自动续期中」、黄色「续期失败」、红色「需重新授权」。点击状态即可打开「详情」。
- 「详情」显示自动续期状态、预计检查时间、访问与刷新令牌的有效期、最后刷新、连续失败和冷却状态。支持手动刷新和重新授权；重新授权必须核对原账号 UID，不能切换为其他账号。本机账号请在客户端重新登录。诊断默认只读，检查凭证、刷新条件、账户、钱包、企业重置和模型目录，报告可下载，不包含账号或令牌。若勾选「诊断时实际刷新令牌并保存」，需要再次确认才会先刷新并写回 CPA。
- **用量与积分**：按今天、近 7 天或近 30 天查看请求、成功、失败、429、Token、模型分布与各账号的余额趋势。按北京时间分日；每次执行器调用只计一次，流式取最后一份累计用量，不估算未上报的 Token。CPA 自身的重试可能产生多次执行器调用。
- 积分按查询时的余额采样，每天保存最后余额。估算消耗是相邻 24 小时内快照余额下降的合计，不是账单；到期、重置、其他客户端和同一共享池的多个账号都会影响结果。没有可比较快照时显示「—」。
- **模型与调度**：保存配置通过 CPA 原生配置 PATCH 接口，仅提交面板可编辑的字段。默认由 CPA 调度；启用轮询或积分优先后，仅在宿主提供的千问办公候选中选取账号，先尊重宿主优先级，再考虑连续失败、余额与上次选择顺序。混合提供商请求仍交给宿主。仅使用最近一小时查询到的额度，重启后需重新查询。不在插件内跨账号重放请求。
- 在账号「模型」弹窗启用或排除单个模型。不会清除账号通配规则、插件全局规则或其他模型的配置；CPA 自身的排除规则仍然适用。
- **操作日志**：最近 200 条面板管理操作、认证续期与配置重载记录。统计和日志保存到运行 CPA 的用户配置目录下的 `cpa-qwenwork/history.json`，按约 2 秒批量写入并在正常退出时保存。可用环境变量 `CPA_QWENWORK_DATA_DIR` 指定独立目录，多实例请分别指定。统计只保存聚合数据、模型 ID 和脱敏账号标识，不保存对话或原始错误。文件不可读时不会覆盖原文件，面板提示仅保留内存记录。

安全边界：`/v0/resource/plugins/cpa-qwenwork/panel` 只返回纯静态 HTML/CSS/JS，不直接读取凭据、不请求千问办公上游，也不在页面源码中内嵌动态数据。账号、额度、模型、登录与导入导出全部通过需要 CPA 管理密钥保护的 `/v0/management/plugins/cpa-qwenwork/...` 接口完成。页面会优先从 CPA 管理端登录态（`cli-proxy-auth`、session/localStorage 或 URL 参数）自动读取 Management Key，也可手动输入。

> 导出的 JSON 包含完整 OAuth 访问令牌、刷新令牌及本机登录目录，请仅在可信设备上保存和传输。

## 配置

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `auth_dir` | `%APPDATA%\QwenWorkCN` | 千问办公客户端登录态目录 |
| `model_prefix` | `qwenwork` | 模型名前缀；留空则使用上游原始模型 ID |
| `base_url` | 空 | 覆盖换票返回的 MaaS 地址，一般无需填写 |
| `default_model` | 空 | 默认模型原始 ID，例如 `flash`，启用后可用 `qwenwork/default`（前缀跟随配置） |
| `model_exclusions` | 空 | 插件全局排除规则字符串，逗号分隔、支持 `*` |
| `account_scheduler` | `builtin` | 交给 CPA，或选择 `round_robin`（轮询）、`credits`（剩余积分优先） |
| `cooldown_seconds` | `60` | 429 未提供有效 Retry-After 时的冷却秒数，10–3600 |
| `auto_renew` | `true` | 全局 OAuth 自动续期；关闭后仅保留面板手动刷新，不影响额度刷新或临时票换取 |
| `quota_refresh_minutes` | `0` | 面板可见且空闲时刷新：0（关闭）、15、30、60 分钟 |
| `low_credit_percent` | `20` | 低额度提醒百分比，1–100 |
| `expiry_days` | `7` | 将到期提醒天数，1–90 |

## 登录与授权

### 从 CPA 登录（推荐，多账号）

1. 打开插件卡片的「账号授权」→「添加账号」，或在独立控制面板点击「添加账号」；
2. 按 CPA 浏览器设置打开授权页，登录千问办公账号；
3. 浏览器最后提示打开 `qwenwork-cn://` 时取消即可，不影响取票；
4. CPA 自动轮询，并在 `oauth/` 目录生成 `qwenwork-<uid>.json`。

每个账号对应一份凭证，可在「凭证文件」页停用或删除。

### OAuth 自动续期

官方 OAuth 账号有可用的刷新令牌时，自动续期默认生效。保持 CPA 运行即可，不用常开面板，也不用开启额度自动刷新。升级后让 CPA 重新加载插件和已有凭证即可。

在「概览与账号」工具栏，点击「卡片 / 列表」左侧的「自动续期」开关即可全局开启或关闭，由 CPA 保存。关闭后不再自动轮换 OAuth 令牌，仍可通过「详情 → 刷新令牌」手动操作。倒计时对应预计续期检查时间，归零后显示「等待检查」，面板只向 CPA 读取结果，不靠倒计时触发续期或查询额度。

- 通常在访问令牌到期前 10 分钟续期。已到期的账号不再额外等 50 分钟；未提供到期时间时，按约 50 分钟安排检查。
- 调用模型或查询额度时也会检查凭证。换票或查询账户遇到认证拒绝时，会尝试续期并重试一次，不会重复发送已开始的流式对话。
- 续期结果写回 CPA 原账号。可在账号「详情」查看状态；若显示「需重新授权」，说明刷新令牌缺失、已过期或被拒绝，需要重新登录。禁用账号暂停续期，本机登录态仍由千问办公客户端维护。

### 导入本机客户端登录态

仅 Windows 支持本机登录态导入。本机已登录千问办公时，新建 `oauth/qwenwork-local.json`：

```json
{
  "type": "qwenwork",
  "provider": "qwenwork",
  "oauth_provider": "qwenwork",
  "auth_kind": "local",
  "account_id": "qwenwork-local",
  "disabled": false,
  "auth_dir": "C:\\Users\\<用户>\\AppData\\Roaming\\QwenWorkCN",
  "name": "千问办公（本机登录）",
  "display_name": "本机登录",
  "key_source": "local"
}
```

插件按请求读取本机客户端登录态并通过 DPAPI 解密，不复制登录文件，也不轮换 refresh token。客户端退出登录后该凭证失效。

## 模型

模型列表与凭证状态绑定：只有存在至少一个启用中的 QWork 凭证时才暴露模型；全部凭证停用或删除后，模型列表自动为空。

每个启用凭证会优先请求千问办公客户端模型目录：

- `GET {origin}/algo/api/v2/model/list?Encode=1`：使用 OAuth token 生成 COSY 签名，获取当前账号开放的模型及 `max_input_tokens`、`is_vl`、`is_reasoning` 等元数据；
- `GET {origin}/api/desktop/chat-modes`：补充桌面客户端的直连模型目录和新版显示名称；
- 两个目录按模型 key 合并，每个账号缓存 15 分钟；`chat-modes` 不可用时使用 `model/list` 降级缓存 5 分钟；
- 两个接口均不可用时，自动回退到下面 14 个内置模型。`model_prefix` 与 `excluded_models` 过滤对动态和静态模型同样生效。

以下为**静态兜底模型**：

| 模型 | 说明 |
| --- | --- |
| `qwenwork/flash` | 标准，极速全能，支持视觉 |
| `qwenwork/pro` | 高级，性能均衡 |
| `qwenwork/qwen4-max` | 旗舰，支持视觉 |
| `qwenwork/qwen3.8-max-preview` | 全维旗舰 |
| `qwenwork/qwen3.8-flash` | 轻量高频 |
| `qwenwork/minimax-m3.1-flash` | 多模态办公 |
| `qwenwork/glm-5.4` | 编程与多步骤 |
| `qwenwork/ling-3.1-flash` | 长程推理 |
| `qwenwork/deepseek-flash` | 视觉推理 |
| `qwenwork/deepseek-v4-pro` | 深度推理 |
| `qwenwork/glm-5.3` | 百万上下文 |
| `qwenwork/glm-5.3-flash` | 轻量多模态 |
| `qwenwork/kimi-k3.1-pro` | 长上下文 |
| `qwenwork/step-5-preview` | 多模态 CLI |

## 额度

- **个人版**：读取 `account-context` 与 `wallets`，展示月度订阅积分、其他积分和每日积分，并从 `active_wallets.wallets[]` 的 `valid_to` 读取各桶到期/重置时间；单个钱包余额不等于桶总额时会按多个钱包组合匹配。
- **个人版时间回退**：每日积分缺少匹配钱包时显示北京时间次日 0 点；其他积分无法匹配时不显示到期时间；分页截断或过期的钱包不参与推断。
- **企业共享额度**：企业账号个人钱包通常为 `0`，插件会改用 `account-context.data.quota` 中的 `remaining`、`total`、`used` 和 `exceeded` 生成进度，不再误显示 `0.00 积分`，并显示 `enterprise/quota` 返回的下次重置时间。
- **企业版容错**：即使 `/wallets` 或企业配额设置接口失败，只要账户接口返回共享额度池，仍可正常显示，重置时间回退到套餐刷新/到期时间或下月 1 日。

## 管理面板与接口

静态浏览器资源（不需要管理密钥，但只返回静态内容，不读取凭据）：

| 资源 | 说明 |
| --- | --- |
| `/v0/resource/plugins/cpa-qwenwork/panel` | 独立控制面板，侧栏菜单名 `QwenWork` |
| `/v0/resource/plugins/cpa-qwenwork/icon.png` | 插件静态图标 |

以下管理接口均需要 CPA 管理密钥（`Authorization: Bearer <key>` 或 `X-Management-Key`）：

| 方法与路径 | 说明 |
| --- | --- |
| `GET /v0/management/cpa-qwenwork/api/state` | 兼容旧版的单账号/摘要状态接口 |
| `GET /v0/management/plugins/cpa-qwenwork/dashboard` | 全部千问办公账号、额度和模型缓存摘要；可选 `auth_index` 单独查询 |
| `GET /v0/management/plugins/cpa-qwenwork/updates?refresh=1` | 查询正式发布版本；不带 refresh 时可使用缓存 |
| `GET /v0/management/plugins/cpa-qwenwork/usage` | 最近 30 天请求统计和余额快照 |
| `GET /v0/management/plugins/cpa-qwenwork/audit` | 脱敏操作日志 |
| `POST /v0/management/plugins/cpa-qwenwork/account/models` | 修改单账号规则，字段为 auth_index、model（原始 ID）、excluded（布尔值） |
| `POST /v0/management/plugins/cpa-qwenwork/account/refresh` | 手动刷新指定 auth_index 的 OAuth 授权 |
| `POST /v0/management/plugins/cpa-qwenwork/diagnostics` | 对指定 auth_index 运行只读诊断 |
| `PATCH /v0/management/plugins/cpa-qwenwork/config` | CPA 宿主接口，更新面板可编辑配置 |
| `GET /v0/management/plugins/cpa-qwenwork/models?auth_index=<idx>&refresh=1` | 按账号发现模型目录；`refresh=1` 跳过缓存重新请求上游 |
| `POST /v0/management/plugins/cpa-qwenwork/account/disabled` | 启用或禁用账号，写入宿主机认证文件 |
| `POST /v0/management/plugins/cpa-qwenwork/login/start` | 发起 OAuth 设备码登录；传 `auth_index` 时为指定账号重新授权 |
| `GET /v0/management/plugins/cpa-qwenwork/login/poll?state=<state>` | 轮询登录状态，成功后保存凭证到 CPA |
| `POST /v0/management/plugins/cpa-qwenwork/transfer/preview` | 脱敏预览待导入凭证 |
| `POST /v0/management/plugins/cpa-qwenwork/transfer/export` | 导出所选账号的完整凭证 JSON |
| `POST /v0/management/plugins/cpa-qwenwork/transfer/import` | 导入所选账号，覆盖时保留现有字段 |

## 测试

```bash
go vet ./...
go test ./...
node --test internal/cpa/assets/panel.test.cjs
```

面板测试使用 Node.js 内置测试器，不安装 npm 依赖、不启动浏览器。

## 构建

需要 Go 1.27+ 与 C 编译器（Linux/macOS：gcc/clang；Windows：MinGW-w64）。

```bash
# Linux
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath \
  -ldflags "-s -w -X github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/cpa.Version=0.4.3" \
  -o bin/cpa-qwenwork.so ./cmd/qwenwork-plugin

# macOS
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath \
  -ldflags "-s -w -X github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/cpa.Version=0.4.3" \
  -o bin/cpa-qwenwork.dylib ./cmd/qwenwork-plugin

# Windows
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath \
  -ldflags "-s -w -X github.com/MrLiuGangQiang/cpa-qwenwork-plugin/internal/cpa.Version=0.4.3" \
  -o bin/cpa-qwenwork.dll ./cmd/qwenwork-plugin
```

推送 `v*` 标签会触发 Release 工作流，构建 macOS、Linux、Windows 的 amd64/arm64 动态库，并生成 `checksums.txt`。

## 已知限制

- 千问办公没有公开 API，模型目录使用客户端内部接口；接口不可用时自动回退内置模型，但上游改版仍可能影响调用；
- 上游对免费账号按模型限流，批量调用需要控制频率；
- MaaS 票有效期为 2 小时，插件自动换取并在 401/403 时重试一次；
- 本机客户端登录态导入仅 Windows；
- 当前插件 ABI 未提供 `host.auth.delete`，控制面板支持启用/禁用但暂不支持彻底删除凭证；
- 非官方项目，服务端接口变化可能需要后续适配。

## 来源与许可

本项目基于 [wangxiaoshuai136/cpa-plugin-qwork-oauth](https://github.com/wangxiaoshuai136/cpa-plugin-qwork-oauth) 的 MIT 许可代码实现，新增独立品牌、`cpa-qwenwork` 插件 ID、企业共享额度修复与动态模型发现；动态模型发现及 COSY 签名参考并适配自 [ye4241/omc-qwenwork-oauth](https://github.com/ye4241/omc-qwenwork-oauth)；独立控制面板与管理密钥自动读取流程参考并适配自 [ygq-future/cpa-workbuddy](https://github.com/ygq-future/cpa-workbuddy)。来源和版权说明见 [NOTICE.md](NOTICE.md) 与 [LICENSE](LICENSE)。

MIT © 2026 MrLiuGangQiang