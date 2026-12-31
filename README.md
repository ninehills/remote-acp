# remote-acp

通过 ACP v1 stdio 把 **Codex Cloud** 和 **Antigravity Remote Agents** 接入 T3 Code、Zed 等客户端。复用本机官方 CLI 登录，支持流式回复、取消、回放和续聊。

## 一键安装

```sh
curl -fsSL https://github.com/ninehills/remote-acp/releases/latest/download/install.sh | sh
```

支持 macOS 和 Linux（arm64、amd64）。脚本校验 SHA-256 后安装到 `~/.local/bin/remote-acp`。再次运行即可升级。

<details>
<summary>手动安装</summary>

在 [Releases](https://github.com/ninehills/remote-acp/releases/latest) 下载对应文件。以 Apple 芯片的 Mac 为例，在下载目录执行以下命令。

```sh
mkdir -p "$HOME/.local/bin"
install -m 755 remote-acp-darwin-arm64 "$HOME/.local/bin/remote-acp"
```

</details>

## 接入 T3 Code

先安装并登录对应的官方 CLI，确保 T3 Code 能从 PATH 找到它。按需执行一行，读取已发布的环境或远端项目。

```sh
~/.local/bin/remote-acp codex --refresh   # Codex CLI 0.175.0+
~/.local/bin/remote-acp agy --refresh     # AGY 1.6.3+
```

打开 **设置 → 智能体提供方 → 添加提供方 → 手动设置 → 运行本地命令**。命令填安装脚本输出的绝对路径，参数只填一行，不加引号。

| 提供方名称 | 参数 | 会话选项 | 查看或切换 |
| --- | --- | --- | --- |
| Codex Cloud | `codex` | Codex 云环境 | `/env` |
| Antigravity Remote | `agy` | AGY 远端项目 | `/project` |

新建会话，点击输入框下方的**模型按钮**，选择提供方和模型，右侧可选环境或项目。首条回复会显示所选目标。

- 也可单独发送 `/env my-env`、`/project org/repo` 或 `/model 模型ID`。名称自动解析为 ID。不带参数查看列表，加 `--refresh` 刷新。
- 云端会话绑定后，切换环境、项目或 Codex 模型需新建会话。AGY 支持续聊时切换模型。
- 新增目标时，[创建并发布 Codex 环境](https://learn.chatgpt.com/docs/environments/cloud-environments#create-and-publish-an-environment)，或运行 `agy --remote-agent --new-project` [创建 AGY 项目](https://antigravity.google/docs/remote-agents/?tab=cli)，然后刷新对应列表。

<details>
<summary>通过 T3 CLI 或 Agent 参数指定模型和目标</summary>

实例 ID 见提供方详情。模型 ID 可用 `remote-acp codex --list-models` 或 `remote-acp agy --list-models` 查询。

```sh
t3 thread start --local --provider acpRegistry_codex_cloud --model MODEL_ID \
  --option 'env=my-env' . '查看仓库结构'
```

创建 Agent 时传 `target.model` 和 `target.options.env` 或 `target.options.project`。通过 `t3_thread_launch` 新建线程时，相同字段放在 `modelSelection` 下。

</details>

## 会话与数据

- 固定目标可用 `remote-acp codex --env <环境ID>` 或 `remote-acp agy --project <项目名>`。追加 `--thread <ID>` 或 `--conversation <ID>` 可接入已有云端会话，只回放接入后的记录。
- 提示词、回复和工具事件以明文保存在用户配置目录的 `remote-acp/sessions.sqlite`。可用 `--db` 或 `REMOTE_ACP_DB` 指定路径，刷新和运行时需保持一致。
- Codex 提供推理摘要和工具事件。AGY 支持审批与选择题，完整变更用 `agy agentview --remote-agent` 查看。
- 取消会停止本地进程，云端进度可在官方客户端查看。适配器不启动客户端传入的本地 MCP 服务。

## 开发

用 Go 1.26+ 和 Make 构建。`make check` 需要 golangci-lint，`make race` 检查竞态。

```sh
git clone https://github.com/ninehills/remote-acp.git
cd remote-acp
make build
make check
# 以下命令会调用两个真实后端并消耗额度
REMOTE_ACP_TEST_ENV_NAME=my-env REMOTE_ACP_TEST_PROJECT_NAME=org/repo make e2e-selection
```

推送 `vX.Y.Z` 标签后，GitHub Actions 自动测试并发版。补发时打开 [Release 工作流](https://github.com/ninehills/remote-acp/actions/workflows/release.yml)，选择 **Run workflow** 并输入已有标签。

[MIT License](LICENSE)
