# 架构与实现说明

## 1. 角色

插件在 CLIProxyAPI 内核进程内运行，通过 C ABI v1 / Schema v10 与宿主交换 JSON-RPC 消息。它不启动独立服务，也不监听端口。

```
┌────────────┐   plugin.register / model.static / auth.* / executor.*   ┌──────────────┐
│ CPA 内核   │ ───────────────────────────────────────────────────────▶ │ cpa-qwenwork.dll │
│ (Go)       │ ◀─────────────────────────────────────────────────────── │ (Go c-shared)│
└────────────┘        JSON over C ABI（host.call 回调用于流式）          └──────────────┘
```

## 2. 注册的能力

| 能力 | 处理函数 |
|---|---|
| `model_provider` | `model.static`、`model.for_auth` |
| `auth_provider` | `auth.identifier`、`auth.parse`、`auth.login.start/poll`、`auth.refresh` |
| `executor` | `executor.identifier`、`executor.execute`、`executor.execute_stream` |
| `quota_provider` | `quota.identifier/describe/fetch` |
| `management_api` | `plugin.management.register/handle`，提供独立静态控制面板、账号管理与凭证导入导出接口 |

## 3. 鉴权模型

### 3.1 OAuth 设备码（多账号）

1. `auth.login.start`：生成 PKCE（S256）与 nonce/machine_id，返回
   `https://gateway.qwenwork.cn/device/selectAccounts?...`；
2. 服务端 302 到 `qwenwork.cn/oauth2/auth`，用户在浏览器完成登录；
3. `auth.login.poll`：`GET /api/v1/deviceToken/poll?nonce=&verifier=&challenge_method=S256`，
   404 表示等待，200 返回 `token` / `refresh_token` / 过期时间；
4. 插件用 token 调 `/api/v1/adapter/user/account-context` 取 uid 与昵称；
5. 返回 `AuthData`，`FileName` 固定为 `qwenwork-<uid>.json`，内核落盘到 `oauth/`。

**自动续期**（仅启用中的官方 OAuth 账号）：

- 全局开关 `auto_renew` 默认开启。面板单独 PATCH 这个布尔字段并回读运行时设置。关闭时不再注册续期计划，忽略已排队的宿主刷新回调，不执行请求前续期及认证失败后的续期重试。面板手动刷新、重新授权与 MaaS 临时票管理继续可用。
- 登录、解析和刷新时计算下一次检查时间，并设置 `NextRefreshAfter` 和 `Attributes.refresh_interval_seconds`。前者只限制最早刷新时间，后者使 CPA 在刷新成功、清除时间限制后仍能继续调度。到期时间保留在凭证 JSON，不再作为宿主调度元数据重复计算提前量。
- 一般提前 10 分钟续期；接近或已过期时立即检查。新签发的短时令牌在有效期中点检查，避免循环刷新；有效期未知时按上次刷新或更新时间加 50 分钟兜底。若刷新令牌更早到期，则在其到期前尝试一次。
- 宿主调用 `auth.refresh` 时，插件通过官方网关的 `POST /api/v1/deviceToken/refresh` 提交刷新令牌、客户端 ID 和回调地址，不带访问令牌、不跟随重定向。返回更新后的 `StorageJSON` 交给 CPA 持久化，不在回调中递归保存。
- 请求和面板路径在使用前检查凭证。需要续期时，先定位 CPA 中可保存的原文件，换取令牌后再次读取，核对身份、启停状态和原令牌，仅合并授权字段并调用 `host.auth.save`。并发请求复用同一次换取结果，旧会话和模型缓存失效。刷新令牌缺失、过期或被拒绝时提示重新授权，不自动打开登录页。

### 3.2 本机登录态（单机导入）

`auth.parse` 接受 `auth_kind: local` 的 JSON，只记录 `auth_dir`。执行请求时实时读取：

