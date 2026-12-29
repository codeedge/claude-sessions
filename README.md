# claude-sessions

浏览、搜索、删除 Claude Code 本地会话的网页工具。单文件二进制，无运行时依赖。

启动后是一个本地网页，只做三件事：**看、搜、删**。

![会话列表](docs/screenshot-list.png)
![会话阅读视图](docs/screenshot-detail.png)
![skill 调用](docs/screenshot-command.png)
![悬停卡片](docs/screenshot-hover.png)
![收藏](docs/screenshot-fav.png)

> 以上截图使用**合成数据**（`demo-shop` / `demo-web` 等示例会话）生成，不含任何真实会话内容。
![回收站](docs/screenshot-trash.png)

```bash
go build -trimpath -ldflags "-s -w" -o claude-sessions .
./start.sh                     # 等价于 ./claude-sessions web，打开 http://127.0.0.1:9999
```

开机自启（systemd 可用的 WSL）：把 `ExecStart` 指向二进制即可

```ini
# /etc/systemd/system/claude-sessions.service
[Unit]
Description=claude-sessions web
After=network.target

[Service]
ExecStart=/path/to/claude-sessions/claude-sessions web --no-open
Restart=on-failure
WorkingDirectory=/path/to/claude-sessions

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload && systemctl enable --now claude-sessions
```

## 为什么不套 Node / SQLite

在几百 MB、上百个会话的真实数据上验证过，这两样都不需要：

| 观察项 | 量级 | 影响 |
|---|---|---|
| 会话文件 | 上百个 jsonl，十几个项目目录 | 规模小，内存索引足够 |
| 总体积 | 数百 MB，最大单文件上百 MB | 不能整文件读进内存，必须流式逐行 |
| 其中真正的对话正文 | 约 **5%~10%** | 其余是 hook 输出、`api-request-blob` 等噪音，**跳过不解析** |
| 全量建索引 | **秒级** | 启动扫一遍即可，不需要持久化数据库 |
| 单行最大值 | 1~2 MB | 用 `bufio.Scanner` + 8/64 MB 上限就够，不需要自写行读取器 |

所以：**Go 标准库 + 内存索引 + `go:embed` 前端**。`go build` 出一个 ~5 MB 的二进制，拷到任何机器直接跑，不用装 node、不用编译 SQLite 扩展、不用起 bundler。

前端是手写的单页（`assets/` 三个文件，无 npm 依赖），改完 `go build` 即可，`go:embed` 会打包进去。

## 用法

```bash
claude-sessions web                  # 启动网页界面（默认 127.0.0.1:9999）
claude-sessions web --port 0         # 随机端口
claude-sessions web --no-open        # 不自动开浏览器
claude-sessions web --host 0.0.0.0   # 允许从其他机器访问（无鉴权，谨慎）
claude-sessions list                 # 终端里列出所有会话
claude-sessions scan                 # 只扫描并打印统计
```

| 参数 | 默认值 | 说明 |
|---|---|---|
| `--home` | `~/.claude` | Claude Code 配置目录（也支持 `CLAUDE_CONFIG_DIR`） |
| `--state` | `~/.claude-sessions` | 本程序状态目录，回收站放在这里 |
| `--port` | `9999` | 端口被占用时自动向后找 20 个 |
| `--host` | `127.0.0.1` | 监听地址 |

## 功能

**列表**
- 标题优先用本程序的**重命名**，其次是 Claude Code 的 `/rename`（`custom-title`），再其次是自动生成的 `ai-title`，最后回退到第一条提问
- **分支会话折叠在父会话下面**：父会话标题旁有紫色「分支 N」按钮，点开是缩进的二级列表（默认收起，展开状态会记住）；
  分支会话用紫色底 + 左侧紫条区分，很好辨认
- **底部面板**：会话底部列出这条会话派生的**子代理**和**后台 shell**（Bash `run_in_background`），
  点一下在右侧抽屉里看内容，再点一下（或 Esc / ✕）关闭；
  点子代理标题可以切换到它的完整对话（标题栏出现「← 主会话」返回，输入区自动隐藏）
- **分支识别**（`/branch`、`/fork` 都算）：分支出来的会话标「分支」，详情页顶部有紫色横幅「这是一个分支会话，来自 <主会话>」，点主会话名直接跳过去；
  主会话的横幅则列出它有哪些分支，点一下跳过去。
