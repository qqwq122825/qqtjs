# 本地占位 Worker 契约 v1

当前实现以需求方最后指定的 S1 → F1 → S2 → F2 → S3、扁平 POST、GET 为准。以下都是测试字段和合成数据，没有身份、凭证、设备或结算含义。仅面向隔离环境。数值示例为随附验收实测；大小、时限和取值范围是协议配置，不是吞吐结论。

## 单进程与双进程

宝塔版 main.go 在同一进程内直接注入 compute.Worker，不开 8081；使用相同的 HTTP/WS 路径和字段。网关字节中继只涉及原双进程部署。单进程和双进程网关的 /panel、/api/stats、/metrics 都受面板密码保护；双进程 Worker 的内部采样接口仅供本机网关使用。根程序默认运行 Go 内核 internal/kernel/reference.go:Run，可选 Rust 内核 rust-worker/lib.rs:work_block。压测入口为同一程序的 bench 子命令，不是 HTTP 暴露的远程发压接口。

## 1. 固定传输边界

| 网关与 Worker 同路径 | 方向与内容 |
|---|---|
| POST /v3/get_headers | 一次 JSON 请求、一次 JSON 响应。HTTP 状态表示成功或失败。 |
| GET /v3/client_info | 一次无 body 请求，一次 JSON 响应。 |
| GET /v3/provisioning_session（升级） | WebSocket UTF-8 文本；服务端先说话。每条前端连接固定一条后端连接。 |
| GET /healthz | 返回 200，进程存活。不是依赖就绪承诺。 |
| GET /api/stats | 返回进程只读采样。压力面板使用，不经过计算路径。 |

POST 请求和 HTTP 响应的 **body 字节**、WS 每条完整文本消息的 **payload 字节** 在网关不作 JSON 解析、改写、排序或封装。HTTP 只转发约定方法、路径和 body，不透传任意请求头、查询串或 Cookie。传输头由每一跳生成；HTTP 成功和错误都设置 Cache-Control: no-store。WS 帧分片边界、掩码、ping/pong 按每一跳处理，不能把帧头当作应用数据。网关不生成 S1，不保留计算状态，不尝试重放。

## 2. 占位测试协议 · 字段表

| 字段 | 类型 / 限制 | 规则 |
|---|---|---|
| id、blob | 非空 UTF-8 字符串，各至多 8192 字节，仍受总包限制 | 仅占位输入，不查询任何库，不要求预注册；可用普通测试字符串。 |
| X-Field-A | JSON 字符串 | POST 原样返回 id；WS 为 Worker 在 S1 提供的测试常量 demo-07。 |
| X-Field-B | JSON 字符串 | POST 原样返回 blob；WS 为 F1 提交的值，S2、S3 原样返回。 |
| X-Field-C | JSON 字符串 | F2 提交，S3 原样返回。WS 的 B/C 限制同 id。 |
| step | 区分大小写的字符串 | S1、F1、S2、F2、S3，方向见下。 |
| result | 整数 | 本步的合成计算结果。S2 的整数直接用于下一步计算。 |
| workload | 可选字符串 | small / medium / large，默认 small；分别为 2048 / 250000 / 4000000 次循环。 |
| iterations | 可选整数 | 自定义 1–10000000 次，不与 workload 同用。 |
| delay_ms | 可选整数 | 0–3000，默认 0；每次计算前占槽等待，可取消。 |
| a、b、echo | 独立兼容测试输入 | 仅在下述校准 POST 中使用，不能混入 id/blob 请求。 |

X-Field-A/B/C 是 JSON 键，不是 HTTP 头。大小写、连字符严格匹配。Worker 拒绝重复键、未知键、显式 null 和不合顺序的消息。字符串按解码后的值回显，Worker 生成 JSON 时可改变转义写法；网关对已有报文不作二次序列化。

### POST /v3/get_headers 与 GET /v3/client_info

```text
POST /v3/get_headers
{"id":"demo-07","blob":"sample-data"}
200
{"X-Field-A":"demo-07","X-Field-B":"sample-data","result":941747143}

GET /v3/client_info
200
{"a":"sample-a","b":"sample-b"}
```

主 POST 成功体**只有**表中三个键，顺序不作承诺；计算量由请求指定，不向这个响应添加 status、data、engine 或元数据。GET 只有 a、b。可选校准调用仍支持早期需求：POST /v3/get_headers 传两个 int32 与最长 1024 字节的 echo，如 `{"a":7,"b":11,"echo":"测试-42"}`，返回 `{"echo":"测试-42","engine":"reference","iterations":2048,"result":805657383,"workload":"small"}`。这是独立测试分支，不改变主协议。

### WS /v3/provisioning_session · 必须先收 S1