```
Local State (DPAPI) → 32B AES key → auth-v2.dat (v10, AES-256-GCM) → JWT
```

不复制文件、不刷新 refresh token，因此不会与客户端互相踢下线。

## 4. 模型发现与调用

`model.for_auth` 会按启用凭证动态发现模型，并把结果缓存到插件内存：

```
model.for_auth
  → credentialFromStorage(storage_json)
  → GET {origin}/algo/api/v2/model/list?Encode=1  // COSY 签名，携带 uid/token
  → GET {origin}/api/desktop/chat-modes           // Bearer token + 客户端版本头
  → 按 key 合并目录（chat-modes 覆盖同 key 元数据）
  → 按账号缓存 15 分钟（chat-modes 失败时降级缓存 5 分钟）
  → 失败回退到 modelDefs 内置的 14 个静态模型
```

模型元数据会映射为宿主 `ModelInfo`（显示名、描述、上下文长度、输出上限、视觉/推理能力），并继续经过 `model_prefix` 和 `excluded_models` 过滤。执行阶段，静态模型直接放行；其他模型会先检查账号的动态目录，确认存在后才转发给上游。

```
executor.request
  → credentialUse.prepare                    // OAuth 到期检查与续期，或读取本机登录态
  → POST {origin}/api/desktop-sessions        // 2h 票，按 token 缓存
  → POST {base}/v1/chat/completions
      headers: Authorization: Bearer sk-mm-…
               Accept-Encoding: identity      // 关键：避免 gzip 头错配
  → 非流式：整个 JSON 回传
  → 流式：逐行读取 SSE，经 host.stream.emit 推送，最后 host.stream.close
```

注意：`executor.execute_stream` 不能直接返回 `chan`，必须走 `host.stream.emit`，否则内核报
`json: unsupported type: <-chan ...`。

## 5. 额度口径

| 指标 | 来源 | 说明 |
|---|---|---|
| 可用总额和总额度 | `/api/v1/adapter/user/account-context?include=quota` | 分别取 `quota.remaining` 和 `quota.total`，缺失的值留空 |
| 每月订阅积分和其他积分 | `/api/v1/adapter/user/wallets` | `monthly_credits` 是每月订阅积分，`longterm_credits` 对应客户端的“其他积分”。两档各自相对本机观察峰值的余额比例作为额度桶的 `remainingFraction` 返回，月度未消耗时保持 100% |
| 每日额度 | `/api/v1/adapter/user/wallets` | 单独显示余额 |
| 个人钱包到期/重置时间 | `/api/v1/adapter/user/wallets` | 读取 `active_wallets.wallets[]` 的 `balance` 与 `valid_to`，按各桶余额匹配活跃钱包并取最早 `valid_to`；先尝试单钱包精确匹配，再支持多钱包组合求和。分页截断（`total` 大于当前列表长度）、已过期或 `valid_to` 无效的钱包不参与推断 |
| 企业共享额度 | `/api/v1/adapter/user/account-context?include=quota` | 个人钱包均为零或钱包接口失败时，使用 `quota.remaining/total/used/exceeded` 生成共享额度桶；`exceeded=true` 时剩余比例归零 |
| 企业下次重置时间 | `/api/v1/adapter/biz/settings/enterprise/quota` | 读取 `next_used_reset_at`（兼容 `data` 包裹与 `nextUsedResetAt`），仅采用晚于当前时间的值；失败或缺失时回退 `plan.next_refresh_date` / `plan.next_due_date` / 下月 1 日。请求为 best-effort，超时 8 秒 |

个人免费版 `quota.total/used` 为 `null`，各档上限不可用。个人付费版使用钱包余额；企业版共享额度池与个人钱包不会重复累加。每日积分缺少匹配钱包时回退到北京时间次日 0 点；其他积分无法匹配时保持到期时间留空，不虚构日期。

## 6. 管理面板与管理接口

### 6.1 静态浏览器资源