- **Orca 机器人会话单独放**：cwd 在 `~/.orca/bots/<bot>` 下的会话（Orca 自己跑的多机器人）
  默认**不进日常列表**，也不计入统计和项目计数；顶栏「最近活动」左边的「Orca bots」按钮
  切过去才看得到，再点一下回来
  判定顺序：
  ① 记录里写明的 `forkedFrom.sessionId`（`/branch`、`/fork` 都会写，最准）
  ② 扫描某个会话时撞见了别的会话的首条消息 uuid —— 说明那个会话是从它分支出来的（压缩后继续的会话也适用）
  ③ 两个会话首条消息 uuid 完全相同，创建早的是源头（老版本没写 forkedFrom 时的兜底）
- **默认设置**（侧栏左下角）：默认模型 / 思考强度 / 权限模式，没设的项自动跟随 Claude CLI 的 `~/.claude/settings.json`；
  模型别名会解析成真实模型（比如 `sonnet` → `deepseek-v4.1-flash[1M]`），强度取 `CLAUDE_CODE_EFFORT_LEVEL`
- **发图片 / 文件**：输入区左边的 📎 选文件，也可以直接 Ctrl+V 粘贴截图、把文件拖进输入区
  - 图片当作原生 image block 发过去，模型能直接看到
  - 文本类文件（md/json/log/csv/代码…）内联进消息正文，200KB 以内
  - 其它（pdf/zip/xlsx…）存到 `~/.claude-sessions/uploads/<会话id>/`，把路径写进正文让模型自己去读
  - 单张图 5MB、总计 20MB 上限；发送成功后自动清空，发送失败会保留

- **换了新版会自动刷新**：服务端一重启（build 变了），页面如果闲着（没在跑回复、
  输入框是空的、没有弹窗）会自动 reload；否则只显示顶部提示条，不打断你

- **分支跟着走**：会话里显示的 git 分支取"最近一条记录"的值，中途 `git checkout`
  切过分支也会跟着变；详情页轮询到文件有新增时会顺手让索引增量重扫

- **运行状态**：状态行会显示绿色「● 运行中」——只要这个会话有进程在跑（网页起的或终端里的）
  就会出现；没有则不显示

- **右侧抽屉**：输入框下面一排标签切换它显示什么：`● main`、`旁注`、`子任务`、`子代理`、`shell`
  - `/btw` 的问答只在右边抽屉里显示，不再插进会话正文——主会话还在流式输出时也能安心看
  - 每次旁注都会记到 `~/.claude-sessions/tasks.jsonl`（`kind: "btw"`），刷新页面后
    底部仍会列出这个会话问过的旁注，点标签就能翻回之前的问答
  - 点标签从右边滑出（520px，会盖住一部分正文），再点同一标签、按 ✕ 或 Esc 收起
  - 子代理标签按**派发顺序**排（读每个 agent 文件里第一条记录的时间），标签前有序号，
    悬停能看到"第几个 · 派发时间 · 类型 · 消息条数"；标签名是派发时写的描述，
    不再是一排清一色的 `fork`
  - 子代理的第一条消息原本是「`<fork-boilerplate>` 一大段样板 + Your directive: 任务」，
    解析时会把样板折进「系统上下文」，正文直接显示任务本身
  - 旁注和子任务都会存到 `~/.claude-sessions/tasks.jsonl`，但旁注本身不写进会话

- **图片**：用户粘贴的截图有两存放方式，两种都能显示——
  内嵌 base64 的从会话文件里解出来；另外一些只记了文件路径
  （`[Image: source: /tmp/claude-0/.../images/1.png]`），这类按路径读磁盘上的文件，
  且只允许 `/tmp/claude-*` 和 `~/.claude/` 下的文件（防任意文件读取）。
  临时目录被系统清理过的话，会显示「图片文件已不在磁盘上」而不是裂图

- **会话内搜索**：详情页顶部搜索框，回车/上下键在命中的轮次间跳转
  - **只搜"问"和"答"**：用户输入 + 助手正文；思考过程、工具调用参数、工具输出、
    系统上下文都不参与（那些搜出来也没人看）
  - 命中落在折叠块里时（例如用户消息里的长文件），会自动展开并滚到第一处命中
  - 加载更多/尾部刷新导致重渲染后，高亮会重新打上

- **子代理自动出现**：终端里新起的子代理 / 后台 shell，页面轮询到会话变化时
  会刷新底部标签，不用手动刷新页面

