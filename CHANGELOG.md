# 更新日志

## v0.4.0 - 2026-12-29

- 新增「用量与积分」页，按今天、近 7 天或近 30 天查看请求、失败、429、Token 用量、模型分布和账号余额趋势。积分消耗按快照估算，不代表实际账单。
- 新增「模型与调度」页，支持设置模型前缀、默认模型别名和全局排除规则，也可按账号启用或排除单个模型。
- 默认继续由 CPA 调度。可选账号轮询或剩余积分优先，支持 429 冷却、连续失败降权和跳过已知额度耗尽的账号。
- 支持单账号刷新、低额度与到期筛选、到期明细，以及面板可见时每 15、30 或 60 分钟自动刷新（默认关闭）。
- 账号详情新增令牌有效期、手动刷新、同账号重新授权与健康诊断，可下载脱敏报告。诊断默认只读。
- 点击版本号可检查正式版更新并查看发布说明；新增「操作日志」页，保留最近 200 条脱敏操作记录。多实例部署请为每个实例单独设置 `CPA_QWENWORK_DATA_DIR`。

## v0.3.8 - 2026-12-29

- 控制面板顶部概览新增「剩余总积分」主卡片，显示总剩余积分、剩余百分比、进度条与总额度。
- 企业共享账号汇总共享额度；个人账号汇总月度订阅、其他积分与每日积分，并使用本地峰值基线计算总额度占比。
- 个人账号存在明确到期时间的其他积分时显示「近期到期」余额；同时补充对应的 Go 单元测试。

## v0.3.7 - 2026-12-29

- 修正列表视图为单一整体列表容器：所有账号行共享外层圆角边框，行间仅用细分隔线，不再每行显示独立卡片。
- 列表行内将账号状态标签移回账号信息区；额度区域精简为数值、百分比与进度条，移除标题、下次重置与共享池等次级信息。
- 个人钱包额度在列表视图压缩为「月度 / 其他 / 每日」单行摘要；右侧模型数量与操作按钮统一对齐。

## v0.3.6 - 2026-12-29

- 控制面板新增账号「卡片 / 列表」视图切换；列表视图紧凑展示账号状态、额度、模型数与操作按钮，并与卡片视图共用搜索、状态筛选、全选和导出状态。
- 视图偏好保存在浏览器本地存储，刷新或重新打开控制面板后保持上次选择。
- 列表视图在 980px 以下自动分行、在 700px 以下折叠为单列，个人钱包额度在列表模式下压缩为单行摘要。

## v0.3.5 - 2026-12-27

- 企业共享额度接入 `GET /api/v1/adapter/biz/settings/enterprise/quota` 的 `next_used_reset_at`，控制面板显示下次重置时间；接口失败或字段缺失时回退套餐日期或下月 1 日。
- 个人钱包读取 `active_wallets.wallets[]` 的 `balance` 与 `valid_to`，在控制面板显示月度订阅重置时间、其他积分和每日积分的到期时间。
- 单个钱包无法直接对应桶总额时，支持按多个活跃钱包余额组合匹配（如免费月度赠金与付费月度积分合计）；分页截断、过期或无效钱包不参与推断。
- 每日积分缺少匹配钱包时回退到北京时间次日 0 点；其他积分无法匹配时不虚构到期时间。

## v0.3.4 - 2026-12-27

- 精简 `internal/pluginabi` 与 `internal/pluginapi`：仅保留本插件实际使用的 ABI 方法常量与 RPC 类型，删除宿主完整协议副本中未引用的类型、常量及注释。
- 删除未使用的 `unsupportedLogin`、`HostCallbackID` 字段，以及旧版摘要接口中从未赋值的 `monthlyShare` / `longtermShare` 字段。
- 清理面板中未引用的 CSS 规则与变量、SVG 图标、JS 函数（`fmtDate`、`hasStoredOwnKey`）和常量，界面样式与交互保持不变。
- 插件图标改为通过 `assets/assets.go` 直接嵌入 `assets/icon.png`，删除 base64 副本 `internal/cpa/icon.go` 及未被引用的重复图片 `assets/icon-512.png`。
- 删除过时的 Windows C 调试程序 `tools/abitest.c` 并整理 `.gitignore`。

## v0.3.3 - 2026-12-27