- `/v0/resource/plugins/cpa-qwenwork/panel`：独立控制面板（侧栏菜单名 `QwenWork`），返回嵌入二进制的静态 HTML/CSS/JS，并设置 `no-store`、`nosniff`、`Referrer-Policy`、`CSP` 与 `Permissions-Policy`；
- `/v0/resource/plugins/cpa-qwenwork/icon.png`：128×128 圆角图标。

资源路由不经过管理鉴权，因此严格不调用 `host.auth.*`、不读取凭据、不请求千问办公上游，也不把任何动态账号数据写入 HTML。页面脚本自动从同源 CPA 管理端的 `cli-proxy-auth`、session/localStorage 或 URL 参数读取 Management Key，再通过鉴权管理 API 获取数据。

### 6.2 鉴权管理 API

账号、额度、模型与写入操作均由 CPA 管理密钥保护：

| 路由 | 行为 |
|---|---|
| `GET /v0/management/cpa-qwenwork/api/state` | 兼容旧版的摘要状态接口 |
| `GET /v0/management/plugins/cpa-qwenwork/dashboard` | 通过 `host.auth.list/get` 读取千问办公凭证，按账号并发查询额度与模型缓存。`renewal_only=1` 只读 CPA 凭证状态及近期续期错误，不触发上游请求或记录额度刷新日志 |
| `GET /v0/management/plugins/cpa-qwenwork/models` | 按账号返回动态模型目录；`refresh=1` 清缓存后重新发现 |
| `POST /v0/management/plugins/cpa-qwenwork/account/disabled` | 修改凭证 JSON 的 `disabled` 字段，经 `host.auth.save` 落盘 |
| `POST /v0/management/plugins/cpa-qwenwork/login/start` | 发起 OAuth 设备码登录 |
| `GET /v0/management/plugins/cpa-qwenwork/login/poll` | 轮询登录；成功后通过 `host.auth.save` 保存凭证 |
| `POST /v0/management/plugins/cpa-qwenwork/transfer/preview` | 校验并脱敏预览待导入凭证 |
| `POST /v0/management/plugins/cpa-qwenwork/transfer/export` | 导出所选账号的原始凭证 JSON（含令牌） |
| `POST /v0/management/plugins/cpa-qwenwork/transfer/import` | 导入所选账号，必要时合并已有凭证后保存 |
| `GET /v0/management/plugins/cpa-qwenwork/updates?refresh=1` | 查询正式发布版本；不带 refresh 时可使用缓存 |
| `GET /v0/management/plugins/cpa-qwenwork/usage` | 最近 30 天请求统计和余额快照 |
| `GET /v0/management/plugins/cpa-qwenwork/audit` | 脱敏操作日志 |
| `POST /v0/management/plugins/cpa-qwenwork/account/models` | 修改单账号规则，字段为 auth_index、model（原始 ID）、excluded（布尔值） |
| `POST /v0/management/plugins/cpa-qwenwork/account/refresh` | 手动刷新指定 auth_index 的 OAuth 授权 |
| `POST /v0/management/plugins/cpa-qwenwork/diagnostics` | 对指定 auth_index 运行只读诊断 |
| `PATCH /v0/management/plugins/cpa-qwenwork/config` | CPA 宿主接口，更新面板可编辑配置 |

### 6.3 宿主机写入与数据保真

- 插件通过 `host.auth.list`、`host.auth.get`、`host.auth.save` 与宿主认证目录交互；当前 ABI 没有 `host.auth.delete`，面板只提供启用/禁用。
- 只允许保存基名为 `qwenwork.json` 或 `qwenwork-*.json` 的凭证文件，拒绝路径分隔符、非法字符和非千问办公凭证。
- 导入预览只返回脱敏元数据。写入时补齐 `type/provider/oauth_provider/account_id/auth_kind`；覆盖已有文件时，以现有 JSON 为基底合并导入字段，未在导入内容中出现或为空的 `refresh_token`、`uid`、`origin`、`excluded_models` 等字段会保留。
- 启停账号、登录保存与批量导入通过互斥锁串行化，避免并发写同一凭证目录。