- **跳转**：会话大纲点条目、搜索跳命中、↑↓ 按钮——距离远的直接落位，
  只有近距离才走平滑动画（浏览器平滑滚动是按距离给时长的，跨几百轮会拖一两秒）

- **按块删对话**：鼠标移到任意一轮（用户消息那块）右上角有个 ✕，点它能整轮删掉
  - 整轮 = 那条用户消息 + 它引发的所有助手回复、工具调用和结果；整轮删是为了不拆散
    `tool_use` / `tool_result` 这对记录，否则 CLI resume 会报错
  - 删完会把后面记录的 `parentUuid` 接到前一条保留下来的记录上，消息链不会断，`claude --resume` 照常能用
  - 点确认就删掉，不提供撤销入口；服务端只静默留一份备份
    （`~/.claude-sessions/backups/<会话id>-<时间>.jsonl`，最多保留 20 份），
    万一删错还能手动拷回去，界面上不显示
  - 会话正在跑的时候不允许删（会提示等它结束）

- **顶部状态行**：`路径 · 分支 · 上下文占用 · 会话时长`（时长按 分钟/小时/天 自动换单位），
  第二行是模型 / 强度 / 权限模式；想更细可以展开「终端状态行（OMC HUD）」
- **对话状态条**：输入区上方实时显示模型、强度、权限模式，以及本轮 in/out token、耗时、花费、上下文占比
- **在网页里继续对话**：详情页底部有输入框，回车发送；流式输出文字/思考/工具调用，可随时停止
  - 顶部可选模型、思考强度、权限模式；默认值在左下角「设置」里配
  - 权限模式默认跟随 CLI：`~/.claude/settings.json` 没写 `permissions.defaultMode` 时
    就是 **auto**（跟 CLI 一致）；以 root 运行时 Claude Code 不允许 `bypassPermissions`，
    这一项会被禁用
  - `/clear` 会开一条新会话；`/branch`（`/fork` 是同义词）把当前对话复制成一条新分支并切过去，
    下一条消息用 `--fork-session` 写进新会话，列表里它挂在原会话下面、标「分支」；
    `/compact`、`/model` 这类纯客户端命令在网页版不支持，会提示去终端执行
  - `/btw <问题>` 是旁注：带着当前上下文回答，**不写进会话**（不落盘、刷新就没了），
    而且上一轮还没跑完也能问，不打断它；答案显示成对话里一个橙色边框的临时块
  - `/subtask <任务>` 跟 CLI 一样**不会新建会话、也不出现在列表里**：它复制当前上下文起一个后台进程跑这个任务，
    加 `--no-session-persistence` 跑完不落盘，所以列表/`claude --resume` 里都不会多出一条；
    底部面板会出现一个「子任务」标签，跑完点开看它的输出（记录存在 `~/.claude-sessions/tasks.jsonl`，刷新后还在）
  - 输入框里的 `/命令` 会以橙色高亮；Tab 补全只填命令名，不带 `<任务>` 之类的占位
  - 输入 `/` 会弹出斜杠命令补全：技能（`~/.claude/skills`）、用户命令、插件命令 + 内置命令，
    显示名称和描述，↑↓ 选择、Tab/Enter 填入、Esc 关闭
  - 左侧目录栏：顶部「＋」打开目录选择器，每个目录右侧的「＋」直接在该目录新建
  - 目录选择器打开即展开：Linux/WSL 直接从 `/` 开始列目录，Windows 先列盘符（C:、D:…）
  - 可以点进点出浏览，顶部还有历史项目的快捷入口
  - 回答中浏览器标签页标题会转圈（⠋⠙⠹…），切到别的标签也能看到进度
  - 需要授权时弹窗列出要执行的命令，点「允许 / 拒绝」；由内置 MCP server 通过
    `--permission-prompt-tool` 接管（`claude-sessions mcp` 子命令）
  - 对话由真正的 `claude` 进程完成，会话文件照旧写在 `~/.claude/projects/`，所以列表、搜索、分支识别全都自动生效
