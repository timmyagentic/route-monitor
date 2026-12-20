# 分流体检 / Route Monitor

[项目官网](https://route-monitor.timmyagentic.si) · [网站源码与部署](website/README.md)

运行在 Mac 的局域网分流观察与纠偏工具。默认纯被动观测，只接收已有连接快照和警告日志。升级保留文件与历史，旧版 auto / observe 不会自动恢复纠偏。小组件只读本机快照和历史，出口取自最近连接，不发 Ping，不读取网关延迟。

## 给 Agent 查询历史

采集仍只订阅已有的连接快照与警告日志。Agent 通过[项目 Skill](.agents/skills/route-monitor/SKILL.md)读取本机 SQLite，把记录和缺口作为分析依据。从 v0.3.0 起支持以下调用，旧版历史可以直接查询。

```sh
# 在含有查询入口的版本中，先确认 capabilities
bin="$HOME/Applications/Route Monitor.app/Contents/MacOS/route-monitor"
"$bin" -query capabilities
"$bin" -query health
"$bin" -query coverage --since 2h
"$bin" -query errors --since 2h --group-by device,domain,route,error
"$bin" -query connections --since 2h --window overlap --hop 'example relay'
```

`-query` 必须放在第一位。该入口只读已有库，无需服务配置、登录、控制器或网络。查询一次只输出一个 JSON 对象，无额外探测、诊断结论或规则写入。保留原有手动操作入口和独立纠偏开关。开发环境用 `go build -o build/route-monitor .` 后设置 `ROUTE_MONITOR_BIN="$PWD/build/route-monitor"`，并用 `--database` 明确指定隔离库。发行包中的 `skills/route-monitor` 供自行选择使用，不会自动安装。

服务在原库增加事件上下文和采集记录表，保留原设置和历史。约七天的滚动保留期不变。旧行的缺失信息不补猜。连接首末观测与真实开始时间分开，完整链保持内核返回顺序，部分敏感标签做替换。错误原因只保留白名单短语，不落整行日志。查询包含设备、域名、地址及节点等私有信息，请勿直接公开。覆盖记录能定位断流、未解析帧和已恢复的写入失败，无法补回未采集的历史。详见[查询契约与边界](.agents/skills/route-monitor/references/queries.md)。

## 被动历史与空间保护（0.3.2）

在现有采集回调中记录，沿用当前两条订阅。没有定时 SSH、额外控制器请求或自动测速。约七天的明细窗口不变。小时计数长期保留，按 UTC 汇成每日计数，另保留约 90 天的采集状态变化、30 天的分钟资源记录。已有历史只回填保留窗口中可确认的事实。

```sh
"$bin" -query rollups --bucket day --since 30d
"$bin" -query rollups --kind sampling --bucket hour --since 2d
"$bin" -query timeline --since 6h
"$bin" -query runtime --since 1h
"$bin" -query storage
```

数据库有效页达到 512 MiB 或所在卷可用空间低于 4 GiB 时暂停新增事件明细，仅保留计数及采集状态。整批写入越过预算也会撤回该批明细。低于 1 GiB 或不能确定可用空间时暂停采集写入，启动时空间不足则拒绝打开写库。恢复后从下次收到的数据继续，遗漏明细无法补录。预算只约束明细，汇总、索引和 WAL 仍会增长。原有手动操作与历史处理状态独立保留。

## 一句话安装

> 请按 https://raw.githubusercontent.com/timmyagentic/route-monitor/main/INSTALL.md 在这台 Mac 安装最新正式版 Route Monitor，完成基础观察和后台服务验收；新安装保持持续纠偏关闭，保留已有配置、服务身份和历史，路由器规则不变，必要密钥与系统权限由我完成。

[Agent 安装指南](INSTALL.md)覆盖正式包校验、首次本机配置、权限和真实后台验收；[手动安装](#无-ssh-安装)仍可使用。

## 持续双向纠偏（0.1.0）

同一设备、出口、错误类型与 TCP 443 在 10 分钟内出现至少 2 次新错误后，仅列为待核对。每轮由用户手动发起，按当前 DIRECT / JP / HK 三条路径分别取证。每轮每条路径测试目标 2 次、两个对照目标各 1 次，共 12 次 HTTPS HEAD；同一域名两轮至少相隔 30 秒，其他域名可在等待期间串行取证；证据最多保留 15 分钟。仅目标返回 HTTP 200–399、出口对照健康、节点与配置保持一致，才支持调整。

- 直连持续失败，JP/HK 均持续成功：精确 `DOMAIN` 规则指向逻辑代理组 `Proxies`，保留现有设备的 JP/HK 选择。
- JP/HK 均持续失败，直连持续成功：精确 `DOMAIN` 规则指向 `DIRECT`。
- 两路代理结论不一致、出口整体故障、私网目标、显式 DNS/hosts 策略、HTTP 拒绝、证据不足：不发布。
- 每天最多 24 轮普通探测（含初测与确认）、20 次新增调整（北京时间）。不同域名不再共用固定等待间隔，各轮到期后等待用户操作。三路 DNS 都没有公网地址冷却 24 小时，三路连接都失败冷却 6 小时，其他不确定结果冷却 30 分钟；冷却后需要新的真实错误。
- 已应用规则等待用户手动复验，独立于普通探测日额度。每次已应用调整最多手动复验 3 次（含后续回归复核），失败重试相隔 30 秒；尝试开始前持久化计数，进程重启不会重置。用完仍未完成时进入“需要处理”；用户手动“重新核对”才开启新一组复验，不重复发布。升级会恢复旧版因额度延至午夜的已应用复验，并保留回执与已知尝试次数。
- 发布前对比当前云端版本与路由器原始订阅，校验人工规则、设备策略及非规则配置。云端版本、终端加载、路径复验、真实设备新连接接收数据分别记录。仅收到链路数据不代表 App 登录、视频或业务成功。
- 回归需要两轮相反证据，只撤销本工具仍拥有的规则；人工覆盖、其他版本冲突或现场状态不明时停止并提示处理。撤回后冷却 24 小时。

自动分流纠偏默认关闭。必须显式设置 `correction.enabled=true` 且 `mode` 为 `observe`（只生成建议）或 `auto`（手动取证充分后允许自动发布、应用或撤回）才启用。原有暂停状态保留。每次初测、确认、复验或重试都需手动点击。认证同源 POST /api/correction/probe 必须携带当前记录的 domain、id、state、next，授权只对应这一轮。自动模式下已有发布事务可继续核对回执，复验等待手动发起，未复验事务会阻止后续发布。升级前检查未完成操作。重新启用前应核对既有待处理记录。

复验尝试及结果保存在纠偏记录中；普通探测日额度只统计新的初测/确认，既有历史日计数保守保留，不重新归类。界面区分探测日额度与发布日额度，显示下次处理时间和复验次数。

纠偏不复用旧版测速 API。随包附带的 `route-bridge` 在路由器通过 SSH 接收一次性请求；用同一 Mihomo 二进制启动短时、仅回环监听的隔离实例，固定现有 JP/HK 叶子节点，逐路解析并固定公网目标 IP，保持 TLS SNI/Host 与严格目标证书验证。不启动 TUN、不改主内核测速历史，不新增后台守护程序或远程轮询。DNS 响应保留消息、问题与公网地址校验，只对所需答案解码；无关 SOA 邮箱格式不会将 NXDOMAIN/无 A 地址误判为未知错误。当前桥接适配 ShellCrash 配置事务及 Mihomo v1.19.32；配置结构变化会停止应用，需重新验收。

### 配置与上线

普通安装无需 SSH；持续纠偏需要已配置、已核验主机密钥的路由器 SSH。包内 `router/route-bridge-linux-arm64` 适用于本次验收的 ARM64 路由器，另提供 Linux amd64。放到路由器上的私有可执行目录（例如 `/data/other/ShellCrash/tools/route-bridge`），文件权限 0700。桥接默认使用 `/data/other/ShellCrash`、`/tmp/ShellCrash/config.yaml` 和 `/tmp/ShellCrash/CrashCore`；其他布局必须用同一台路由器上的包装脚本明确传入路径。

Mac 安装器只更新本机应用，不会替换路由器上的桥接程序。已有持续纠偏配置升级到 0.1.1 时，DNS 负答案解析修复需在获得设备修改授权后另行更新相应架构的桥接程序，并备份旧程序、核对哈希和验证运行。

在 Mac 的私有 `config.json` 中添加下列对象，路径与主机名应取自本机配置：

```json
{
  "correction": {
    "enabled": false,
    "mode": "observe",
    "sshConfig": "/Users/yourname/.ssh/router.conf",
    "sshHost": "router",
    "bridgePath": "/data/other/ShellCrash/tools/route-bridge",
    "rulesURL": "https://rules.example.com",
    "profile": "home",
    "tokenFile": "/Users/yourname/Library/Application Support/RouteMonitor/rules-token.txt",
    "controls": ["www.baidu.com", "www.bing.com"]
  }
}
```

规则服务使用配套 `clash-subscription` 版本，配置 `ROUTE_MONITOR_TOKEN_SHA256` Secret 和 `ROUTE_MONITOR_PROFILE`，限制为单个配置的自动规则接口。独立随机 Token 仅保存在上面的本机文件，权限 0600；不要使用节点或订阅读取凭据代替。管理请求如需现有局域网 HTTP 代理，可另外配置无凭据的 `httpProxy`。配置文件不能包含带凭据 URL。先用观察模式验证授权、基线与候选预检，再在本机明确改为 `auto` 并重启服务。

自动规则优先级：人工规则在前，自动精确域名规则其次，上游规则随后。证据只覆盖 TCP 443，但发布的 `DOMAIN` 作用于该完整域名的全部端口/协议；不要把它作为 UDP、推送或业务可用性保证。其他订阅客户端仍按各自刷新设置获取版本，本程序只负责当前路由器的应用与读回。

旧历史不会在升级后变为纠偏任务。旧批量队列保持其原有暂停状态。SQLite 增量保存传输信息、证据、事务和回执，不重写旧事件；回退旧二进制不会继续纠偏，但已发布的规则需要另行按归属撤回。取消 `auto` 前应先暂停新增调整，并等待已开始的操作完成。

## 无 SSH 安装

1. 将 `RouteMonitor-macOS.zip` 传到 Mac mini，解压。
2. 双击 `安装.command`。首次填写路由器 API 地址（默认 `http://192.168.31.1:9999`）、现有代理管理密钥，再设置一个单独的页面访问密码（至少 12 字符）。输入密钥和密码时终端不会显示字符。
3. 浏览器会打开 `http://localhost:9780/`。用刚设置的页面密码登录。
4. 在其他设备使用 Mac mini 的局域网地址访问，例如 `http://192.168.31.81:9780/`。

安装包含 Apple Silicon 与 Intel 通用应用，不需要 Python、Node、Go 或 SSH。配置和密钥在目标 Mac 上输入；包内不含任何人的配置、浏览记录或凭据。应用使用 Apple 开发者证书签名，安装包未经 Apple 公证；若 macOS 要求确认开发者，需用户在系统界面处理，不应关闭 Gatekeeper。首次局域网访问若受系统防火墙阻止，需允许该程序的本地连接。

安装为当前用户 LaunchAgent：登录 Mac 后启动，退出登录后停止；休眠期间无法采集。不自动改变 Mac 的休眠设置。程序不应暴露公网，也不配置端口映射。

## 订阅断开时

连接快照和警告日志各自重连。首次启动立即连接，握手失败或建立后断开都会等待。前六次的基础等待依次为 1、2、4、8、16、30 秒，分别增加不到 20% 的随机延迟，之后每次等待 54 至 60 秒。连接持续满 60 秒后，下一次断线从第一档开始。退出服务会取消等待。重连只恢复原有订阅，不发起线路测试或更改节点。

同一进程持续运行期间，每条订阅任意一分钟最多拨号 6 次。控制器恢复后可能仍需等待当前退避结束。采集断开和恢复保留时间标记，连续握手失败只在首次及距上次记录至少一分钟时再记，不能把标记数量当作拨号总次数。离线期间无法补采。

## 看什么

- 从 Mihomo `/connections?interval=5000` WebSocket 接收连接快照；以连接 ID 去重。
- 从 `/logs?level=warning` 接收警告日志。不改变路由器日志等级。
- 历史保留 7 天，页面展示最近 24 小时最多 300 个域名（优先错误数），筛选、详细错误记录、手动复测。
- 实际出口保留 DIRECT / JP / HK；未识别的出口记 OTHER。设备以本机实际记录的源 IP 标识。
- 核心只报告外层 SubRules 时，展示原始外层规则，不能声称已知道子规则里的具体命中项。
- 连接计数不是请求数；错误计数与连接计数不是同一分母，不能算失败率。连接长时间存在不等于访问慢。
- 未识别域名和未解析警告分别计数；不保存原始日志、URL 路径、Cookie、业务请求内容。
- 绕过代理核心的设备不在覆盖范围内。5 秒快照之间结束的短连接可能遗漏；断网、休眠时无法补抓历史。

## 复测与建议

参考复测仅由用户手动开始，每轮 6 次测速调用：DIRECT、JP、HK 各 2 次。调用路由器 `/proxies/{name}/delay`，所以真正的出站请求发生在路由器。测试前读取 JP/HK 当前手动选择的叶子节点，不临时切换 selector。不支持自动选择组或嵌套组以避免不确定出口。

只测试最近 24 小时实际观察到的合法域名首页；检查监控机和路由器 DNS 结果，拒绝私网、fake-IP 和保留地址，不跟随重定向。DNS/解析校验失败会明确拒绝，不降级为任意 URL 代理。域名的 DNS 记录可能随时间变化，检查不是固定解析到同一地址的保证。

测速 API 会更新对应节点的测速历史与健康状态，但不会写入规则或改变 JP/HK 的手动选择。复测期间继续采集真实设备的错误。Mihomo URLTest 直接调用适配器，不经过普通入站分流警告路径；只解析带有效客户端源地址和端口的结构化错误，忽略无来源的合成日志。最多同时复测一个域名。Mihomo 开启 unified-delay 时，每次测速内部可能发送两次 HEAD。

- 直连 2 次失败且某个代理出口 2 次收到响应：建议检查代理规则，仍需在设备上验证业务。
- 直连及代理均收到响应，且直连总耗时超过代理 3 倍、平均每次差超过 1 秒：可考虑代理。
- 只出现被动错误：仅标记为待复测，不自动断言需要代理。
- 当前只观察到代理出口的域名，不因直连测试失败而建议再添加代理规则。
- HTTP 403/405/500 等也可能被 API 计为收到响应；无法获得具体响应码。结果仅代表探测层可达与耗时，**不代表登录、视频或 App 业务成功**。网络故障与 API 自身故障分别记“探测失败”和“无法判定”。

## 本地文件与停止

数据：`~/Library/Application Support/RouteMonitor/`，目录权限 0700，配置 0600。
应用：`~/Applications/Route Monitor.app`，固定标识 `local.route-monitor`。启动项通过 `AssociatedBundleIdentifiers` 关联本地网络授权；系统询问时允许 Route Monitor。终端检查通过不等于后台权限通过。
启动项：`~/Library/LaunchAgents/local.route-monitor.plist`。
运行日志：数据目录内 `logs/service.log`，每份约 1 MiB，保留一份轮转文件，权限 0600。只记录启动、退出及脱敏的健康变化，不保存密钥、Cookie、请求正文或原始流量日志。
安装程序等待后台连接、错误订阅和存储均健康后才报告完成。关闭安装终端或聊天不会停止服务；意外退出由 launchd 自动拉起。退出 macOS 登录或机器睡眠仍会暂停，重新登录后自动启动。
本机 `http://127.0.0.1:9780/healthz` 健康时返回 HTTP 200；连接断开、初始化未完成或快照超过 30 秒返回 503。仅接受回环地址请求，不返回配置或历史。
页面密码通过 PBKDF2-SHA256（200000 次迭代、独立盐）保存；页面只在通过密码登录后提供记录。不向浏览器提供路由器密钥。局域网 HTTP 不提供传输加密，适用于可信家庭网络。

停止并取消本次运行：

```sh
launchctl bootout "gui/$(id -u)" "$HOME/Library/LaunchAgents/local.route-monitor.plist"
```

再次启动：

```sh
launchctl bootstrap "gui/$(id -u)" "$HOME/Library/LaunchAgents/local.route-monitor.plist"
```

如需取消以后登录自启，可在停止后将该 plist 移出 LaunchAgents；历史目录可保留。升级重新运行安装脚本，保留配置及数据库。不提供自动清空历史按钮。

## 开发与验收

协作与合并规则见 [AGENTS.md](AGENTS.md) 和 [GitHub 协作规则](docs/github-governance.md)，正式包分发见 [发布流程](docs/releasing.md)。本地统一门禁为 `./qa/check.sh`；macOS 额外运行 `./qa/build-smoke.sh`。CI 不连接真实路由器、不使用签名私钥，也不等于安装或业务验收。

Go 1.26，`go test -race ./...`、`go vet ./...`、`CODESIGN_IDENTITY=本机Apple签名身份 ./build.sh`。构建不再默认为临时签名。安装器可设置 `ROUTE_MONITOR_NONINTERACTIVE=1` 跳过打开浏览器和回车等待，仍验证真实后台健康。Web 页面是内嵌的原生 HTML/CSS/JS，无第三方 CDN。

主要依据：Mihomo v1.19.32 的 `hub/route/connections.go`、`hub/route/server.go`、`hub/route/proxies.go`、`adapter/adapter.go` 与 https://wiki.metacubex.one/api/ 。

以下功能说明保留此前内测的演进记录，旧编号不代表已发布的 GitHub 版本；首个 GitHub Release 为 0.1.0。

## 已处理与新错误（内测 0.2.0）

域名行和详情中的“标记已处理”会将其从默认待处理清单隐藏；切换到“已处理”可查看，并可“恢复到清单”。已处理状态保存在本机 SQLite，重启仍保留，不删除原始错误和复测记录。

0.4.0起，仅新错误类型或出口会将域名带回待处理；已确认的同类重复错误、新连接、重复采样和手动复测不会重新打开它。新类型在同一秒出现也会识别。页面展示仍限最近24小时和每个视图最多300个域名，处理状态不随7天事件清理而重置。

Agent 可直接使用现有认证会话：

- `GET /api/state?view=active`（默认）、`view=handled`、`view=all`。每行包含 `handled`、`handledAt`、`errorRevision`、`newErrors`。
- `POST /api/handling`，JSON：`{"domain":"example.com","handled":true,"reason":"已核对，暂时保留现有出口","expectedErrorRevision":1}`。`handled:false` 撤销处理。错误修订号必须来自最新读取的行；期间若出现新错误，返回409，需重新读取并判断，不能盲目重试。
- 沿用 `/api/login` 及 HttpOnly 会话，同源校验不变。接口仅更改本工具处理状态，不更改路由器规则、节点、出口或订阅。

SQLite增量增加`domain_handling`，旧错误记录在首次打开时建立修订基线，之后仅对真正插入的新错误递增。并发标记与错误写入串行处理，防止旧页面误吞新错误。回退旧二进制会暂时忽略处理状态，但已有事件仍兼容；再次升级可恢复处理状态。

macOS 升级提示：0.5.2 起使用固定应用标识与 Apple 开发者签名。从旧版本迁移时可能需要重新允许 Route Monitor 的本地网络权限；后台若报告网络不可达，应检查该应用的系统隐私权限。不得修改系统权限数据库或关闭安全保护。配置和历史无需重置；旧应用升级时保存在数据目录内 `app-backup.*`，不再以临时前台服务代替后台安装验收。

### 错误分类修正（0.2.1）

只分析结构化日志中目标地址之后 `error:` 后的原因；域名、规则和策略名称不参与分类。原因中重复出现的主机名也不会因含 `dns`、`certificate` 或 `timeout` 等片段而误分类。DNS查询超时仍归为DNS解析错误，以区分解析阶段与连接阶段。

仅新捕获的错误使用新分类。旧历史未保存原始原因，无法可靠还原，保留原记录，不猜测重写；已处理状态也保持不变。

## 历史复测

旧版自动复测记录仍可查阅。关闭纠偏时不再启动旧版自动复测。批量任务仅接受用户手动提交，重启或采集失效后中断，不会续跑。

## 代理可达标记（0.3.1）

最新完整三路复测中，DIRECT两次明确失败，而JP或HK在同一节点两次均可达，列表和详情显示醒目的“建议走代理”，说明直连2/2失败及具体可达出口；两个出口均通过会同时列出。此类域名在待检查清单优先展示。当前仅观察到代理出口时显示“代理可达 · 已走代理”，不建议重复加规则。已处理清单保留“复测：代理可达”证据标记。

不完整批次、未知API结果、三路均失败、不同批次或节点混用不产生该标记。后续新一轮测试会重新判断，记录仍按现有24小时展示范围使用。标记仅为HEAD复测证据，不自动修改规则，不代表App业务成功。API行新增proxyEvidence（routes/time）和recommendProxy，Agent可据此识别。

## 处理原因与同类错误（0.4.0）

标记已处理必须填写1–300字处理原因，在已处理列表和详情中显示，并可编辑。历史标记没有原因时如实显示“历史标记，未填写原因”。原事件和复测记录保留。

处理时确认当时最近24小时已记录的错误类型及出口；后续同域名、同出口、同错误分类的重复错误继续入库计数，但保持已处理，也不累计自动复测触发门槛。不同设备或不同时间仍视为重复。只有新的错误类型/出口才重新回到待处理；一旦重新打开，后续重复不会把它重新隐藏。撤销处理会清除本次抑制签名和原因，恢复正常提醒。错误类型沿用结构化原因分类，未分类错误统一为“连接失败（未分类）”，不声称能够区分未保存的原始异常。

处理状态及签名不会随7天普通历史清理或服务重启重置。升级只为当时仍处于已处理的历史标记建立一次兼容签名，不自动处理待处理项，也不伪造原因。手动复测不会改变处理状态。

POST /api/handling 的handled=true请求新增必填reason字符串，例如 {"domain":"example.com","handled":true,"reason":"已检查，暂时保留现有出口","expectedErrorRevision":1}。handled=false撤销无需reason。错误修订号仍校验全部新记录，包括已抑制的重复，以防编辑原因时吞掉并发的新类型；409时须检查最新记录后重新确认。GET /api/state行新增handledReason。

## 每路两次与批量补测（0.5.0）

新复测每路2次，共6次测速调用。一个域名的三路可以并行，每路内部顺序执行两次；始终只测一个域名。旧三次记录保留并按3/3判断，新记录按2/2判断，不把旧未完成批次误判成两次完整批次。

认证后POST /api/probe-pending会创建一次性批量任务，快照最近24小时有真实错误日志、未处理且没有完整三路结果的域名，不受界面300条限制。任务逐一复核资格并复测，已处理/已有完整结果会跳过；DNS不存在、非公网或不可验证目标会保存明确原因。任务在中断后需重新手动发起。

## 真实报错清单（0.5.1）

默认“报错待处理”只纳入最近24小时出现真实核心错误日志且未处理的域名，普通连接与HTTPS探测结果不能独立让域名入选。“全部观察”保留普通连接、错误、处理状态及历史复测；已处理视图不变。没有真实错误的域名，其探测差异仅作参考，不计入“值得检查”或“只看待检查”。筛选在服务端300条限制之前执行，不丢失报错域名的普通连接统计。

主动批量补测只为上述真实报错域名中没有完整结果者建立队列，并在执行前重新检查同样条件。手动三路复测仍比较DIRECT、JP、HK，每路2次；代理域名的DIRECT探测只是对比试验，不表示实际流量走直连。历史探测不删除，暂停的批量队列不会因升级恢复。

## 许可证

本项目源码采用 [MIT License](LICENSE)。

第三方 Go 依赖与 Go 运行时遵循各自许可证，构建脚本会汇总到分发包的 `THIRD_PARTY_NOTICES.txt`；网站字体遵循各自的 [SIL Open Font License](https://route-monitor.timmyagentic.si/brand/fonts/INSTRUMENT-SANS-LICENSE.txt)。

## 独立线路观测与纠偏诊断

`route-monitor -diagnose` 只读查询现有 history.db，返回当前文件配置的纠偏模式、暂停状态、近七天普通探测完成/失败数、最近原因、发布尝试和应用、复验事件计数。运行服务的回环 `/healthz` 也带有 correction 对象。HTTP 状态与 ok 仍表示采集健康。discovery 的 failed 表示七天有失败而没有完成，mixed 表示两者都有，completed 表示探测流程完成，no_evidence 和 unknown 分别表示没有结果和读取失败。没有发布尝试不能证明发布接口健康。

桥接程序支持 IN-NAME / IN-TYPE 及其 AND 组合。内核读取错误、规则语法不支持、实际不一致分别报告并停止。混合 DNS 环境可显式启用 `correction.routerDNS: true`（JSON 布尔值），先更新桥接并用 observe 验证。默认逐路 DoH 不变。新模式通过已认证的运行内核 DNS 查询遵循其规则集，检查问题、响应和全部 A 地址，固定同一公网地址对比三路。单域名、后缀、通配覆盖和 hosts 限制仍有效。共用解析只验证解析之后的差异，不能证明各路 DNS 健康。需要专用 proxy-server-nameserver。失败时不切换解析器，不混用两种模式的证据。

### 固定出口的中转对照

单独准备权限 0600 的本机 JSON，使用受信任的绝对路径。示例 IP 为文档占位，需使用实际公网 IPv4。以具名固定 IP 出口及零至六个独立中转为限。请提供能返回真实公网地址的 DNS 服务器，域名中转以 Trojan 为验收对象。

```json
{"profile":"/absolute/path/clash-verge.yaml","core":"/absolute/path/verge-mihomo","interface":"en0","resolver":"192.168.1.1","location":"home","exit":"Fixed","expectedIP":"203.0.113.1","relays":["Hop A","Hop B"]}
```

```sh
route-monitor -data "$HOME/Library/Application Support/RouteMonitor" -quality "$HOME/paths.json"
route-monitor -data "$HOME/Library/Application Support/RouteMonitor" -quality-report 168h
```

每次采样启动一次临时 Mihomo，节点参数经标准输入传递，使用本机回环短时监听。请仅在受信任的单用户环境运行。移除固定出口的原有中转作为基线，每个候选单独连接同一出口。并发比较到 www.cloudflare.com 和 chatgpt.com 的 HTTPS /cdn-cgi/trace，单请求 8 秒，不跟随跳转，不带登录信息。输出累计 TLS 就绪、首字节、总耗时（毫秒，0 表示未观测）、HTTP 状态与出口核验结果。失败阶段仅描述客户端所见，内核提前关闭隧道会显示 transport_error。探测不代表模型推理成功，不更改选择器或触发纠偏。

quality.db 独立保存 90 天，写入时清除更早的线路样本，不操作 history.db。按观测位置、路径、端点指纹、目标分组。指纹只含接口、节点类型、地址和端口。统计仅涵盖已完成采样批次，未运行、休眠、配置或启动失败时缺测；采样命令退出非零需单独检查。Verified 仅计 HTTP 200 且出口匹配。总耗时分位数只用通过核验的样本，P95 至少 20 条、P99 至少 100 条。原始时间戳为 Unix 秒。只允许用户主动发起，不配置定时任务。

可选手动入口 `tools/manual_quality.py` 与 `route-monitor`、`paths.json` 放在同一私有目录，使用系统 Python 3。将脚本链接为 `route-quality` 后，`route-quality menu` 打开菜单，`route-quality report` 离线读取最近 90 天，只有选择 1 或执行 `route-quality test` 才启动一轮。此入口不注册计划，不要求更换现有服务。路径由本地 JSON 指定，不跟随正式内核的订阅切换。

### 固定出口与触发审计（本地候选）

自动纠偏保留 DIRECT 与 Proxies 两个方向。固定域名默认覆盖 openai.com、chatgpt.com、oaistatic.com、oaiusercontent.com、claude.ai、claude.com、anthropic.com 及子域名。可用 `correction.protectedSuffixes` 追加小写域名数组，按标签边界匹配，不含通配符。命中后不启动新的纠偏探测，尚未发送的变更停止，已经发送的事务需要检查回执。既有人工规则仍优先，原订阅中指定具体出口的 DOMAIN、DOMAIN-SUFFIX、DOMAIN-KEYWORD 规则还会在桥接预检时阻止覆盖。用户手动参考复测独立，不改规则。

发布前重新读取路由器快照，所有手动选择组都参与快照及加载后一致性检查。只接受一条目标 DOMAIN 规则的新增或撤销，保留其他规则顺序与节点、中转和设备策略。混合 DNS 生成器可同步在 sc-proxy-domains 的有序列表里增删同一域名。不会请求代理选择接口。热加载取决于内核保留选择，回读异常会停止并尝试回退；用户同时改变配置时仍需要人工检查。

近七天探测记录保存触发类型、时间、域名、响应样本数及错误阶段，页面显示最新 50 项。桥接检查失败未向目标发起本轮请求。探测中断时实际请求量可能未知。历史版本没有阶段记录，不能用错误数推算实际请求量。旧版规则不一致导致待处理的未发送记录须在十分钟后出现新故障才可重试。启用混合 DNS 需要配套桥接和显式 routerDNS 设置，单独替换 Mac 程序不能修复路由器。浏览器只能暂停或继续，不能打开自动发布。独立线路观测仍仅由用户手动运行。
