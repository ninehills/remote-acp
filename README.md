# remote-acp

把 **Codex Cloud** 和 **Antigravity Remote Agents** 接入 T3 Code、Zed 等 ACP v1 客户端。单个 Go 程序通过 stdio 通信，复用本机官方 CLI 的登录，支持流式回复、取消、历史回放和续聊。

## 安装

在 macOS 或 Linux 上准备 Go 1.26+ 和 Make。按需安装并登录 `codex`（0.175.0+）或 `agy`（1.6.3+），确保客户端能从 PATH 找到对应命令。

```sh
git clone https://github.com/ninehills/remote-acp.git
cd remote-acp
make build
./remote-acp codex --refresh   # 读取已发布的云环境
./remote-acp agy --refresh     # 读取远端项目
echo "$PWD/remote-acp"
```

只需刷新要使用的后端。最后一行输出客户端要填写的命令路径。

## T3 Code

打开 **设置 → 智能体提供方 → 添加提供方 → 手动设置 → 运行本地命令**。命令填上面的绝对路径，参数只填一行，不加引号。

| 提供方名称 | 参数 | 会话选项 | 查看或切换 |
| --- | --- | --- | --- |
| Codex Cloud | `codex` | Codex 云环境 | `/env` |
| Antigravity Remote | `agy` | AGY 远端项目 | `/project` |

新建会话，点击输入框下方的**模型按钮**，选择提供方和模型，在右侧选环境或项目。留空使用官方默认值。首条回复会显示所选目标。

- 在聊天中单独发送 `/env my-env`、`/project org/repo` 或 `/model 模型ID` 也可切换。名称会自动解析为 ID。命令不带参数可查看列表，加 `--refresh` 可刷新。
- 首次绑定云端会话后，切换环境、项目或 Codex 模型需新建会话。AGY 支持续聊时切换模型。
- 创建目标请先[创建并发布 Codex 环境](https://learn.chatgpt.com/docs/environments/cloud-environments#create-and-publish-an-environment)，或运行 `agy --remote-agent --new-project` [创建 AGY 项目](https://antigravity.google/docs/remote-agents/?tab=cli)，然后刷新对应列表。

从 T3 CLI 创建会话时，用提供方详情里的实例 ID 替换示例值。模型 ID 可用 `./remote-acp codex --list-models` 或 `./remote-acp agy --list-models` 查询。

```sh
t3 thread start --local --provider acpRegistry_codex_cloud --model MODEL_ID \
  --option 'env=my-env' . '查看仓库结构'
```

创建 Agent 时传 `target.model` 和 `target.options.env` 或 `target.options.project`。通过 `t3_thread_launch` 新建线程时，相同字段放在 `modelSelection` 下。

## 续聊与数据

- 固定目标可用 `remote-acp codex --env <环境ID>` 或 `remote-acp agy --project <项目名>`。追加 `--thread <ID>` 或 `--conversation <ID>` 可接入已有云端会话，只回放接入后的记录。
- 提示词、回复和工具事件以明文保存在系统用户配置目录的 `remote-acp/sessions.sqlite`。用 `--db` 或 `REMOTE_ACP_DB` 可更换路径。刷新列表和运行服务应使用同一数据库。
- Codex 提供推理摘要和工具事件。AGY 支持审批与选择题，完整变更用 `agy agentview --remote-agent` 查看。取消会停止本地进程，云端进度可在官方客户端查看。

## 验证

`make check` 运行格式检查、静态检查和进程集成测试，需安装 golangci-lint。用 `make race` 检查竞态。以下测试会向两个后端发送真实请求并消耗额度。

```sh
REMOTE_ACP_TEST_ENV_NAME=my-env REMOTE_ACP_TEST_PROJECT_NAME=org/repo make e2e-selection
```

[MIT License](LICENSE)