- **备注**：和收藏完全独立——悬停卡的「备注」按钮单独编辑，取消收藏不会清掉备注
- **重命名**：标题右侧的铅笔图标（详情页和悬停卡都有），会往会话文件追加一条 `custom-title`，和 CLI 的 `/rename` 效果一致
- 按项目分组（左侧栏）、按最近活动/创建时间/消息数/大小/标题排序
- 排序旁的 `↓ / ↑` 按钮一键翻转顺序（比如让最老的会话排在最前），排序键和方向都会记住
- 标题优先取会话里 Claude 写好的 `ai-title`，没有才回退到第一条真实提问
- 一行统计：创建时间 · 最后活跃 · 消息数 · token · 文件大小 · 工具调用数 · **上下文占用百分比**
- 上下文占用取最后一条 assistant 消息的输入侧 token，窗口大小从 `cost-state` 里的模型名识别（带 `[1m]` 即 1M），超过 70% 标黄、90% 标红
- 进程还活着的会话标注「运行中」（读 `~/.claude/sessions/*.json` 的 pid，并用 `/proc/<pid>/cmdline` 防 pid 复用误判）

**搜索**
- 一个框同时搜标题、目录、分支、会话 ID 和**会话全部对话正文**
- 多关键词空格分隔，AND 语义；结果带命中次数和高亮片段
- 搜索基于建索引时缓存的纯文本（体积通常在几十 MB 量级），所以是毫秒级，不需要 FTS

**悬停预览**
- 鼠标在列表行上停留 0.36 秒弹出卡片：标题、路径、统计，以及**可用滚轮翻看的最近 60 条对话**（提问带时间，按轮次分隔）
- 卡片头部的标题和底部的按钮固定不动，只有中间对话区滚动；`overscroll-behavior: contain` 保证滚到底也不会带动背后的列表
- 底部按钮：**打开会话 / 复制 resume** / 备注 / 存档 / 删除 —— 大会话不想进详情页时，
  直接在卡片上复制 `cd <目录> && claude --resume <id>`
- **位置以光标为锚点**：出现在光标右下方（右边放不下就放左边），当前行和顶栏都不会被盖住，所以可以一路往下划、逐行切换预览
- 空间不够时按可用空间压缩高度，永不越过顶栏（否则会盖住搜索框）
- 收起时机：光标既不在会话行、也不在卡片上时，**480 ms 后消失**；判定用每 150 ms 一次的 `elementFromPoint` 轮询，不依赖 `pointerout` 事件配对，所以列表重渲染、卡片被重新定位都不会漏掉；移到顶栏、滚动列表、按 Esc、鼠标离开窗口时立即消失
- 移进卡片本身不会收起（否则删除按钮和滚轮都没法用）
- 换行预览需要**停留 0.6 秒**才切换，且切换前会再确认光标还停在原来那一行；光标进入卡片后立即取消待切换——从行滑向卡片按钮的路上会经过下一行，不这样做卡片会在你点删除前被换掉
- 卡片**永远不会覆盖当前行**：放在行的上方或下方（按空间大的一侧），所以行内轻微移动不会“误入”卡片
- 侧栏底部显示当前构建号；服务重新编译后，已打开的页面会在 8 秒内提示「服务已更新，刷新」
- 别处新建的会话（另一个终端、hook、甚至别的机器）会在 10 秒内以「N 个新会话 · 刷新」的按钮提示，点一下才刷新，不会在你看列表时突然重排
- **内存**：详情解析结果有缓存，但总量限制在 96MB（单条上限 48MB）；文件超过 24MB 的会话不缓存，
  解析完几秒后主动把闲置内存还给系统，避免"看一次大会话就常驻几十 MB"。进程另设 `GOMEMLIMIT=256MiB`
- **正在回复的会话会静默更新**：详情页每 2.5 秒问一次 `/revision`（只读文件大小和 mtime，几十微秒），
  变了才重新取「最后一轮 + 后续新增」并局部替换 DOM，滚动位置保持不变；页面在后台时暂停轮询。
  取尾部时用的是**最后一条已加载轮次的轮次号**，不是数组长度——大会话只载入了首尾各几轮，
  用长度会跑去取中间那一段，新内容永远进不来（823 轮、终端里写了第 824 轮的场景已验证）。
  服务端收到详情请求会先核一下文件大小/mtime，变了就同步增量重扫再解析，避免解析缓存按旧
  mtime 命中、白等一轮。单次刷新超过 1.2 秒才退避一档（2.5s → 5s），大会话（几百 MB 要重新解析，
  约 2.5 秒）也保持几秒一次的节奏；已展开的工具/思考块在重渲染后会还原展开状态。
- 只读文件头 192 KB + 尾部 1 MB，几百 MB 的会话预览也只要 **毫秒级 / 十几 KB**（全量解析要秒级）
- 删除后弹出「撤销」，不弹确认框打断操作；彻底删除仍需去回收站二次确认