### 6.4 调度、统计与诊断

- 卡片与列表共用续期状态。倒计时以 `server_time` 校正时差，在账号页可见时按秒更新。到期或临时失败后，面板合并读取 `dashboard?renewal_only=1`（最多每 30 秒一次），只更新授权相关字段，不覆盖额度、模型和已选账号。

- 调度仅在配置 `account_scheduler: round_robin` 或 `credits` 时声明 `scheduler` 能力。`scheduler.pick` 不请求上游、不访问账号文件，只读取 CPA 候选和内存中的健康状态。非千问办公或混合提供商候选不接管；没有合格候选时返回拒绝原因，有冷却时返回最短等待秒数。失败降权限定同优先级，成功清除失败次数。冷却和最近 1 小时的额度状态不落盘。
- 执行器在非流式返回或流式终止时统一记账，流式连接前失败也计入。`quota.fetch` 和 `dashboard` 共用余额观察逻辑。按北京时间保留 30 天的账号和模型聚合计数与每日最后余额，余额下降仅用于估算，不能归因到某次请求。统计、审计在插件注册时加载，定时合并写入临时文件再原子替换。审计只存固定动作、时间、脱敏标识及结果，不存请求正文和响应载荷。
- 手动刷新仅适用于官方 OAuth 来源，重新授权通过设备流程绑定账号并核验 UID；读写凭证时保留未知字段。诊断不主动轮换令牌，只返回固定检测项、状态及耗时。版本检查仅向固定 GitHub 发布接口发起独立请求，不带管理密钥。

## 7. 失败与重试

| 场景 | 行为 |
|---|---|
| 换票或账户查询被拒绝 | 对于可续期的 OAuth 账号，401/403 时续期并重试；每次操作最多续期一次 |
| 对话的 MaaS 票过期 | 401/403 时只清除临时票并重取一次，不直接轮换 OAuth 令牌 |
| 提前续期遇到临时网络故障 | 访问令牌尚未到期时继续使用，过期后返回续期错误 |
| 429 | 转交 CPA 处理并传递 Retry-After；启用插件调度时在冷却结束前不再选择该账号 |
| 刷新令牌不可用 | `reauth_required`，需手动重新授权；本机账号在客户端登录 |
| 上游 5xx | 透传状态码与响应体前 600 字节 |

## 8. 目录

```
cmd/qwenwork-plugin/main.go   C ABI 导出（init/call/free/shutdown）
internal/cpa/plugin.go        注册与能力声明
internal/cpa/auth.go          OAuth 设备码、解析
internal/cpa/renewal.go       OAuth 续期调度、并发合并与凭证写回
internal/cpa/token.go         DPAPI 解密、换票、缓存
internal/cpa/model_discovery.go 动态模型发现、COSY 签名与模型缓存
internal/cpa/executor.go      chat-completions 执行与流式
internal/cpa/quota.go         额度查询
internal/cpa/panel.go         管理/资源路由注册与分发
internal/cpa/account_panel.go 账号、额度、模型、登录与导入导出管理接口
internal/cpa/account_tools.go 模型开关、刷新、重新授权与诊断
internal/cpa/scheduler.go     可选账号调度与冷却
internal/cpa/telemetry.go     统计、余额快照与审计存储
internal/cpa/updates.go       正式版查询与缓存
internal/cpa/host_auth.go     host.auth.* 回调封装、文件名校验与导入规范化
internal/cpa/assets/panel.html 嵌入的静态控制面板页面
assets/assets.go              嵌入插件图标（面板与插件元数据 Logo 共用）
internal/pluginabi            本插件使用的宿主 ABI 常量
internal/pluginapi            本插件使用的宿主 RPC 类型子集
```