```text
收  {"X-Field-A":"demo-07","step":"S1"}
发  {"X-Field-B":"sample-data","step":"F1"}
收  {"X-Field-A":"demo-07","X-Field-B":"sample-data","result":941747143,"step":"S2"}
发  {"X-Field-C":"finish","step":"F2"}
收  {"X-Field-A":"demo-07","X-Field-B":"sample-data","X-Field-C":"finish","result":796707873,"step":"S3"}
收  close 1000
```

每个 F 帧可独立加 workload、iterations（二选一）和 delay_ms。单连接串行，一个未答复请求；S1 不消耗计算槽。F1 成功才保存 B 和中间结果；F2 从**本连接**取回结果作为下一轮操作数，不信任客户端提供的历史值。完成、断开、错序、超时均结束本会话；重连从 S1 开始。断开后释放连接和会话引用；若 Worker 正在同步处理一个 WS 消息，最迟在本步截止时释放，不承诺瞬时中断。退出时停止新准入，限时等在途、关闭空闲连接。进程退出不持久化会话。

### 确定性计算（仅验证占位实现）

输入字符串的操作数为 UTF-8 各字节无符号求和。POST 为 (id, blob) 的字节和；F1 为 (S1.A, F1.B) 的字节和；F2 为 (S2.result, F2.C 字节和)。校准 POST 直接用 a、b。使用 64 位整数；初值先对 M = 1000000007 取非负余数。循环 i 从 1 到 n，按下列顺序更新：

```text
x = (1664525*x + y + 1013904223) mod M
y = (22695477*y + x + i) mod M    # 使用本轮新 x
result = (x + y) mod M            # 完成所有轮次后
```

它只产生可重复的 CPU 负载，不是安全算法；不同输入可产生相同结果。压测以固定向量断言，不在每个客户端请求上重算。

## 3. 边界、失败和统计

- 默认 HTTP 请求 16 KiB、网关接收的 Worker HTTP 响应 64 KiB；WS 每条消息 64 KiB。空闲 30 s，总时长 5 min，Worker 每步 5 s、网关每步 6 s。HTTP 请求取消随上下文传递；计算定期检查取消。不做应用重试。
- **网关缺省不按速率、CPU、在途或 WS 会话数限流**。0 代表仅计数。Worker 默认 32 个计算槽、512 条 WS 会话；没有应用等待队列。底层 TCP、FD、报文和时间边界不取消。
- HTTP 输入不合法 400；读超时 408；过大 413；Worker 满或 WS 握手满 429，Retry-After: 1；依赖故障 502、退出中 503、超时 504。错误体为 `{"status":429,"error":"busy","retry_after":1}` 这类独立对象；不是成功消息的外壳。
- WS 升级后不发送伪造的 HTTP 响应：正常 1000，退出 1001，二进制 1003，字段/顺序/空闲不合规 1008，超长 1009，依赖错误 1011，过载 1013（reason: retry_after=1，统计为 429），步超时 4004（统计为 504）。不能透明恢复或静默重放。
- 统计以完成的 HTTP 调用与 WS 客户端消息为单位；S1、握手、控制帧和面板请求不是计算请求。每进程 local_429 表示本地拒绝，upstream_429 表示收到后端拒绝，两项也包含握手拒绝，不能再和 totals.rejected 累加。面板每秒取一次 Worker 的 /api/stats，主要字段为 at（Unix 秒）、limit、inflight、sessions、max_sessions、avg_ms、cpu_pct、rss_bytes、goroutines、connections、fd、go_procs。无采样显示不可用，不阻塞计算。

## 4. 唯一替换边界

| 需求方后续替换点 | 本版文件 / 符号 |
|---|---|
| POST 取头的字段映射、GET 返回值 | internal/compute/protocol.go → Worker.HTTP，分别替换 POST 和 GET 分支 |
| WS 计算/结算、首帧、跨步上下文 | 同文件 Worker.Open、session、session.exchange；状态只属于本条连接 |
| 占位 CPU 内核 | mock-worker/main.go → run；alt-worker/main.go → blocks 是第二份实现 |
| 整个 Worker 进程 | 按上述 HTTP/WS、关闭码和采样契约独立实现；同址替换，或设置 WORKER_URL 后启动 |

网关只认传输边界，面板只认统计字段。压测框架通过独立 JSON 场景文件读发包和预期值；如测试样例换名，只换样例数据。保持上述规则时，不改网关、面板或压测框架。当前没有真实接口、真实上游或账号逻辑。

接待层的 IP 白名单在业务处理器前检查。被拦截的 HTTP 请求或 WS 握手返回 403（ip_denied），不会转发给 Worker；这不是 WS 关闭码。已升级的连接和 Worker 内部契约不变。