**收藏**
- 点列表行内 `☆`、悬停卡、详情页的星标按钮 → 弹窗填备注（**可留空**），确认即收藏
- 已收藏的会话再点 `★` → 「编辑收藏」，可改备注或点「取消收藏」
- **删除保护**：已收藏的会话在取消收藏之前**完全无法删除**——悬停卡的删除按钮直接禁用，一对一删除会被拦下，批量删除会跳过并提示；接口层同样拒绝，没有强制参数可绕过
- 侧栏「★ 收藏」一键只看收藏，批量选中后可「★ 收藏 / ☆ 取消收藏」

**存档**
- 侧栏「▣ 存档」：把暂时不管的会话从日常列表里**收起来**，会话本身、文件、收藏备注都原样保留
- 入口：行内小箱子按钮、悬停卡「存档」、详情页箱子按钮、批量选中后的「▣ 存档 / 移出存档」
- 存档之后：**日常列表和搜索里看不到**（侧栏「全部会话」「★ 收藏」、项目计数、底部统计都不含它），
  只有切到「▣ 存档」才列出来；再点一次就移出存档
- 和收藏互不影响：可以「既收藏又存档」，存档不触发删除保护，也不会动磁盘上的任何文件
- 状态只记在 `~/.claude-sessions/marks.json` 的 `archived` 字段里（带 `archivedAt` 时间），
  Claude Code 完全看不到


**会话阅读**
- **线性阅读流**（像 CLI 那样从上往下读）：用户提问是一个带竖线的引用块，助手正文直接铺开，不套卡片、不按轮折叠
- 只有两样东西收成一行，点开才看细节：`思考过程 · N 字`、`▸ Read · Bash ×2`（工具调用按名称聚合并计数，失败标红）
- 工具入参 JSON、工具结果正文都在展开后的块里，失败的结果整体标红
- 图片（用户粘贴的截图，内嵌 base64）按需加载：滚到可见才请求，服务端按序号从会话文件现取，不塞进详情 JSON
- **大会话分页**：首屏 5 轮 + 末尾 5 轮，中间放「中间还有 N 轮」+ 两个按钮：
  `↑ 加载 50 轮` 补缺口**最下面**那批（贴着下面的内容往历史走）、`↓ 加载 50 轮` 补**最上面**那批
  （贴着上面的内容往后读）；开头和结尾的缺口只给得通的那个方向
- 补完会按锚点把参照物按回原位（往上补锚定下方、往下补锚定上方），画面不会串；
  大纲按轮次号排序，不会出现「刚补的几轮跑到大纲最后」
- 每张图左上角标 `#N`，和 CLI 里 `[Image #N]` 的编号一致，方便对着 AI 说的"图 3"找
- 点图**在当前页放大**（灯箱，左上角同样显示编号）；点灯箱里任意位置或按 Esc 关闭
- 顶部一个开关统一控制所有细节块：`⊞ 展开细节` / `⊟ 折叠细节`
- 右下角浮动「↑ 回到顶部 / ↓ 回到底部」，贴在大纲右侧，滚到头或尾时对应按钮自动置灰
- 复制 `cd <目录> && claude --resume <id>` 继续对话
- 导出 Markdown，或下载原始 jsonl
- 子代理（Task 工具派生的 `subagents/*.jsonl`）可切换查看
- 深链：`/#/session/<id>?turn=12`，可直接定位到某一轮

**最近会话**
- 顶栏「回收站」左边的「最近会话」：列出**最近 1 小时跑过**的会话，每条显示名字、分支/目录、多久前，以及一个「复制 resume」
- 主要是给 WSL 被 OOM 杀掉或者直接重启准备的：终端里的 `claude` 全没了，又不想一个个回忆是哪个会话，点开这里复制命令就能接上
- 记录同时写在 `~/.claude-sessions/recent.json`——服务自己也会跟着 WSL 一起重启，只放内存的话正好在最需要的时候没了
- 网页聊天起的轮次由进程起/停事件**精确记录**（这类进程只活几秒，光靠采样会漏）；终端里的会话靠 5 秒采样 pid 文件
- 进程还在的标绿点「运行中」；进程已经没了但没超过 1 小时的也留着，标成灰点，照样能复制 resume
- 刷新节奏：列表默认**一小时**整体重取一次；有新会话开/关（或条目过期）时服务端版本号会变，前端 5 秒轮询一次版本号，变了就立刻重取，不用手动刷新
- 点标题直接在网页里打开该会话

