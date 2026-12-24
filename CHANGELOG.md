# 更新日志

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