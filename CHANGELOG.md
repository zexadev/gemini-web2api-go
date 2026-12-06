# 更新日志

本项目遵循 [语义化版本](https://semver.org/lang/zh-CN/)。

## 4.34.1

### 修复

- **回复里漏出 `[cite: N]` / `[cite_start]` / `[cite_end]` 标记（#125，感谢 @ai-obsessed）**：读附件、读图的回答里上游会插
  网页端的引用标记，以前原样转给客户端。现在代码块外的这类标记都删掉，流式输出也不会因此丢字或错位。
- **`<Steps>` 步骤卡片显示成裸标签（#126，感谢 @ai-obsessed）**：上游的步骤卡片有时写成 `<Steps>`，现在跟 `<Sequence>`
  一样渲染成带序号的步骤。
- **登录号多轮续接没带回复 id（#127，感谢 @ai-obsessed）**：开着 `multi_turn` 时，续接请求里本该带上一轮的回复 id（`rc_…`），
  以前一直取不到、发的是空值。现在能正确取到，登录号实测两轮续接正常。

## 4.34.0

### 新增

- **原生文件附件（#116，感谢 @weypro）**：Chat Completions 的 `file`、Responses 的 `input_file`、Gemini 格式的 `inlineData`
  都能传文档（PDF、Word、Excel、PowerPoint）、文本 / 代码、压缩包和音频，原样上传给 Gemini，不在本地提取或转码。
  需要登录账号。每个请求最多 10 个附件、解码后合计 50 MiB；请求体超过 80 MiB 回 413。
- **`strict_model` 降级时按账号额度冷却**：被降级后会查一次账号用量（网页 /usage 用的接口），额度确实用完的冷却到
  额度重置时间 + 1 分钟，不再一律冷却 `strict_model_cooldown_min`。额度没用完或查不到时仍按固定时长。思路来自 #100，
  感谢 @Shakya47。

### 修复

- **付费号的 4 Hydrogen 偶发挂起（思路来自 #118，感谢 @nerimoe）**：付费号上 Hydrogen 和 Auto 的普通档请求时不时挂到超时。
  现在付费号（按账号档位判断）请求这两种时补发 4.33.1 给 Neon 加的那个参数，同号交替实测改后 20/20、5-12 秒返回。
  思考档、免费号、匿名不补：思考档不补也不挂、补了会丢 High；免费号本来就正常。
- **开着 `temporary_chat` 时视频、音乐生成成功却取不回（#102）**：临时对话的会话查不到历史，而视频和音乐的文件只能从
  历史里取，于是一直报「hNvQHb 里没等到可下载的产物链接」。现在这两种请求不走临时对话，取回文件后自动删掉会话，
  仍然不留会话。同号交替实测：音乐走临时对话 0/3、不走 3/3。
- **生图被上游拒绝时返回 502（#107）**：Gemini 拒绝生图时回的是一句话（如「I can't generate …」），没有图，以前被当成
  下载失败返回 502、原话丢掉，还先空等 12 秒。现在原样返回这句话（200）；真的出了图却取不回时仍然 502。
- **流式输出偶尔只拿到开头一小段（#111，感谢 @MichaelZiYan）**：上游写到 URL 时会先把半截包成链接、下一帧再改写，
  之后的增量全被丢弃，客户端照常收到 stop。现在帧尾未写完的 URL 先扣住，写完再发。
- **工具调用 JSON 写坏时整轮 502（#121，感谢 @evangelineak、@aron-intframe）**：长上下文转附件后插进来的 `[cite: …]`
  标记、参数里的裸换行、`\'` `\$` 这类非法转义，都会让调用解析失败。现在严格解析失败后修一遍再解析，本来合法的
  JSON 不受影响；还是解析不了时，报错里写明围栏长度和 JSON 出错位置，面板单独归为 `bad_tool_output`。
- **工具调用参数里嵌了代码块时被截断（思路来自 #97，感谢 @georgelichen）**：参数里带 ```` ```mermaid ```` 之类的代码块、
  JSON 又写坏时，会截在内层代码块上，后半截漏成正文。现在按第一个能解析的位置切；没闭合的调用不再原样留在正文里。
- **Chrome 扩展漏同步非 Secure 的 `SID` / `HSID` / `APISID`（#120，感谢 @Koredake）**。

### 改进

- **XSRF token 提前在后台刷新（思路来自 #112，感谢 @MichaelZiYan）**：缓存满 15 分钟后，请求照常用旧 token，同时后台
  换新，不再到期时让一个请求多等 0.6-1.2 秒。
- **工具定义按紧凑 JSON 写进提示词（来自 #109，感谢 @q514168795）**：工具多时提示词更短，更不容易超过
  `max_prompt_bytes` 被转成附件。

## 4.33.1

### 修复

- **付费号请求 4 Neon 经常挂起**：付费号上网页会带一个按问题现算的校验 token，我们发不了，Neon 请求大多挂到超时。
  现在登录态请求 Neon 时多发一个请求参数（跟 4 Carbon 已经在用的同一个）绕过去。同号同时段交替实测：改后 8/8 成功、
  每次 11 秒内返回；改前 8 次里挂了 3 次。**代价：`gemini-4-neon-thinking` 目前只能拿到普通档、没有 High**，跟
  `gemini-4-argon-thinking` 一样。
- **开了 `multi_turn` 时 4 Carbon / 4 Neon 照样挂**：多轮续接的请求漏了上面那组参数，现在跟单轮一致。
- **4 Carbon / 4 Neon 开着临时对话也会在账号里留会话**：上面那个参数会让临时对话失效。现在这种情况下自动删掉这条会话，
  只要开了 `temporary_chat` 或 `auto_delete_conversation` 其中一个就会删。
- **匿名请求拿到的模型跟名字对不上**：匿名时同一个模型编号拿到的模型跟登录态不同，`gemini-3.6-flash` 匿名实际拿到
  3.5 Flash-Lite、`gemini-3.5-flash-lite` 匿名反而拿到 4 Hydrogen。现在匿名请求改发匿名下对应的编号：`gemini-3.6-flash`
  走网页的 Auto（按问题在 4 Hydrogen 和 3.5 Flash-Lite 之间挑），`gemini-3.5-flash-lite` 固定 3.5 Flash-Lite。
  `gemini-4-hydrogen` 仍然要登录。匿名多轮续接同样生效。

## 4.33.0

### 新增

- **浏览器扩展自动同步 cookie**（`extension/`，Firefox / Chrome / Edge）。每隔几分钟把浏览器里当前的 gemini.google.com
  cookie 推到服务端，`__Secure-1PSIDTS` 等关键项一变化 30 秒内再推一次；同一浏览器登了多个号时按账号序号分别同步。
  安装见 `extension/README.md`。
- **`POST /admin/api/cookies/sync`（#99，感谢 @wizd）**：按 `SAPISID + __Secure-1PSID` 加账号序号找到账号更新，找不到就新建；
  更新时清失败计数，被自动停用的号重新启用。
- **导入 Cookie 改成粘贴框（#99）**：认 Cookie-Editor / EditThisCookie 导出的 JSON 数组、Playwright `storageState`
  （按 domain 只留发往 gemini.google.com 的项）、`k=v` 整串和「复制为 cURL」整条命令（含 Windows 的 cmd 版），实时预览识别结果。
- **面板「系统日志」页（#95，感谢 @Shakya47）**：内存环形缓冲里的最近日志，可按级别筛选、复制；接口 `GET /admin/api/logs`。

### 修复

- **多轮续接取 XSRF 失败时不换号（#106）**：失效账号每次都被选中、请求间歇性 502，失败也不记到账号上。现在记一次鉴权失败
  （连续 3 次自动停用）并换下一个号。
- **保活返回 401/403 时不计入账号健康（#106）**：现在保活被拒时检测一次登录态，确实失效的计入失败，面板上不再一直显示正常。
- **文本模型被上游切去生图时判成降级（#105）**：`strict_model` 把 Nano Banana 出图当成降级重试，产生重复图片、最后返回 429。
  现在回报生图 / 音乐后端时不算降级，图片照常附在回复里返回。
- **端口被占时仍打印 Listening（#101）**：现在先绑定端口再打印，`Listening` 行可以当作就绪信号；端口显示实际绑定的端口。
- **系统日志级别把字节数、账号编号当成状态码**（如「1500 字节」「账号 #401」被标成 ERROR），`tail` 超过容量时退回 100。

### 文档

- 故障排查补了一条：开着代理软件 TUN 模式时 Go 自带的 DNS 解析会绕开代理，设 `GODEBUG=netdns=cgo` 改走系统解析（#96）。

## 4.32.0

### 新增

- **账号严格绑定出口（`strict_proxy_binding`，#80 #82）**，默认关。每个号第一次用到哪个代理就绑定哪个；原来绑定的代理
  满了（并发 / RPM / RPH）或在熔断冷却时，会换到别的出口并改绑，同一个号就在几个 IP 之间来回跳。打开后改成换号、不换出口，
  号都出不去就返回 429。代理被删除或手动禁用时仍会重新绑定。多轮续接、检测、视频配额都遵守同一规则。
- **面板可手动指定账号绑定的出口（#80）**。Cookie 池「编辑」里多了「绑定出口」下拉框（配了代理池时显示），可以选「自动」清掉绑定。
- **`multi_turn` 下 Responses 的工具调用也能续接（#93，感谢 @georgelichen）**。按最长的已知历史前缀续接，发送前缀之后的
  全部新增消息（例如工具结果加两条用户消息），不再只发最后一条。续接状态按模型、工具配置和调用方（API key、
  `prompt_cache_key`、`user`）隔离。

### 修复

- **`/v1/responses` 里单独出现的 `function_call` 条目被当成空的用户消息（#93）**。Codex 这类客户端按条目回放工具调用时，
  模型看到的是一条空消息；工具结果也没带上工具名。现在还原成带调用 ID 和参数的 assistant 工具调用。
- **不走代理直连时，请求头里 User-Agent 是 `Go-http-client/2.0`（#87，感谢 @Murat-1001）**，跟 Chrome 的 TLS 握手对不上。
  现在直连和代理两条路发的浏览器请求头一致。同时：
  - `Sec-Fetch-Site` 按目标地址判断（gemini 本站 `same-origin`，其它 google.com 子域 `same-site`，图片下载、上传、外部图片
    `cross-site`），原来一律 `same-origin`。
  - UA 和 `Sec-CH-UA` 的 Chrome 版本跟 TLS 指纹实际用的版本走：`impersonate` 设 `chrome_133` 就报 133，不支持的名字
    （如 `chrome_157`）握手落到 146，请求头也报 146。原来一律写 146。
  - 匿名多轮拿会话时请求 `/app` 改用打开网页的请求头，跟取 XSRF 那次一致。
- **视频任务接口的数据竞争**。创建、续写、查询视频任务时序列化任务没加锁，后台同时在改它的状态；`go test -race` 能复现，已修。

## 4.31.1

2026-11-20 前后起，**gemini.google.com 要求 cookie 里带 `OSID`**，缺了打开 Gemini 就被 302 到 Google 登录页
（`accounts.google.com/ServiceLogin?...&osid=1`），所有登录号同时失效、换号换代理都一样（#90）。实测同一份
Firefox 导出的 cookie：带 `OSID` 回 200 且有登录态，只去掉 `OSID` 就 302；`__Secure-OSID` 不是必需。

**升级后请检查 Cookie 池**：标了「缺 OSID」的账号要在已登录的 gemini.google.com 页面重新导出（F12 → 网络 →
任一发往 gemini.google.com 的请求 → 复制为 cURL，取 `Cookie:` 那一整行）。在 google.com 页面导出、或者只抄
面板逐项模式那七项，都会漏掉 `OSID`。

### 修复

- **面板逐项模式加上 `OSID`**；列表里缺它的账号标「缺 OSID」，关键项从 9 项变成 10 项。
- **导入缺 `OSID` 的 cookie 会先弹窗提醒**（可以「仍然导入」，不硬拦），日志里也记一条。
- **「检测」和请求报错直接点名缺 `OSID`**：跳登录页且 cookie 里没有 `OSID` 时，不再只说「被重定向到登录页」。
- 两份 README 的 cookie 导出说明改成推荐整串复制、必需项加 `OSID`，故障排查加一行。

## 4.31.0

上游把 3.1 Pro 的位置换成了新模型 **4 Neon**（网页上描述是「Deeper analysis」）。2026-11-19 付费号的模型选择器是
Auto（3.5 Flash-Lite）/ 4 Hydrogen / 4 Neon / 4 Carbon。

### 新增

- **`gemini-4-neon` / `gemini-4-neon-thinking`（#84）**。要付费 / Ultra 号的 cookie。实测普通档回报 `4 Neon`，思考版回报
  `4 Neon High` 并带 `reasoning_content`。Neon 不是 Argon 的继任者：Argon 改名成了 Carbon，`gemini-4-argon` 仍落到 4 Carbon。
- **`request_timeout_sec` 上限从 600 提到 1200 秒（#83）**。总超时不会被持续输出重置，Carbon 长思考 + 长输出能跑过 600 秒。
  卡住不出字的请求由 4.30.0 的 `stream_idle_timeout_sec` 掐断，放宽上限不会让它们白等。

### 修复

- **`gemini-3.1-pro` / `-thinking` 恢复可用，现在是 `gemini-4-neon` 的旧名称**。4.29.0 把它们当成已下线、直接返回 400，
  当时付费号请求 3.1 Pro 被换成 3.5 Flash-Lite、清单里也还没有 Neon；现在同一个位置上是 4 Neon，继续拦等于把 Neon 拦在门外。
  开着 `strict_model` 时 `3.1 Pro` 和 `4 Neon` 两个回报名互认。
- 文档更正：免费号请求 `gemini-4-carbon` 现在拿到的是 4 Hydrogen，不再是 3.5 Flash-Lite。

## 4.30.0

### 新增

- **流式空闲超时 `stream_idle_timeout_sec`（#81）**。上游开流后连续这么多秒一个 chunk 都不来，就掐断当瞬时错误重试。
  「上游超时」（`request_timeout_sec`）是整条请求的总时限，管不到「首字节两秒就到、之后两三分钟一个字不来」这种挂法——
  报告里实测这样挂了 254 秒、输出 0。新开关专补这个缺口：卡住的请求几十秒就换一次，而不是干等到总超时。掐断后无条件重试
  （跟空响应重发一个路子，不受「超时后重试」开关影响），所以它触发时首字节其实已经来过、出口是通的，不计进代理健康度。
  只老协议（StreamGenerate）生效——新协议 processSession 的下行长轮询本就约 60 秒空闲一次，装了会误杀。0=关（默认），建议 60。
  这是 #72（4.28.1 修的「零输出返 200」）在流式下的残留：非流式早已报错，流式一旦开了流（保活或首帧）状态码就锁 200，
  这版靠「早掐早重试」在还没吐内容时换一次拿到真结果。

## 4.29.0

2026-11 上游 Gemini 网页端换了一轮模型，这版跟着改。实测：付费号的模型选择器里只剩 3.5 Flash-Lite / 4 Hydrogen /
4 Carbon；登录号（免费号也是）请求 Flash 路由回报的是 4 Hydrogen；匿名请求 Flash 路由回报的是 3.5 Flash-Lite。

### 新增

- **`gemini-4-hydrogen` / `gemini-4-hydrogen-thinking`（#74、#77，PR #76，@georgelichen）**。跟原来的 3.8 Flash
  是同一条路由，上游原地改了名。**免费号也能用**，只是免费号的思考版没有 High 档。
- **`gemini-4-carbon`**：上游把 4 Argon 改名成了 4 Carbon，`gemini-4-argon` 及其思考版照样能用，是同一条路由。

### 修复

- **4 Carbon / 4 Argon 请求卡到超时（PR #71，@plxzy）**。请求里补了浏览器会发的几个参数，起作用的是其中一个，
  Ultra 号上实测带它 15/15 成功、不带只有 9/27。**代价**：这个参数会关掉思考档，`gemini-4-argon-thinking` 现在回答的是
  普通档。先保证不卡，两者兼得的办法还在找。
- **开着 `strict_model` 时，Argon 和 3.6 Flash 的每个请求都被判成降级**。上游改名后它们回报的是 `4 Carbon` / `4 Hydrogen`，
  现在改名前后的名字互认。匿名请求 `gemini-3.6-flash` 拿到的是 3.5 Flash-Lite，开着 `strict_model` 时仍判降级。

### 变更

- **`gemini-3.1-pro` / `gemini-3.1-pro-thinking` 下线**。上游已经不提供 3.1 Pro：免费号请求会卡到超时，付费号会被换成
  3.5 Flash-Lite。现在不再发给上游，直接返回 400 说明原因和替代（`gemini-4-hydrogen` / `gemini-4-carbon`），也不出现在
  模型列表里。默认模型设成了 3.1 Pro 的，启动时自动改成 `gemini-3.6-flash` 并打一行日志，面板里存的其余设置不受影响。
- **`gemini-3.6-flash` 实际拿到的模型变了**：匿名是 3.5 Flash-Lite，挂 cookie 是 4 Hydrogen。名字没改，免得老配置失效。
- 两份 README 的模型表按实测重写。

## 4.28.1

### 修复

- **回复只有一个解析不了的 tool_call 块时返回 200 + `content: null`（#72）**。模型把工具调用的 JSON 写坏、或者没写工具名时，
  去掉这个块后正文为空、也没有工具调用，之前照样回 200，客户端看不出请求失败了。现在直接返回错误，
  跟多轮续接（`multi_turn`）原来的处理一致。
- **日志里出现「SIDCC 保活失败: RotateCookies 返回 HTTP 429」（#73）**。这是 Google 对 SIDCC 那条保活限流，
  同一轮里 `__Secure-1PSIDTS` 照常换发，号没有问题。现在遇到 429 按响应里给的时间（#73 里是 600 秒）暂停这个号的 SIDCC 保活，
  日志改成一条「被限流，N 秒内不再请求」，不再每轮报失败。
- **新协议（`web_channel`）连接失败时，错误信息里带着完整请求 URL**。握手 URL 里有 `SAPISIDHASH` 授权头和 API key，
  会进日志、请求记录和返回给客户端的错误。现在错误里只保留路径，查询串换成 `<redacted>`。

## 4.28.0

### 新增

- **「超时后重试」开关（`retry_on_timeout`，#70）**。上游等满「上游超时」还没回完时，原来会按重试次数再发，
  一个请求最坏要等「超时 × 重试次数」，超长输入或 Argon 下能拖十几分钟。关掉后超时直接报错，其他失败照常重试。
  默认开，跟之前行为一致。
- **流式保活（`stream_keepalive_sec`，#70）**。流式请求在等上游出字时，连续这么多秒没写东西就发一次保活，
  防止前面的 nginx / Cloudflare / newapi 等中间层因连接空闲回 504。默认 0（关），建议 15。代价：开流后再失败只能
  在流里报错，拿不到 502/429 状态码；秒级就失败的请求不受影响。非流式请求无效。

### 修复

- **新版 `google-genai` SDK 调用 404**。3.x 配自定义 `base_url` 时默认请求 `/v1/models/{model}:generateContent`
  而不是 `/v1beta`，现在两种路径都支持，README 里的示例不用改。

## 4.27.1

### 修复

- **回答偶尔是一句固定的出错话术（#68）**。上游有时回 HTTP 200，正文却是「I seem to be encountering an error…」
  「Sorry, something went wrong…」「我只是一个语言模型…」这类固定句子，之前被当正常回答返回。这是上游偶发失败，
  跟账号、模型、新老协议都无关；现在能识别出来并自动重试，流式在吐字之前就拦下。多轮续接（`multi_turn`）也一样。
- **工具调用的参数变成 `null`（#69）**。模型没写 `arguments`、把参数写在 `parameters` / `input` 里或平铺在外层、
  或者把参数写成一段 JSON 字符串时，之前会发出 `"arguments": "null"`（客户端报「must be a JSON object」中断），
  或者整个调用被丢掉、只剩正文。现在参数一律整理成 JSON 对象，取不到就给 `{}`；没写工具名的调用不再发出。
  `/v1beta` 原生接口的 `functionCall.args` 随之修好。
- **回答里夹着 `<ElicitationsGroup>`、`<Sequence>`、`<Carousel>` 等标签**。上游近期开始在正文里直接写网页端的
  卡片组件，匿名和登录态都有。现在转成 Markdown：步骤卡片变成带序号的小标题，视频轮播变成视频链接列表，
  清单变成任务列表，追问建议变成列表。流式同样处理，代码块里的标签不动。
- **生图回复里多一行打不开的 `http://googleusercontent.com/image_generation_content/0_N`**。这是网页上放图片的占位，
  现在去掉了，图片照旧附在末尾。

## 4.27.0

### 新增

- **多账号登录的「账号序号」（#59）**。同一个浏览器里登了多个 Google 号时，导出的那串 cookie 能当其中任何一个号用，
  选哪个号由请求地址决定；之前一律落在默认号上，订阅在别的号上时付费模型会被静默降级成 3.5 Flash-Lite，
  「检测」却显示有效。现在 Cookie 池每条可以填「账号序号」（那个号的 Gemini 地址栏 `/u/1/` 就填 1），
  对话、看图和长文本附件的上传、生图/音乐/视频的产物下载、会话列表/删除都会落到这个号上。同一串 cookie 可以导入多次、
  各填各的序号，当几个号用。管理接口 `POST/PATCH /admin/api/cookies` 新增 `authuser` 字段。
- **生图下载原图 / 放大（#62）**。新开关 `image_upscale`（面板「设置」→「生图下载原图/放大」，默认关）。
  打开后生成的图照网页「下载」按钮那样取：Ultra 号的图放大到宽高各 2 倍（1376×768 → 2752×1536），
  普通号拿到未重新压缩的原始文件（尺寸不变，约 0.8MB，默认那张约 0.2MB）。取不到就退回默认那张，不重新生成。
- **新协议 processSession（#43）**。新开关 `web_channel`（面板「设置」→「新协议（processSession）」，默认关）。
  打开后对话改走网页新版用的 WebChannel 接口，而不是老的 StreamGenerate；后端是同一个，只换传输方式。
  老接口目前仍正常，留作老接口出问题时的备用。文本（流式/非流式）、看图、生图、匿名已实测；多轮续接仍走老接口；
  扩展思考在新协议上暂时不生效。

### 修复

- **断网时好号被自动停用**。取登录 token 时的网络错误（如 EOF）被当成鉴权失败计数，连续 3 次就把账号停掉。
  现在只有确实是 cookie 的问题（页面没有登录态、401/403、被跳到登录页）才计数；断网、被 Google 拦（跳 `/sorry`）、
  429、5xx 都不算。
- **工具调用的参数里带 ``` 时被截断（#65）**。写文件这类工具的参数里常有 markdown 代码块，之前遇到第一个 ```
  就当围栏结束：这次调用整个丢掉，参数后半截被当正文发出去。现在按 JSON 解析完整个调用再找闭合围栏，流式和非流式都改了。
- **代理池全部熔断时报成「RPH 已满」（PR #61，@Guuuu233）**。现在报 `proxy_unavailable`（HTTP 502），
  不再误导人去调高限额；真正的并发/频率限制仍回 429。
- 面板「检测」遇到出口被 Google 拦（跳 `/sorry`）时，不再显示成「cookie 无效：被重定向到登录页」。
- 视频配额页只在确实是登录态问题时才显示 `not signed in`，断网或代理不可用时显示原始错误。

## 4.26.0

### 新增

- **面板「关于」页和检查更新**。显示当前 / 最新版本，有新版本时顶栏出现提示，「关于」页给出更新说明、
  Docker 更新命令和各平台二进制下载链接。由浏览器直接查询 GitHub，服务端不发任何请求；结果缓存 6 小时，
  可在「关于」页关掉自动检查。顶栏新增 GitHub 入口。

### 改进

- **设置页排版**。开关类选项单独成行（开关在左、说明在右），不再挤在输入框的多列网格里；复选框换成
  开关样式；「请求行为」里的会话相关开关拆成「会话与账号」一组。

## 4.25.0

### 新增

- **Google 原生 Gemini API 接口（#58）**。同一端口新增 `POST /v1beta/models/{model}:generateContent`、
  `:streamGenerateContent`（真流式；`?alt=sse` 回 SSE，不带回 JSON 数组）、`:countTokens`，以及
  `GET /v1beta/models`。给只说 Google 格式的客户端用：`google-genai` SDK、Bifrost 等网关的 Google provider。
  - 支持 function calling：`tools[].functionDeclarations`、`toolConfig.functionCallingConfig`（`AUTO` / `ANY` /
    `NONE`、`allowedFunctionNames`）、历史里的 `functionCall` / `functionResponse`；模型的调用以 `functionCall`
    part 返回，SDK 的自动函数调用可用。底下跟 OpenAI 接口同一套 prompt 级实现。
  - `thinkingConfig.includeThoughts` 时思考摘要以 `thought` part 返回；生图 / 音乐产物以 `inlineData` 返回；
    `inlineData` / http(s) `fileData` 的图片和视频作为输入（需要 cookie）。
  - 错误体用 Google 的 `{"error":{code,message,status}}` 形状，状态码跟 OpenAI 接口一致。
  - 模型名用本项目的（`gemini-3.6-flash` 等）。
- **API key 也认 `x-goog-api-key` 头和 `?key=` 参数**（Google SDK 的带法），原有的 `Authorization: Bearer` /
  `x-api-key` 不变。

## 4.24.1

### 修复

- **面板改 `request_timeout_sec` 不重启就不生效（#55）**。HTTP 客户端在创建时把超时定死并缓存，
  保存设置后新请求仍用旧超时（比如面板显示 180，实际还按之前的 20 秒断开，日志是
  `Client.Timeout` / `context deadline exceeded`）。现在改完立刻生效，跟面板的说明一致。

## 4.24.0

### 新增

- **`strict_model`：上游静默降级时不当成功返回（#41 / #45 / #56）**。付费模型（3.1 Pro / 4 Argon 等）
  额度用完或号没权限时，Google 不报错，而是静默换成 3.5 Flash-Lite 照样回 200。开关打开后，服务端
  自报的显示名跟请求的模型对不上就在第一个字发出前掐断，换池子里下一个号重试；全池都被降级时回
  `429 insufficient_quota`（`code: model_downgraded`，带 `Retry-After`）。被降级的号按（账号, 模型）冷却
  `strict_model_cooldown_min` 分钟，不影响它跑别的模型。默认关，面板「设置」可开。
  - 判据：只看帧里的显示名（整词前缀比较，兼容 `High` / `扩展` 等思考档后缀）。帧里的模型 hex 现在
    一律是 `cf41b0e0dd7d53e5`，不管请求哪个模型，已不能用来判断。
- **`/v1/videos` 图生视频、竖屏、续写（PR #50，@ape1121）**。`input_reference` 首帧（data / http(s) URL、
  `{"image_url": …}` 或 multipart 文件）；`size` `720x1280` / `aspect_ratio` `9:16`；
  `POST /v1/videos/{id}/extend` 在原会话里续写，返回加长后的完整 MP4（需要 `temporary_chat` 和
  `auto_delete_conversation` 都关着，否则回 409）。
- **视频额度用完自动换号 + `GET /admin/api/video-quota`（PR #51，@ape1121）**。额度被拒的号冷却到
  Google 写在拒绝里的重置时间（没写按 1 小时），同一任务里换下一个号；全池都在冷却时
  `POST /v1/videos` 回 `429 video_quota_exhausted` + `Retry-After`。统计接口读各号自己的会话历史，
  所有上游请求过代理池和限流器。
- **MCP 媒体工具（#54）**。`/mcp` 新增 `generate_image`（可带参考图）、`generate_music`、
  `create_video_task` / `get_video_status`。产物用 MCP 原生的 `image` / `audio` / embedded resource
  内容返回，不把 base64 写进文本；视频默认只回状态，`include_video=true` 才附 MP4。

### 修复

- **一次 `/v1/videos` 请求生成了 3 个视频（#50 / #55）**。视频提交的受理响应本来就没有内容帧，旧代码
  把它当空响应重试了 3 次。现在受理帧算提交成功。
- **视频下载挑到放不了的封装包（#50）**。以前多份下载链里挑最大的那份，现在挑真正的 MP4。
- **视频额度用完 / 被文字拒绝时干等约 6 分钟（#50）**。现在立即失败，错误带 `video_quota_exhausted`
  或 `video_refused: <Gemini 的回复>`。

## 4.23.0

### 新增

- **`gemini-4-argon-thinking-medium`——4 Argon 中档思考（延续 #35）**。思考档从 bool 扩成可显式
  指定线值（低=1 / 高=2 / 中=4，`ModelConfig.ThinkWire`）。中档在服务端内部完成、响应不带思考链，
  故不映射 `reasoning_content`；登录门控同 Argon（付费 / Ultra 号 cookie）。
  - 判据：2026-10-19 processSession 抓包里选中档时 think 槽（新协议字段 #81 = 老 `inner[80]`）发的
    就是 4；现有模型取值逐字不变（argon=1 / argon-thinking=2 / flash=1、2），`buildModelHeader` 输出逐个核对。

- **浏览器指纹实验开关 `firefox_fingerprint`（PR #40 之上）**。开 → 强制 Firefox/Zen 指纹（TLS profile
  Firefox_147 + Firefox UA + 去掉 Chromium 专有的 `Sec-CH-UA`）；关 → 用 `impersonate`（默认 Chrome）。
  直连才是完整 Firefox 指纹，走代理时 TLS 这层仍是 Go 标准库的（HTTP CONNECT 隧道限制）。面板「设置」
  可开关，默认关。合入 #40 的应用层 header / UA 对齐。

- **管理面板英文 i18n（PR #38）**。面板页面、弹窗、后端错误信息补齐英文。

### 文档

- README / README_EN 加目录（首屏二级标题锚点跳转）、「能用 Gemini 4 Argon 吗？怎么用？」FAQ、首屏
  定义句补 4 Argon、快速开始末尾 star 引导、文末 Star History。

## 4.22.0

### 新增

- **`gemini-4-argon` / `gemini-4-argon-thinking`（issue #35 / #36）**。接入 Gemini 网页端
  「4 Argon」（otAQ7b 清单主 hex `95a4c0abcba24364`、代号 `Argon4p0`、desc「复杂任务」）。
  付费 / Ultra 账号专属，免费号发它被静默降级成 3.5 Flash-Lite，故没 cookie 时不暴露、
  也不走匿名。`-thinking` 版带 `reasoning_content`。
  - 判据：拿一个 Ultra 号端到端实测，真正选中 Argon 的是 **MODE=8**（`x-goog-ext-525001261-jspb`
    下标 14 / `inner[79]`）而不是 hex——单变量对照：hex=Argon 配 mode=1 回报「3.8 Flash」、
    hex=Argon 配 mode=8 回报「4 Argon」、hex=3.8Flash 配 mode=8 也回报「4 Argon」（mode 决定、
    hex 被忽略）。issue #35 给的 hex 没错，但只填 hex 不填对 mode 会落到 3.8 Flash。
  - `-thinking`：mode=8 + `inner[80]=2`（上游把这档显示成 `High`）实测回报「4 Argon High」，
    硬题下带 985 字符思考链，走既有 `[4][0][37][0][0]` 抽取路径，无需改代码即映射成
    `reasoning_content`；同次对照 3.1 Pro 也回报「3.1 Pro High」（扩展思考后缀上游统一改叫
    `High`，仅显示名变、抽取不变）。

## 4.21.0

### 新增

- **临时对话 `temporary_chat`（issue #34）**。开启后发请求塞 `inner[45]=1`，走 Gemini 网页端
  原生「临时对话」：会话压根不进账号的会话列表、不用于模型训练，比 #19 的「自动删会话」
  （`auto_delete_conversation`）更干净——根本不建、不用删，顺带省掉那次 `GzXR5e` 删除请求。
  只对登录号有意义（匿名本就不落账号）；与「服务端多轮续接」互斥，`multi_turn` 开着时不生效
  （临时对话不留列表，多轮要靠服务端留会话）。面板「设置」可开关，默认关。
  - 判据：实测坐实 `inner[45]=1` 就是这个开关——登录号发两条、单一变量，不带它的进会话列表
    （rpc MaZiqc），带 `inner[45]=1` 的不进（控制臂在、实验臂消失）。参考实现里一起设的
    `inner[41]=[1]` 是噪音，我们默认本就发 `[1]`。

## 4.20.2

### 修复

- **bl 自动跟随适配上游服务改名**。2026-10 上游把 bl 服务名从 `assistant-bard-web-server`
  改成 `gemini-web-uiserver`（当前 `boq_gemini-web-uiserver_20261007.01_p0`）。校验正则原来
  把服务名钉死，改名后自动跟随会把抓到的新值当"形状不对"拒掉、永远回退到配置里那个旧 bl。
  放宽成只校验 `boq_<服务名>_<日期>.<版本>_p<数字>` 的总体形状，服务名随它改，兜底值也更到
  当前。新旧两个 bl 实测都仍可用（端点路径没变），所以不影响在用的部署，只是让自动跟随恢复正常。

## 4.20.1

### 修复

- **RPH 补上「0=不限」的显示，跟并发 / RPM 对齐**（issue #32 #33）。并发和 RPM 都做了
  0=不限（设置页 hint 写了、概览「距离封禁红线」的用量后面显示 ∞），RPH 两处都漏了——
  hint 没写、概览 note 行没列 RPH，设成 0 时看不出是不限。补齐。纯显示，后端三者本就一致。

## 4.20.0

### 新增

- **Cookie 池失效账号标红**（issue #18）。账号鉴权在失败（`fail_count>0`，即 401/403）时，
  面板状态列标红「疑似失效」、整行红底加左红条，顶部汇总「N 疑似失效」，一眼看出哪些该用
  Firefox 重新导出。手动「检测」发现失效会立刻转红，检测通过或成功使用后自动转回正常。
  （#18 里另提的内嵌 mini 浏览器不做，跟单二进制设计冲突。）

## 4.19.0

### 新增

- **Cookie 自动续命**（issue #6，合并 @s1oz 的 #25）。以前每 10 分钟的 `RotateCookies` 保活走
  浏览器 iframe 那条 `[658, session_id]`，只刷 `SIDCC` / `*PSIDCC`，**换不了** `__Secure-1PSIDTS`
  ——那才是约 30 分钟过期的短命票，所以登录号看着半小时就死、保活按钮也救不回来。现在先用哨兵
  payload `[000,"-0000000000000000000"]`（只带 `__Secure-1PSID` + `__Secure-1PSIDTS` 两项子集，
  多带会 401）换发一张新 `*PSIDTS`，再跑原来的 SIDCC 保活；导入后 15 秒先刷一次、同号 60 秒内
  不重复打（避免 429）。
- 实测（纯 HTTP、全程无浏览器）：不刷的静态号 20-30 分钟就死，开哨兵连续续命 3 小时不掉。
  **Firefox 导出的 cookie 可以一直续**；Chrome 新版的设备绑定会话（DBSC）换发会 401，反复 401
  就改用 Firefox 重新登录再导出。

## 4.18.0

### 新增

- **匿名优先开关 `anon_first`**（issue #20）。默认关。开启后不需要登录态能力的请求
  （纯文本、非思考、无工具、不带图）走匿名、不占用 cookie 账号，最大化省账号额度；
  用到 3.1 Pro / 3.8 Flash / 扩展思考 / 生图·音乐·视频·画布 / 传文件这些才挑号。
  在设置页勾选。

### 修复

- **cookie 挑号并发可能选中同一账号**。挑号是「SELECT 最久未用的号 + UPDATE 标记它
  刚用过」两步，之前没串起来：并发请求会 SELECT 到同一个号、各自 UPDATE，同一瞬间
  双双用它，轮转失效。加锁把这两步锁成原子。

## 4.17.0

### 新增

- **面板设置页加「服务端多轮续接」(`multi_turn`) 开关**（issue #27）。这个运行时开关一直存在，
  但之前只能靠手写 `config.json` 开——面板上没有、也不读环境变量，docker/群晖这类部署尤其别扭。
  现在设置页直接勾。开启后同一串连续对话复用同一个 gemini 网页会话（按历史前缀认续接，命中只发
  最新一句、历史留服务端），不再每发一条就新开一个会话。

### 修复

- **修 `multi_turn` 在面板点「保存并生效」后被静默重置成 `false`**。它是唯一没列进面板配置表单的
  运行时字段，而保存走的是整体反序列化，表单没带的字段会被解成零值——所以只要在面板保存过一次，
  `config.json` 里设的 `multi_turn` 也会被冲掉。列进表单一并修掉。

## 4.16.0

### 新增

- **`gemini-3.8-flash`（+ `-thinking`）**（issue #26）。Google 把原 3.7 Flash 那个 hex
  （`56fdd199312815e2`）原地升成了 3.8——同 hex，服务端显示名从 `"3.7 Flash"` 变 `"3.8 Flash"`
  （付费号 HAR 响应帧确认）。**付费 Gemini 账号专属**（不是灰度）：免费号仍降级成 3.5 Flash-Lite。
  `gemini-3.7-flash` / `gemini-3.7-flash-thinking` 保留为别名（同 hex），老客户端不受影响。
## 4.15.0

### 新增

- **`/v1/videos` 端点**（issue #24）。OpenAI(Sora) 形状的异步视频生成：`POST /v1/videos`
  {model, prompt} 建任务、立即返回 `{id, status}`；`GET /v1/videos/{id}` 轮询状态；
  `GET /v1/videos/{id}/content` 完成后下 MP4。底层复用 `gemini-video` 那条生成链（要登录态 Pro 号）。
  视频要几十秒到几分钟，异步比 chat/completions 阻塞式更合适。原来 `/v1/chat/completions` +
  `model=gemini-video`（返回 base64 data URL）仍保留可用。

## 4.14.0

### 新增

- **MySQL / PostgreSQL 支持**（issue #22）。设 `SQL_DSN` 环境变量即可，不设仍默认 SQLite、无需改动。
  `SQL_DSN=mysql://user:pass@host:3306/db` 或 `postgres://user:pass@host:5432/db?sslmode=disable`。
  建表自动完成，三种库共用一套 schema；方言差异（`?`/`$N` 占位符、upsert、自增主键、TEXT 键列、
  `IFNULL`/`COALESCE`）全收敛在 `dbdialect.go`，业务层 ~70 条查询不动。用真 mysql8 + pg16 各跑通验证。

### 修复

- SSE 响应补 `X-Accel-Buffering: no`，避免流式经 nginx 一类反代被整体缓冲成一次性下发
  （客户端直连本就是流式，仅「自己在前面架了反代」的部署需要）。注：issue #21 里 Dify 的
  一次性输出不是这个原因——实测经 Dify 的 squid(ssrf_proxy) 是流式透传的，那问题在 Dify 侧。

## 4.13.0

### 新增

- **读视频**。客户端在 content 里传 `video_url` / `input_video`（data URL）即可让模型分析
  视频内容，跟读图同一条上传路径（文件元组类型位 2=视频）。要 cookie（匿名引用被上游拒）。
  实测传红→绿→蓝测试片、问依次哪三色，模型答「红、绿、蓝」——真逐帧看了。
- **生视频**（`gemini-video`）。`inner[49]=11` 提交异步任务，轮询 hNvQHb 拿
  `contribution.usercontent.google.com` 下载链，取回 MP4（base64 data URL）。实测「日落
  海浪」出真 10 秒 720p H.264+AAC 视频。**要 Pro/付费号**（自报 3.7 Flash）；免费号被
  Google 视频内容政策拒时会明确报错。生成要几十秒到几分钟，客户端记得配长超时。
- **自动删会话**（issue #19，配置 `auto_delete_conversation`，默认关）。出完结果自动删掉
  gemini.google.com 上留下的这条会话（rpc GzXR5e），免得账号里堆一堆。只登录态生效，
  异步 best-effort 不影响响应。

## 4.12.0

### 修复

- **agentic 客户端的工具循环收敛**（承接 #15）。Codex 这类客户端的命令成功结果是一段
  带「Process exited with code 0 / Output:（空）」的包装文本；写文件、设值这类命令没有
  stdout，弱模型（尤其匿名 3.6 Flash）把「无输出」当成「没干成」，于是换个写法一遍遍重试
  ——实测「写 hello 到 a.txt」一个任务试了 26 种命令、90 秒不收敛（文件其实第一次就写对了）。
  现在把工具结果压成一行清爽的成功/失败信号（✅ exit 0 并说明无输出是正常的、别重跑；
  ❌ exit N），并在指令里加终止条款（看到成功就停、别重试同一件事）。实测同一任务从
  26-27 轮降到 2-4 轮、且正常给出最终答复。只加终止条款不配清爽信号无效，两者要一起。

## 4.11.0

### 修复

- **带 tools 的请求「已读乱回」**（issue #15）。agentic 客户端（Codex 等）发来的请求，中间
  夹着几十 KB 客户端自带的开发者提示，里面写着「emit function calls to run terminal
  commands」这类原生工具框架措辞，把我们放在最顶部的 ```tool_call``` 格式指令冲没——模型
  于是答「我没有工具 / 无法访问文件系统」或答非所问。现在 `buildPrompt` 在所有消息之后
  （紧挨用户问题）再锚一次工具格式（含一个行为化示例，明确唯一执行通道是 ```tool_call```、
  不许写 ```powershell 代码块给用户看、一次只发一个），并放宽围栏正则以容错模型吐的 inline
  变体（无换行）。实测 Codex 真实客户端下工具正常调用；有 tools 时普通对话不误触发。
- **纯代码产物响应不再返空导致 502**。问数学 / 算式时模型直接跑代码、整条回复只有代码执行
  产物，清洗掉 `?code_reference/stdout` 标记后为空，会被当「无内容帧」报 502。现在清洗后为空
  时保留代码和结果、当普通代码块返回。

## 4.10.0

### 新增

- **`gemini-canvas`（画布）**。生成 immersive 交互 HTML 文档。跟生图/音乐不同，产物是
  HTML、**内联在响应里**（一个 ```html 代码块），不用另外下载。要 cookie，没配时不暴露。
  实测返回完整的 `<!DOCTYPE html>…</html>` 交互网页（含脚本），客户端拿到后可提取渲染。

## 4.9.0

### 新增

- **管理面板中英切换**（issue #13）。顶栏加了个语言按钮，默认中文，点一下切英文
  （记在 localStorage）。约 190 条词条覆盖导航、KPI、表头、按钮、下拉、状态徽章、
  运行时配置字段与提示、错误分类、连通性诊断、弹窗、部署表。带数字变量的插值句
  （如"还能再打约 N 次"）保持中文。

## 4.8.0

### 修复

- **生图取原图**（issue #14）。plain gg-dl 链默认下来是 ~500px（512×279）的缩略图；
  在链尾加 `=s0` 取原始尺寸后拿到全分辨率（实测 1408×768）。格式仍是 PNG。
- **媒体模型不再被多轮路径吞掉产物**。4.5.0 起把多轮 gate 放宽到带 tools 的请求时，
  把媒体模型（生图/音乐）也放进了多轮路径，而多轮只处理文本——于是开了 `multi_turn`
  再打 `gemini-image` / `gemini-music` 只回一句占位文本、没有图/乐。现在媒体模型始终
  走带产物取回的那条路，跟 `multi_turn` 开关无关。

## 4.7.0

### 新增

- **`gemini-3.7-flash`（含 `-thinking` 版）**。Gemini 网页端按账号灰度放出 3.7 Flash，
  接进来。要配 cookie，且**账号得已灰度到 3.7**，否则降级成 3.5 Flash-Lite（跟 3.1 Pro
  一样，没 cookie / 没灰度就不给假成功）。

  hex 用 3.7 条目的主 hex `56fdd199312815e2`（两个独立已灰度账号的 otAQ7b 清单里都是它、
  有 3.7 号的用户实测发它回报 "3.7 Flash"）。没用 compat 列表里的 `797f3d0293f288ad`——
  那是「当前 Flash」泛指针，老批次号发它拿到的是 3.6，会拿 3.6 冒充 3.7。

## 4.6.0

### 修复

- **流式 `tool_calls` 补 `index` 字段**（issue #10）。流式 delta 里的每个 tool_call 少了
  `index`，OpenAI 流式规范要求客户端靠它把分片的 tool_call 拼起来；漏了导致部分客户端
  拼不起来。现在按顺序给每个补上。

## 4.5.0

### 修复

- **`/v1/responses` 流式补全 item 生命周期事件**。以前只发 `response.created` 就直接推
  `output_text.delta`，漏了先用 `response.output_item.added` + `content_part.added` 声明
  item。严格的 Responses 客户端（Codex、zcode 等）收到不合规的事件序列会中途报错
  （"OutputTextDelta without active item" / "Turn execution failed"），而 HTTP 请求本身
  返回 200、chat 模式不受影响，所以面板看着正常、很难定位。现在补齐了 message 和
  function_call 两种 item 的 added → content_part → done 完整生命周期。

### 新增

- **可选多轮（`multi_turn`，默认关）**。开启后走 Gemini 原生 conversation_id 服务端续接：
  客户端每轮重发全历史，服务端按"除最后一条外的历史"做指纹识别续接，命中就只发最后一句
  新消息、历史留 Google 服务端，绕开单请求约 13 万字节的墙。登录 / 匿名都可用（匿名首轮
  就地 GET /app 拿 session cookie 当会话载体，不需要账号）。带 tools 的 agentic 客户端
  也走这条。

  实测：两轮各 110KB、全量重发会撞字节墙报 400 的场景，续接只发新消息 → 200，长会话
  不再撞墙。注意多轮**不放大模型的上下文窗口**——超出窗口的早期内容仍会被挤出（滑动窗口
  留最近），它解决的是"长对话不撞单请求墙 + 保住最近上下文"，不是"喂超长文档"。

## 4.4.0

### 新增

- **生图 / 音乐**。两个新模型 `gemini-image`（Nano Banana）和 `gemini-music`
  （Lyria，约 30 秒），走 `/v1/chat/completions`。产物字节以 **base64 data URL** 直接
  塞进返回的 `content`（图片 `![]`、音频 `[]`），不转外链——外链要 cookie 才下得到，
  客户端拿不到。都要登录态，没配 cookie 时不进 `/v1/models`。

  产物取回卡了很久的下载 403，根因三条（抓包 + 实测确认）：下载 host 只认 `.google.com`
  域那 18 项 cookie（整串塞过去连 accounts 主机专属那几项一起发就 403）；图片链跨域
  302，客户端默认不把 Cookie 带到新域（手动跟随、每跳重发解决）；图片响应给的是
  `gg-dl` plain 链、GET 只回 text/plain 指针，真图要改成 `rd-gg-dl` 前缀。

  base64 不计进 output token——一张图上百万字符，按它计费等于让用户为二进制买单。

  实测：`gemini-image` → 512×279 PNG（106KB，可解码）；`gemini-music` → 744KB 合法 MP3。

## 4.3.0

### 新增

- **MCP server（web_search）**。除了 OpenAI 接口，同一个进程、同一个端口现在还挂了一个
  MCP server 在 `/mcp` 上，把 Gemini 网页端的联网搜索暴露成一个 `web_search` 工具，
  让 Claude Desktop / Claude Code / Cursor 这类 MCP 客户端「用 Gemini 去搜网」，
  返回合成答案 + 来源链接。

  传输走 HTTP（Streamable HTTP），部署成服务器后远程客户端连 URL 就能用，复用后端的
  账号池 / 代理池 / 限流；匿名即可搜，不必挂 cookie。用同一把 API key 鉴权
  （`Authorization: Bearer <key>`）。手写 JSON-RPC 2.0，不引第三方 SDK。

  客户端配置见 README 的「MCP」一节。`web_search(query)` 返回答案，末尾附 `Sources:`
  来源清单。

- **解析联网搜索的来源**。以前只返回答案文本，把 grounding 来源丢了；现在从响应帧里
  抠出每条来源的 url / 标题 / 摘要，去掉 URL 尾部的 `#:~:text=` 片段锚。当前用在 MCP
  的 `web_search` 上，OpenAI 接口的响应不受影响。

## 4.2.0

### 新增

- **扩展思考：三个模型都能开**。新增 `gemini-3.6-flash-thinking` /
  `gemini-3.5-flash-lite-thinking` / `gemini-3.1-pro-thinking`，服务端回报的模型名
  带 `Extended`，思考链实测 2467 / 1059 / 583 字符（对应普通版 0 / 0 / 268）。
  跟 3.1 Pro 一样只在挂了 cookie 时暴露 —— 匿名请求带上这个开关会被服务端静默忽略
  （用完整 header 复测过，不是我们发漏了）。

  它是网页 UI 上「扩展思考」那个开关，跟模型正交，不是三个额外的模型。

  **开关在模型 header 里，不在 payload。** 我们原来只发 5 个元素的最小形式
  `[1,null,null,null,"<hex>"]`，浏览器发的是 18 个元素，下标 14 = 模型 MODE、
  下标 15 = 思考位。只填 payload 里的 `inner[80]=2` 实测三个模型思考链全是 0 字符，
  补上 header 才生效 —— 跟模型选择本身「header 压过 inner[79]」是同一个规律。

  配套：`inner` 从 80 槽扩到 97 槽（浏览器就是 97-98 槽，`inner[80]` 在 80 长度的
  数组里连位置都没有）；补发 `x-goog-ext-525005358-jspb` 以及固定值的
  `x-goog-ext-73010989-jspb` / `-73010990-jspb`；补 `inner[91]` / `inner[96]`。
  补完之后跟浏览器逐槽比对只差 `[3,4]` —— botguard token 和它配对的 nonce，
  那两个服务端不认我们算的，是故意不发的。

### 修复

- **死号自动停用**：连续 3 次鉴权失败（只有 401/403 算）自动改成 disabled。以前
  `fail_count` 只累加不处理，而挑号是 `ORDER BY fail_count ASC` —— 坏号排在最后，
  但池子里只剩坏号时照样会被选中，于是每个请求都要先为它付一次 XSRF 往返才轮到
  报错。停用不删除：cookie 是用户导入的数据，判断可能出错，留着让用户自己决定。
- **刷新 cookie 前校验身份**：合并 Set-Cookie 后如果 `SAPISID` 或 `__Secure-1PSID`
  变了就整个丢弃不写。不校验的话，上游若在响应里换掉整套会话，A 号的凭据会被静默
  写进 B 号那一行 —— 面板上显示的还是原标签，实际发出去的是别人的会话。
- **cookie 失效前先救一次**：取不到 XSRF token 时先强制轮转一次再重取，救不回来才
  换下一个账号。以前直接换号，等于放弃一个可能只是 cookie 陈旧的号。

## 4.1.1

### 修复

- **面板反代到子路径下打不开**（比如 `example.com/gemini/admin`）。`index.html` 里
  30 处地址都是绝对的，浏览器按站点根解析，全落到 `example.com/admin/api/…`，前缀
  丢了。现在改成相对地址。

  顺带说清一个坑：**光改成相对地址不够**。相对地址是按文档 URL 的**目录**解析的，
  而 `/admin` 和 `/admin/` 的目录差一层——`api/stats` 在 `/gemini/admin/` 下解析成
  `/gemini/admin/api/stats`（对），在 `/gemini/admin` 下解析成 `/gemini/api/stats`
  （错）。所以服务端会把 `/admin` 301 到 `admin/`，把文档 URL 统一到带斜杠的形式。
  Location 用的是**相对值**——写成 `/admin/` 的话浏览器会跳到站点根，前缀又丢了。

  反代不需要任何额外配置，把 `/前缀/` 转发到本服务的 `/` 即可。

## 4.1.0

### ⚠️ 破坏性变更

- **代理和 cookie 各自只剩一个入口**：代理只认「代理池」页面，cookie 只认
  「Cookie 池」页面。「设置」页的「静态代理」输入框、cookie 卡片的单 cookie 输入
  和 `/admin/api/cookie` 端点都已移除。

  为什么不是"多一个简单选项"而是必须删：这两条单例路径走的都是"ID=0"那条分支，
  于是跟直连共用同一个限流 slot、健康度回写函数开头就 `id<=0 return` 直接跳过。
  结果是 fail_count 恒为 0、last_ok_at 恒为空、没有轮转、没有熔断冷却，面板上还
  看不出流量到底走了代理还是直连（实测：迁移前走静态代理的请求在 requests 表里
  记的是 `proxy_id=0`，跟真直连无法区分）。池子里放一个，处处严格更好。

  **升级时自动迁移，且不动你原来的值**：kv 里存的静态代理和单 cookie 会在首次
  启动时搬进对应的池子，原值原样留着（所以回滚到 4.0.0 依然可用）。迁移只在
  **入池成功后**才记"已迁移"，失败就留到下次启动重试 —— 4.0.0 对静态代理字段
  零校验，存的可能是缺 scheme 的 `1.2.3.4:8080`，先清值再入池会让它凭空消失。

- **`--proxy` / `--cookie-file` 改成声明式跟随**：值变了替换池子里对应的那一条，
  而不是再加一条。值没变时完全不碰池子，你在面板上的增删改停用都以面板为准。
  轮换 `cookie.txt` 的部署尤其要注意这个变化 —— 按值去重的话会一次次往池子里堆
  死 cookie，而它们仍然 enabled、仍然参与轮转。

- **`--proxy` / `--cookie-file` / `config.json` 降级成播种参数**。它们不再是"第二套
  配置"，只在启动时把值导入池子（按 URL / cookie 内容去重），之后一律以池子为准。
  改了重启即生效。原来 `--proxy` 的语义是"代理池为空时的兜底"，而且**一旦你在面板
  保存过一次设置，kv 里就有了完整记录，`--proxy` 就永远不再生效**——改 compose 会
  发现没用。现在没有这个坑了。

### 新增

- **超长请求不再让上游吃掉你刚问的那句**。上游单请求约 **13 万 UTF-8 字节**封顶，
  超了**从尾部静默截断**且不报错；而我们按顺序拼 prompt、最新消息在末尾 ——
  被截掉的正好是用户刚问的话，模型只看到前面的系统前言，回一句通用开场白，
  既不答题也不调工具。表现看着像"模型变笨"或"工具支持不好"。

  现在分两种情况：

  - **挂了 cookie**：超长的对话自动转成 `message.txt` 附件发上去，请求体里只剩
    一句短指令，那堵墙就绕过去了。**但附件也有上限**——模型能看到的内容合计
    约 16 万字节，超出部分传上去了但读不到。所以这条路把可用长度从 13 万提到
    约 16 万，是有限的改善，真正的长对话仍需客户端自己压缩。
    （上传失败时**不静默退回内联**：那样上游会截掉最新提问，客户端拿到一个
    答非所问的 200 却看不出问题，宁可明确报错。）
  - **没挂 cookie**：直接返回 400 + `context_length_exceeded`，错误信息里提示
    导入 cookie 可以拿到更长的上限。匿名态能把文件传上去，但在对话里引用会被
    服务端拒绝，所以匿名没有别的办法。

  **不自己丢历史**：那还是静默丢数据，只是换了个地方丢，客户端以为整段都发出去了、
  模型却忘了东西。`context_length_exceeded` 是 OpenAI 兼容客户端认得的信号，
  agentic 客户端收到会自己压缩上下文再试，比我们盲丢几段聪明得多。

  上限 `max_prompt_bytes` 默认 128000，可在面板改，0 = 关掉检查。
  **单位是 UTF-8 字节不是 token**：实测上游的墙按字节走，跟语言无关 —— 中英文
  对齐到同一字节数各打 3 次，约 129,950 字节各 3/3 通过、135,990 字节各 1/3，
  而同一批请求的 token 数差 1.9 倍。按 token 设阈值的话，同一个数字对英文偏松、
  对中文会卡在真实容量的三分之一左右。

- **读图（挂 cookie 时）**：`/v1/chat/completions` 的 `image_url` 和 `/v1/responses`
  的 `input_image` 现在会真的传给模型。支持 `data:` URL 和 http(s) 链接（后者下载
  下来再传——直接把链接给上游是不行的，它只认自己存储里的附件），单张 12MB 封顶。
  远程图走跟对话同一个出口，不然等于多暴露一个 IP。匿名态不支持，理由同上。

- **Cookie 自动续期**。上游几乎每个响应都会用 `Set-Cookie` 刷新 `SIDCC` /
  `__Secure-1PSIDCC` / `__Secure-3PSIDCC`，浏览器收下就一直是活的；我们以前只发不收，
  我们以前只发不收，存的那份就一直是导入时的旧值。现在每次请求都把刷新的项合并
  回账号，跟浏览器行为一致。

  **但这没能延长账号寿命**：同一来源的 cookie，带续期+保活的活了 86 分钟，两者都
  没有的活了 114 分钟（n=3，且都是跟真实浏览器共用同一个会话，很可能是两边各自
  轮转 SIDCC 撞在一起）。所以这条只声明"跟浏览器行为一致"，不声明"号能活更久"
  —— 账号到底为什么一两小时就死，还没查清。

- **会话保活**。浏览器每 10 分钟往 `accounts.google.com/RotateCookies` 打一次，
  间隔由服务端在页面里指定（响应体 `[["identity.hfcr",600],…]` 的 600 秒）。
  这个调用**也会**返回 Set-Cookie，刷的是跟上一条同一组三项（两份抓包 12 次里 9
  次、15 次里 14 次），所以同样要合并回账号。整份抓包里没有任何响应重设过
  `__Secure-1PSIDTS`。失败**不计入 cookie 健康度**：打的是
  `accounts.google.com`，跟对话能不能用是两码事，网络抖一下就把号标坏会让它在
  挑号时沉底，反而伤可用性。

- **Cookie 池加「检测」按钮**，点一下就知道这个号还能不能用，不用发一次真实对话去试。
  区分"登录态有效"和"过期/无效"——后者上游并不拒绝，只是把你当匿名，光看请求成功
  是分不出来的。

- **导入 Cookie 弹窗改成两种填法**，默认「整串粘贴」：直接把浏览器复制的
  `name=value; name=value; …` 贴进来即可，这也最接近真实浏览器发出去的形态。
  想逐项填的切到另一个 tab。

- **cookie 失效时换下一个账号**，不再让整个请求陪葬。以前挑中的号一坏，这次请求
  就直接失败，池子里其它好号完全没机会——池子越大反而越容易踩雷。

- **每个 cookie 账号粘住自己的出口**。以前 cookie 池和代理池各自独立轮转，同一个
  Google 账号会从几十个不同 IP 发出请求，这在 Google 眼里是账号共享的典型特征。
  现在账号首次用到哪个出口就绑定下来，之后一直走它，出口不可用了才换。

- **请求记录带上用了哪个 cookie 账号**（失败的记录也带），面板上直接看得到是哪个号
  在出问题，不用再靠时间去猜。没挂 cookie 的显示「匿名」。

- **真流式补齐最后两条路**：`/v1/responses` 现在推 `response.output_text.delta`，
  带 `tools` 的 `/v1/chat/completions` 也边出边发。以前这两条都是收完再发，因为
  ```` ```tool_call ```` 围栏要完整文本才能解析。现在正文过一道增量闸门，只放行
  **确定不在围栏里**的部分——尾巴上压着半个开围栏（`` `` `` 或 `` ```tool_c ``）
  也要扣住等下一帧，先发出去再发现是围栏就晚了。实测流式与非流式结果逐字相同。
- **代理熔断改冷却制**：连续失败 5 次熔断后默认歇 120 分钟自动放回池子，时长可在
  「设置」页改，0 = 退回旧的永久除名。120 这个数照实测来的——被 Google 拦掉的出口
  106-121 分钟自动恢复。以前熔断即永久除名，也就永远等不到一次成功把计数清零，
  只能手动重置。
- **两个降级开关，默认都关**（保持旧行为，打开是明确选择）：
  - `fallback_direct`：代理池一个出口都用不上时退回直连。关着返回 429，本机 IP
    不会暴露给上游；开了会写日志说明这次走了直连。
  - `fallback_anon`：cookie 失效时降级匿名继续跑。关着直接报错——cookie 失效后
    上游并不拒绝，只是把你当匿名用户，`3.1 Pro` 被静默降级成 `3.5 Flash-Lite`、
    思考链消失，客户端完全看不出来，所以默认宁可明确失败。
- **`bl` 版本号自动跟随上游**：每 6 小时从 `/app` 页面抓一次，形状对不上或抓不到
  就继续用配置里钉的值。可在「设置」页关掉。

### 修复

- **容器起不来，报 `unable to open database file (14)`**。镜像以 nonroot(uid 65532)
  运行，而 bind mount 会用宿主目录的属主盖掉镜像里 `/data` 的属主；宿主上目录不
  存在时 Docker 自动建、属主是 root，于是写不进去。compose 默认改成具名卷，
  bind mount 保留为注释并写明要先 `sudo chown -R 65532:65532 ./data`。报错信息也
  改成把当前 uid、目录和两种解法一起打出来 —— 14 是 SQLITE_CANTOPEN，光看字面
  没人会想到是权限。

- **设了 `HTTP_PROXY` / `ALL_PROXY` 却没生效且毫无提示**。本程序有意不读这些环境
  变量（宿主机上随手一个 export 会悄悄改变出口 IP，而面板仍显示直连），但"不读"
  和"不吭声"是两回事。现在启动时检测到它们、且代理池为空，会打一行说明。

- **偶发绕过代理走直连**。`loadProxies` 的 `Scan` 出错走 `continue`、`rows.Err()`
  根本不查，遍历中断被当成正常读完，于是代理列表被半截结果甚至空列表覆盖；而
  「有没有配代理池」正是拿这个列表长度判断的，一空就退回直连，把部署者的真实 IP
  暴露给上游，日志上只是几条普通请求。触发条件是每个请求结束都全表重读一次代理表，
  和自己刚发出的 UPDATE 在 WAL 上撞 SQLITE_BUSY。现在读失败保留上一次的池子，
  且结果回写只改内存里那一条，不再整表重读。
- **空响应不重试**。上游偶尔返回 HTTP 200 但一个内容帧都没有（瞬时拒绝），旧代码
  只在非 200 或网络错误时重试，于是一次可自愈的抖动直接变成客户端可见的 502。
  判据是**有没有内容帧**，不能用 `BardErrorInfo`——正常响应的结束帧里也带错误码。
- **`inner[41]` 跟浏览器不一致**：我们发 `[2]`，浏览器三种场景抓包全是 `[1]`。
  这个值是早期抄来的，协议层已被证伪。

### 文档更正

- **「放慢节奏没用」是错的**。旧判据是住宅出口上突发档 103-177 与慢速档 81-166
  几乎完全重叠。观察没错，归因错了——住宅出口跑久了自己退化（8 个预筛干净的出口
  跑慢节奏，6 个中途失败率超 40%），退化的方差盖过了节奏。换静态 IP 排除这个混淆项
  后：同一个 IP 突发打在 **188 次**被拦，改成 **10 次/分钟连打 800 次、跨 110 分钟
  一次没被拦**。所以 `per_ip_rph=80` 是突发档的保守下沿，按低速率跑可以调高很多。
- **被拦后的恢复时长**从「未测」补成实测 **106-121 分钟**。
- 面板和代码注释里残留的「约 85 次」全部换成实测区间。

## 4.0.0

### ⚠️ 破坏性变更

- **移除 5 个旧模型别名**：`gemini-3.5-flash`、`gemini-3.5-flash-thinking`、
  `gemini-3.5-flash-thinking-lite`、`gemini-auto`、`gemini-flash-lite` 传了会返回
  **400**。它们在服务端没有对应条目，实际全都落到同一个后端，留着只会让人以为有
  五种模型可选。现在只暴露服务端清单里真实存在的三个：`gemini-3.6-flash`、
  `gemini-3.5-flash-lite`、`gemini-3.1-pro`。
  **升级前请检查客户端配的模型名。**

数据库无需迁移，建表语句都是 `IF NOT EXISTS`，老库直接可用。

### 新增

- **Cookie 池**：可导入多个 Google 登录态账号，请求按最久未用优先自动轮转，池空
  才回落到「设置」页的单 cookie。列表只显示脱敏摘要（cookie 数量 / 关键项是否齐全 /
  SAPISID 末 4 位 / 失败次数），完整 cookie 不出网。
- **思考链（`reasoning_content`）**：`gemini-3.1-pro` 每次回答前的推理过程现在会
  暴露出来。非流式放 `message.reasoning_content`，流式按 `delta.reasoning_content`
  推，且思考块全部推完才开始推正文（跟上游顺序一致）。token 单列在
  `usage.reasoning_tokens`，**不计入 `completion_tokens`**——客户端默认折叠不展示，
  算进去等于让用户为看不见的输出买单。
- **管理面板改版**：改用 Gemini 设计语言的亮色主题，列表定高撑满视口 + 分页，
  错误按「该怎么办」分类，首屏主角换成「距离封禁红线」。
- **多架构容器镜像**：push 到 main 或打 tag 时自动构建并推送到 ghcr。

### 修复

- **配了有效 cookie 会导致所有请求 400**。带 cookie 的请求必须额外携带 XSRF token
  （表单字段 `at`），我们只发了 `f.req`。匿名请求不要求这个字段，所以这个缺陷长期
  没暴露——只要挂上**有效** cookie，cookie 功能就是 100% 不可用；而挂一个**过期**
  cookie 反而"正常"（被当匿名处理），正好把问题盖住了。现在会自动从 Gemini 页面取
  token、按 cookie 缓存、过期自动重取。
- **Cookie 池的健康度从来没被回写过**。`markAccountResult` 是死代码，`fail_count`
  恒为 0、`last_ok_at` 恒为空，而面板把这两列显示出来了——等于给运维看一份「永远
  全部健康」的假报表。现在请求结束会回写，且**只把 401/403 算作 cookie 的错**：
  网络错误、代理失败、被 Google 拦（302）一律不计，否则住宅代理的高失败率会让
  这个数字变成代理噪音，好 cookie 反而被记成失败最多的那个。
- 管理面板若干显示缺陷：趋势图无限变高、登录卡被拉满高、按钮溢出卡片、点击当前
  页会整页重渲染。
- 设置页从 2234px 压到 1075px：12 个配置项按语义分成四组、组内自适应多列。

### 文档更正（都是被实测推翻的旧结论）

- **`gemini-3.1-pro` 配了有效 cookie 是真能用的**。旧文档写「免费号即使登录也只
  拿到 3.6 Flash」——那个观察是在缺 XSRF token 的条件下得到的，当时带 cookie 的
  请求根本发不出去。补齐后连打 6 次全部回报 `3.1 Pro`，且每次都带思考链。
- **单 IP 上限**从「约 85 次」改成实测区间 **80–180 次**，并写清它主要由**连接
  策略和出口质量**决定，不由请求快慢决定：同样并发 10，复用连接池能打到 172/177，
  每次新建连接只有 106/109。
- **走代理时 Google 看到的是我们自己的 TLS 指纹**，不是出口节点的（JA3 实测：
  stdlib 直连与过代理同指纹，同一代理下换 tls-client 则不同）。代码注释原来写反了。
  但实测这不影响封禁阈值，所以没有因此改实现。

## 3.0.0

单二进制 OpenAI 兼容反代 + 中文管理面板。