**回收站**
- 顶部三个标签：**手动删除 / t3 code 删除 / Orca 删除**，默认停在「手动删除」；
  「全选」和「清空这个标签」都只作用于当前标签
- 每条记录会记住是谁删的（`trash/<id>/meta.json` 里的 `source`：空 = 手动、`t3`、`orca`）；
  加这个功能之前的老记录没有 `source`，一律算手动
- 每行可勾选，支持全选/半选状态，批量「恢复所选」和「彻底删除」
- 「清空回收站」一键永久删除，确认框会给出总数量和总体积
- 单个会话仍保留行内的「恢复 / 彻底删除」按钮

**删除**
- 双保险：软删除 → `~/.claude-sessions/trash/<id>/`，随时可恢复；彻底删除才真正 `rm`
- 会话的伴生目录（`<id>/subagents/`）跟随整体移动，不会留孤儿文件
- **运行中的会话拒绝删除**（正在被 Claude Code 写入的文件移走会出问题）
- 支持多选批量删除、回收站批量恢复/清理

**t3 code 跟删（设置里的开关，默认关）**
- **开关位置**：设置 →「同步 t3 code 的删除」。默认**关闭**，打开后立即生效，关掉立即停止；
  本机找不到 t3 的库或 `sqlite3` 时这一项是置灰的
- **检查间隔可配**：设置里「跟删检查间隔（分钟）」，默认 30，范围 1~1440，两个跟删共用；
  改完保存会立刻按新间隔重跑一轮（不用重启服务）
- **想马上查一次**：**刷新一下页面**就行——每次加载页面会顺手跑一轮 t3 + Orca 的跟删
  （只跑设置里开着的）。实测两个都跑一遍 10~40ms，比页面本身还快；有删除会弹提示并刷新列表。
  没有单独放按钮
- t3 code 删线程只是**软删除**：它只在自己的 `~/.t3/userdata/statev2.sqlite` 里标
  `deleted`，`~/.claude/projects` 里的会话一个字节都不动，于是这边会剩一堆「已经没有线程的会话」
- 打开后本程序每 30 分钟只读看一眼它的删除日志（`sqlite3 -readonly`），把对应的会话**收进回收站**：
  ```sql
  -- 删了什么：线程 id（只增日志，有自增 sequence）
  select sequence, stream_id from orchestration_events
   where sequence > ? and event_type = 'thread.deleted'
  -- 线程 → Claude 会话 id
  select json_extract(payload_json,'$.nativeThreadRef.nativeId')
    from orchestration_v2_projection_provider_threads where thread_id = ?
  ```
- 按设置里的间隔轮询（默认 30 分钟），游标在 `~/.claude-sessions/t3watch.json`
- **打开开关 / 服务启动时都会先立刻补一轮**，不用等 30 分钟；只有从没跑过（游标为空）才以
  当前序号为基线、不回溯历史，之后关了再开都从游标继续——**关着那段时间 t3 删的会补上**
- 保护：**正在跑的不删**、**已收藏的不删**、一个会话被多个线程绑定时只要还有一个活着就不删；
  删是进回收站，随时能恢复
- 只依赖命令行 `sqlite3`（>= 3.33，用到 `-json`）；没装 t3 或没装 sqlite3 时开关置灰，
  不影响主程序
- 库不在默认位置用 `T3_STATE_DB=/path/statev2.sqlite`；`T3_SYNC=0` 可以整个禁用这个功能
- 日志：`journalctl -u claude-sessions | grep "t3 跟删"`
- 注意回收站不会自动过期，跟删多了记得偶尔清一下

**Orca 跟删（设置里的开关，默认关）**
- 跟 t3 那套逻辑一样，只是数据源不同：设置 →「同步 Orca 的删除」
- Orca 删聊天时会把记录从 `agent-session-records` 删掉，并在
  `~/.orca/agent-session-domain.db` 的 `agent_session_store_meta` 里留一条墓碑：
  ```
  key   = chat.deleted:<chatId>
  value = {"chatId":…,"sessionIds":[…],
           "conversations":[{"provider":"claude","providerSessionId":"<Claude 会话 id>"}]}
  ```
- 打开后按**设置里的间隔**（默认 30 分钟）只读扫一次墓碑，把 `provider` 是 claude 的
  那些会话号收进回收站；已处理过的 chatId 记在 `~/.claude-sessions/orca-state.json`
