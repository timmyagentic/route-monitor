# Route Monitor 查询契约 v1

以 Skill 目录为工作目录。原生命令为 `route-monitor -query 操作 [参数]`，`-query` 必须在第一位。默认库位于 `~/Library/Application Support/RouteMonitor/history.db`。除 capabilities 外可用 `--database 文件` 指定已有库。读取 v0.2.0 历史无需启动或迁移。程序不会查询远程服务。不要向命令行传递凭据。

## 示例

```sh
scripts/monitor.sh coverage --since 24h
scripts/monitor.sh errors --start 2026-01-01T01:00:00+08:00 --end 2026-01-01T02:00:00+08:00 --group-by device,domain,route,error
scripts/monitor.sh errors --since 7d --device 192.0.2.7 --domain example.org --limit 20
scripts/monitor.sh connections --window overlap --since 1h --hop 'example relay' --network tcp --port 443
scripts/monitor.sh events --since 7d --route JP --limit 50 --offset 0
scripts/monitor.sh evidence --id 'conn:example-id'
```

- `capabilities` 不打开数据库。它列出本次使用的查询程序能力。程序版本和数据库记录的采集版本可能不同。
- `health` 返回最近的本地记录和快照年龄。不能由此断言当前服务存活、路由器在线或业务正常。
- `events`、`connections`、`errors` 返回明细。按 `kind device domain route node rule network port error destination_ip hop` 进行精确匹配，多条件取交集。kind 取 connection 或 error。hop 匹配完整链的任一元素，其他条件均可作逗号分隔的 `--group-by` 维度。分组返回记录条数及首末首次观测时间，按数量降序、分组键升序。明细按 first_seen、id 升序。
- `evidence --id` 不限时间，直接返回单条记录。found 为 false 表示库内未找到，可能已过期。发生查询错误时退出码非零且 ok 为 false，不能当作空结果。
- `coverage` 默认返回所有采集标记。用 `--stream connections|logs|storage|service` 筛选标记，汇总仍针对整个时间窗。按 ts、seq 升序。records 在 frame 中指本帧解析条数（可重复出现），在 write_failed 中指未提交的事务数。

## 时间和分页

范围为左闭右开，接受 Unix 秒或整秒 RFC 3339。默认最近 24 小时。`--since 30m|24h|7d` 与 `--start` 互斥，1d 按 24 小时计算。按观测时的 Mac 时钟记录。默认 `--window first` 用首次观测时间。overlap 取首末观测区间重叠，末次时间缺失时只用首次，不能证明区间中连续在线。累计计数可能包含窗口之外的流量。

明细、分组和标记用 `--limit 1..500`（默认 100）和 `--offset`。翻页时固定返回的 query.start、query.end_exclusive 为 --start 和 --end，并保持所有条件，使用 pagination.next_offset 直到为空。每个调用读取单个 SQLite 快照，不同调用之间可能新增或过期。严格重放应使用已授权的一致备份。原始事件及覆盖标记沿用约七天的滚动窗口。

## 证据和缺口

- 所有时间均为 Unix 秒。started_at 是内核报告的连接开始，first_seen / last_seen 是本机首次与最后观测。未观察到关闭原因。context_at 和 run 表示开始留存扩展上下文的时间与运行实例。旧行可能只有部分字段。null 表示未记录或不可用。provenance 为 legacy 的行缺少新版上下文；observed 表示已记录上下文，不保证字段齐全。历史不反推。
- stream 为 connections 时，来源为约每五秒一次的 Mihomo 快照。短连接可能完全遗漏。node 取内核链首项，可能是 DIRECT 等标签。chain 保留观测顺序及各跳，不证明物理中转或配置意图。route 是标准化出口，OTHER 表示未识别。upload_bytes、download_bytes 是该 ID 观测到的最大累计值。IP 可能是映射地址。网络、端口、嗅探域名、入站名称均取已有元数据。
- stream 为 logs 时，来源为带实际源地址的 dial 警告或错误，reported_route 为日志中的策略名。禁止把同期其他连接的节点赋给这条错误。reason_fragments 只从原因部分截取允许的诊断短语，不保存完整错误文本，缺失表示没有安全匹配。部分敏感标签替换为 [redacted]。
- coverage.status 为 unknown 时没有足够覆盖记录。partial 表示观测间隙、连接或写入异常、订阅缺失、未解析帧等。observed 表示窗口有快照且未见上述信号，不承诺全量或网络健康。gap_intervals 包括窗口边界到首末快照、相邻快照超过 10 秒的间隔，最多展示前 100 段，另有总数和截断标志。无快照时无法计算间隔。断开与恢复由时间线给出。安静的警告流没有独立心跳，logs_open 仅表示当时的订阅状态。未解析的警告也可能与连接无关。写入失败在下次成功提交时补记，进程意外终止可能没有结束标记。

从 0.3.1 起，同一订阅连续握手失败时，首次记录 connect_failed，之后至少隔一分钟才再记录，重新连上后重新计数。connected / disconnected 仍按实际连接变化记录。interruptions 是中断相关标记数，不能据此还原重拨总次数。

## 被动历史扩展

仅在 capabilities 有对应操作时使用。明细或覆盖记录的保留窗口约为七天。history_schema 为 false 时没有可查询的扩展历史，不能将空结果当作零。例子中的相对时间在翻页时换成绝对起止时间。

```sh
scripts/monitor.sh rollups --bucket hour --since 24h --kind error --route DIRECT
scripts/monitor.sh rollups --bucket day --since 30d --kind sampling
scripts/monitor.sh timeline --since 2h --stream storage
scripts/monitor.sh runtime --since 1h
scripts/monitor.sh storage
```

- rollups 使用与窗口相交的完整 UTC 小时或日，按 kind、route、error 分组。first_seen 是首次写入明细的事件数，observations 是解析出的观测次数，重复快照中的同一连接可出现多次。omitted_observations 是省略明细的观测次数，不能作为独立连接数。backfilled 是从升级时仍存在的明细重建的数量，计入 first_seen。仅有回填时 observations 为空，混合时只包含新版记录的观测。两者都不能代表请求次数或成功率。
- 另查 --kind sampling 获取小时或日的快照、空帧、日志订阅状态、已解析警告、未解析帧、中断、写失败和省略计数。无数据的时间桶不补零。历史中没有记录的丢失事件无法重建。
- timeline 返回带运行实例的启停、连接、断开、失败、retry_wait 计划等待毫秒、存储模式和恢复记录。snapshot_gap 与 recovered 包含 previous_ts 到 ts 的区间，只要相交即可返回，即使恢复时刻在查询结束之后。间隔是观测空白，不能直接推断网络断开。中断期间的写失败总数归到首次失败时间，进程异常退出可能没有恢复行。
- runtime 返回相交的完整分钟和运行实例。heap_bytes、wal_bytes、进程累计 cpu_ms 在该分钟首次回调时读取。free_bytes 为最低可用量，used_bytes 为观测到的有效页峰值。frame_bytes 统计成功记录的输入帧字节，max_parse_us 和 max_store_us 为解析和提交前写入路径的耗时峰值，后者包括等待写锁，不含最终提交。没有回调就没有新记录。
- storage 仅查本地库、所在卷和最近状态。full、budget、low_disk、critical_disk、space_unknown 分别对应正常、明细额度、低空间、临界空间、可用空间未知。coverage 的 omitted_observations、paused_writes、storage_gap 与 detail_window_exceeded 联合说明缺失。长时间查询中 coverage 仅代表仍留存的短期详细覆盖记录。