- 将 CPA 侧栏的插件菜单项名称改为 `QwenWork`；插件名称、插件 ID、插件市场条目与 `Metadata.Name` 仍保持 `CPA QwenWork` / `cpa-qwenwork` 不变。
- 控制面板页面标题继续保持 `QwenWork 控制面板`，WorkBuddy 风格布局和账号卡片精简保持不变。
- 修复企业共享额度进度条填充层未显示的问题。

## v0.3.2 - 2026-12-27

- 恢复插件名称、CPA 侧栏菜单名称和文档中的 `CPA QwenWork`；插件 ID 保持 `cpa-qwenwork` 不变。
- 仅保留独立控制面板页面标题为 `QwenWork 控制面板`，WorkBuddy 风格布局与账号卡片精简保持不变。

## v0.3.1 - 2026-12-27

- 控制面板页面标题改为 `QwenWork`；该版本同时误改了插件名称，已在 v0.3.2 恢复。
- 控制面板界面按 WorkBuddy 风格重构：统一概览遥测条、紧凑工作台工具栏、状态圆点与卡片式账号列表。
- 移除概览卡片左侧装饰线，以及账号卡片中的 Account ID、UID、凭证文件、认证索引等技术字段，仅保留账号名称、类型、套餐、额度与模型状态。
- 保留 OAuth 登录、启停账号、个人钱包/企业共享额度、动态模型查看/刷新和凭证导入导出功能。

## v0.3.0 - 2026-12-25

- 新增独立账号控制面板 `/v0/resource/plugins/cpa-qwenwork/panel`（CPA 插件菜单名 `CPA QwenWork`），支持响应式布局与明暗主题。
- 新增 `host.auth.list/get/save` 回调封装；控制面板支持账号概览、个人钱包与企业共享额度、Token 过期状态、启停账号、OAuth 登录、动态模型查看/刷新以及凭证导入导出。
- 资源路由只返回静态 HTML/CSS/JS，不直接读取凭据或请求千问办公上游；所有动态数据通过需要 CPA 管理密钥的 `/v0/management/plugins/cpa-qwenwork/...` 接口获取。
- 页面自动从 CPA 管理端 `cli-proxy-auth`、session/localStorage 或 URL 参数读取 Management Key，并支持手动验证与浏览器缓存。
- 导入预览只显示脱敏字段；覆盖已有凭证时保留导入 JSON 未提供的禁用状态、排除模型、refresh token 等现有字段。
- 新增 `dashboard`、`models`、`account/disabled`、`login/start`、`login/poll`、`transfer/preview`、`transfer/export`、`transfer/import` 管理接口，并保留旧 `/v0/management/cpa-qwenwork/api/state`。
- 控制面板交互布局与管理密钥自动发现流程参考并适配自 `ygq-future/cpa-workbuddy`（MIT）。

## v0.2.0 - 2026-12-24

- 模型列表改为按账号动态发现，合并 `/algo/api/v2/model/list` 与 `/api/desktop/chat-modes`，并读取上游提供的显示名称、上下文长度、输出上限、视觉与推理能力。
- 动态目录按账号缓存 15 分钟；`chat-modes` 不可用时降级缓存 5 分钟；接口全部失败时回退 14 个内置模型。
- 执行器允许调用动态发现的模型，同时继续应用 `model_prefix` 和 `excluded_models` 过滤。

## v0.1.0 - 2026-12-24

首个独立发布版本。

- 以 `cpa-qwenwork` 作为 CLIProxyAPI 插件 ID，内部 provider ID 保持 `qwenwork`，兼容已有凭证和 `qwenwork/` 模型前缀。
- 支持千问办公 OAuth 设备码登录、本机客户端登录态导入和多账号管理。
- 支持 14 个原生模型、`chat-completions` SSE 流式、工具调用、图片输入和思考标签过滤。
- 支持个人钱包额度查询，并新增企业共享额度解析：当企业账号个人钱包为 `0` 时使用 `account-context.data.quota` 的 `total/used/remaining/exceeded`。
- 当 `/wallets` 请求失败但账户接口存在共享额度池时，仍能返回企业额度。
- 仅注册鉴权管理接口 `/v0/management/cpa-qwenwork/api/state` 和静态图标资源，不包含动态前端页面。
- Release 工作流覆盖 macOS、Linux、Windows 的 amd64/arm64 构建，并生成 `checksums.txt`。
- 保留上游 MIT 版权声明，详细来源见 `NOTICE.md`。