- 所以 Orca 里删完最多要等一个间隔这边才动；打开开关 / 服务启动时会先立刻跑一轮
- 同样的规矩：**打开时先立刻补一轮**；只有从没跑过才把现有墓碑全部标成已处理（不回溯历史），
  之后关了再开、或者服务重启，都会把期间删掉的补上
- 保护一样：正在跑的不删、已收藏的不删；删是进回收站

## 收藏数据存在哪

`~/.claude-sessions/marks.json`，以 sessionId 为键，独立于 Claude Code：

```json
{
  "version": 1,
  "marks": {
    "<sessionId>": { "starred": true, "note": "下次复用的模板", "updatedAt": "..." }
  }
}
```

为什么不是别的方案：

| 方案 | 问题 |
|---|---|
| 往会话 `.jsonl` 里追加记录 | 改 Claude Code 的数据文件；正在运行的会话同时写同一文件，有写坏风险 |
| 会话旁的 sidecar 文件 | 仍然往 `~/.claude/projects` 里塞东西，Claude Code 会扫这个目录 |
| **应用状态目录（当前做法）** | 与 Claude Code 完全隔离，它永远看不到；删掉这个文件也不影响任何会话 |
| 浏览器 localStorage | 换浏览器/清缓存就丢，服务端过滤拿不到 |

- 备注可留空，留空就只是收藏；`tags` 字段保留在文件里但界面已不使用
- 原子写入（临时文件 + rename），断电不会留下半个文件
- `claude --resume` 之后 sessionId 不变，标记继续有效
- 会话被彻底删除时，对应标记一并清理
- 「最近会话」的记录在 `~/.claude-sessions/recent.json`（只存 id / 时间 / 状态，标题实时从索引取），
  同样原子写入，1 小时自动淘汰
- 备份/迁移只需拷贝 `~/.claude-sessions/`

## 索引是怎么更新的

Claude Code 只是往 `.jsonl` 里追加，所以扫描是**增量**的：

| 阶段 | 做法 |
|---|---|
| 启动 | 全量扫一遍 |
| 之后每次重扫 | 只读每个文件**新增的字节**（记住上次的 `parsedOffset`），文件变短才回退到全量 |
| 子代理转录 | 按 `subagents/` 目录的 mtime 缓存，目录没变就不重读（上百个文件、几十 MB 的情况能省下数百毫秒） |
| 触发时机 | 读取接口带 2 秒 TTL：`GET /api/sessions`、`/api/stats`、`/api/projects` 都会顺带看一眼磁盘 |

效果：数百 MB 的会话库，**一次增量重扫 2 ms**（改之前是 850 ms）。所以「刷新页面」就能看到新会话，不需要点 ⟳。

## 数据来源

基本只读 Claude Code 的文件，唯一会写入的动作是**重命名**（见下）：



```
~/.claude/
├── projects/<项目目录>/<sessionId>.jsonl             会话正文（append-only）
│                      └── <sessionId>/subagents/*.jsonl   子代理会话
├── sessions/<pid>.json                               运行中的进程表
└── history.jsonl                                     输入历史（本工具未用）
```

`projects/*.jsonl` 每行一条 JSON 记录，建索引时只解析 `user` / `assistant` / `ai-title` / `custom-title` / `cost-state`，其余（`attachment`、`api-request-blob`、`file-history-delta`、`mode` 等）按字节跳过。

### 唯一的写入：重命名

重命名会在会话文件**末尾追加一行**，和 Claude Code 自己的 `/rename` 完全一致：

```json
{"type":"custom-title","customTitle":"新名字","sessionId":"..."}
```

- 只 append，不重写、不改已有行，文件仍是合法 JSONL
- 所以 `claude --resume` 的列表、终端标签都会跟着变
- 标题优先级：`custom-title`（CLI 或本工具写的）> `ai-title`（自动生成）> 第一条提问

## HTTP API

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/stats` | 总览：会话数、项目数、体积、扫描耗时 |
| GET | `/api/projects` | 项目列表及计数 |
| GET | `/api/sessions?q=&project=&sort=&star=1&tag=xxx&limit=&offset=` | 列表 + 搜索 + 标记过滤 |
| GET | `/api/sessions/{id}?from=&count=&agent=` | 会话详情（分页返回轮次） |
| GET | `/api/sessions/{id}/search?q=` | 会话内搜索 |
| GET | `/api/sessions/{id}/export?agent=` | 导出 Markdown |
| GET | `/api/sessions/{id}/raw?agent=` | 下载原始 jsonl |
| POST | `/api/rescan` | 重新扫描磁盘 |
| GET | `/api/marks` | 全部收藏 |
| POST | `/api/marks` | 设置收藏：`{"ids":[...],"starred":true}` 或 `{"updates":[{"id":"...","starred":true,"note":"x"}]}` |
| POST | `/api/open` | 在系统终端里打开会话，body `{"id":"..."}`；命令由服务端拼装 |
| POST | `/api/delete` | 软删除，body `{"ids":["..."]}`；已收藏的会话会被拒绝（响应里的 `blocked` 列表），需先取消收藏 |
| GET | `/api/recent` | 最近 1 小时运行过的会话（含已断开），带拼好的 resume 命令 |
| GET | `/api/recent/revision` | 只回版本号；开/关会话或条目过期时自增，前端靠它决定要不要重取 |
| GET | `/api/trash` | 回收站列表 |
| POST | `/api/trash/restore` | 恢复，body `{"ids":[...]}` |
| POST | `/api/trash/purge` | 彻底删除，body `{"ids":[...]}` |

## 代码结构

```
main.go      命令行入口、启动扫描、拉起 HTTP 服务、打开浏览器
session.go   数据结构（会话/轮次/消息/内容块）
scan.go      jsonl 流式解析：元信息提取、搜索文本、轮次构建、工具调用归纳
index.go     内存索引：列表、多关键词搜索、软删除/回收站/恢复、子代理发现
server.go    HTTP 路由、Markdown 导出、静态资源（go:embed）
proc.go      进程存活检测
recent.go    「最近会话」记录：跟着进程状态更新、按 1 小时淘汰、落盘到 recent.json
t3watch.go   t3 code 跟删：只读它的 sqlite 删除日志，把对应会话收进回收站
orca.go      Orca 跟删：扫它 agent_session_store_meta 里的 chat.deleted 墓碑
follow.go    「跟删」共用：只读查 sqlite + 收进回收站（跑着/收藏的跳过）
assets/      前端（index.html / app.js / style.css，无构建步骤）
```

## 已知限制

- 索引全在内存，进程退出即丢弃，下次启动重新扫一遍（首次约 3 秒，主要花在子代理转录上）。
- 搜索片段取自 ASCII-lowercase 后的文本，纯英文片段显示为小写；中文不受影响。
- 超长内容按 48 KB/块截断后返回，避免打开超大会话时把浏览器打爆；原始文件请用「下载 jsonl」。
- 只识别 Claude Code 自己的 jsonl 格式，版本漂移导致新记录类型时会静默忽略（不会报错）。
- 无鉴权，默认只监听 127.0.0.1。

## 跨平台：在终端里打开会话

详情页「复制 resume」左边的图标按钮，会在系统终端里执行
`claude --resume <session-id>`，工作目录是会话当初的 cwd。三个平台分别处理：

| 平台 | 启动方式 |
|---|---|
| **Windows** | `wt.exe -d <cwd> cmd /k claude --resume <id>`；没有 Windows Terminal 时退回 `cmd /c start` 新窗口 |
| **macOS** | `osascript` 让 Terminal.app 执行 `cd <cwd> && claude --resume <id>` |
| **Linux** | 依次尝试 `$TERMINAL`、gnome-terminal、konsole、xfce4-terminal、alacritty、kitty、wezterm、foot、x-terminal-emulator、xterm |
| **WSL** | 优先 `wt.exe wsl.exe -d <发行版> -- bash -lc "cd <cwd> && claude --resume <id>"`，在 Windows Terminal 里开新标签页 |

实现要点：

- 平台代码用构建标签分开（`terminal_linux.go` / `terminal_darwin.go` / `terminal_windows.go`），
  `terminal.go` 只放公共逻辑，`GOOS=darwin/windows/linux go build` 都能通过
- **必须用 claude 的绝对路径**：WSL 里拉起的 shell 会继承 Windows 的 PATH，
  裸写 `claude` 会命中 Windows 版 `claude.exe`，它读 Windows 的 `~/.claude`，
  报「No conversation found」
- 服务里没有 `WSL_DISTRO_NAME`，用 `wslpath -w /` 的 UNC 路径反推发行版名
- systemd 服务的 PATH 不含 `/mnt/c/...`，找 `wt.exe` 时会额外扫
  `/mnt/c/Users/*/AppData/Local/Microsoft/WindowsApps/`
- 命令只接受会话 id（`^[0-9a-zA-Z-]{8,64}$`），命令由服务端拼装，不接受前端传入的任意命令
