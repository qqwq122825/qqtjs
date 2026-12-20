# 本地占位 Worker 契约 v1

以下占位协议仅适用于 `-tags mockworker`，以需求方最后指定的 S1 → F1 → S2 → F2 → S3、扁平 POST、GET 为准。以下都是测试字段和合成数据，没有身份、凭证、设备或结算含义。仅面向隔离环境。数值示例为随附验收实测；大小、时限和取值范围是协议配置，不是吞吐结论。

## 单进程（默认）与双进程（历史/联调）

宝塔版 main.go 在同一进程内通过 worker.New() 注入后端，不开 8081。默认版本通过 cgo 调用 Rust，和占位版共用路由，但业务字段不同。网关字节中继只涉及原双进程部署。单进程和双进程网关的 /panel、/api/stats、/metrics 都受面板密码保护；双进程 Worker 的内部采样接口仅供本机网关使用。占位版默认运行 Go 内核 internal/kernel/reference.go:Run，可选 Rust 内核 rust-worker/lib.rs:work_block。压测入口为同一程序的 bench 子命令，不是 HTTP 暴露的远程发压接口。

## 1. 固定传输边界

| 网关与 Worker 同路径 | 方向与内容 |
|---|---|
| POST /v3/get_headers | 一次 JSON 请求、一次 JSON 响应。HTTP 状态表示成功或失败。 |
| GET /v3/client_info | 一次无 body 请求，一次 JSON 响应。 |
| GET /v3/provisioning_session（升级） | WebSocket UTF-8 文本；服务端先说话。每条前端连接固定一条后端连接。 |
| GET /healthz | 返回 200，进程存活。不是依赖就绪承诺。 |
| GET /api/stats | 只读 JSON 采样，单文件版和网关需先登录面板。 |
| GET /metrics | Prometheus 指标，单文件版和网关需先登录面板。 |

管理端点不是业务转发路径。浏览器在同一来源登录 `/panel` 后再查看统计；程序先 `POST /panel/login`，表单字段 `password`，收到 303 后携 Cookie 读取。已配置密码、来源允许但缺少 Cookie 时返回 `401 login required`。见 [README 登录示例](README.md#查看统计先登录面板)。历史模式 Worker 自身的内部采样只供本机网关使用，不向公网开放。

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
- **网关缺省不按速率、CPU、在途或 WS 会话数限流**。0 代表仅计数。Worker 计算槽默认 = 本机可用核数（`GOMAXPROCS(0)`，1..128）、512 条 WS 会话；没有应用等待队列。底层 TCP、FD、报文和时间边界不取消。
- HTTP 输入不合法 400；读超时 408；过大 413；Worker 满或 WS 握手满 429，Retry-After: 1；依赖故障 502、退出中 503、超时 504。错误体为 `{"status":429,"error":"busy","retry_after":1}` 这类独立对象；不是成功消息的外壳。
- WS 升级后不发送伪造的 HTTP 响应：正常 1000，退出 1001，二进制 1003，字段/顺序/空闲不合规 1008，超长 1009，依赖错误 1011，过载 1013（reason: retry_after=1，统计为 429），步超时 4004（统计为 504）。不能透明恢复或静默重放。
- 统计以完成的 HTTP 调用与 WS 客户端消息为单位；S1、握手、控制帧和面板请求不是计算请求。每进程 local_429 表示本地拒绝，upstream_429 表示收到后端拒绝，两项也包含握手拒绝，不能再和 totals.rejected 累加。面板每秒取一次 Worker 的 /api/stats，主要字段为 at（Unix 秒）、limit、inflight、sessions、max_sessions、avg_ms、cpu_pct、rss_bytes、goroutines、connections、fd、go_procs。无采样显示不可用，不阻塞计算。

## 4. Worker 替换边界

[internal/worker/custom.go](internal/worker/custom.go) 通过 `native_cgo.go` 调用 `rust-anisette/` 内的实现；占位版用 `-tags mockworker` 选择（互斥的 Go 构建标签）。单文件入口和独立 Worker 入口都调用 `worker.New()`；无需改入口、网关或启动脚本。

| 归属 | 文件 / 符号 | 冻结后怎么处理 |
|---|---|---|
| 自定义实现 | `internal/worker/custom.go` → `Worker.HTTP`、`Worker.Open`、`session.exchange` 和单连接状态 | 唯一预留的实现区。可在这里定义自己的协议类型，不在基础设施里解析业务字段。 |
| 保留的占位实现 | `internal/worker/mock.go`、`internal/compute/protocol.go`、`internal/kernel/`、`rust-worker/`、`alt-worker/` | 保持不动，作为回归和压测对照。Rust 标签只替换占位计算内核。 |
| 入口与传输 | `main.go`、`mock-worker/main.go`、`internal/transport/`、`gateway/` | 固定路径、HTTP/WS 封装、超时、连接、槽位、取消、关闭码和转发；不写业务。 |
| 运维与压测 | `internal/panel/`、`internal/monitor/`、`internal/load/`、`bench/main.go`、`run.sh`、`accept.sh` | 保持不动。测试数据发生变化时另给 `-scenario` 指定 JSON 文件，不修改驱动或覆盖默认夹具。 |

### 4.1 三个实现点

1. `Worker.HTTP(ctx, method, raw) transport.Reply`：处理一次 GET 或 POST；返回状态码和已编码响应 body。不要持有跨请求可变会话状态。
2. `Worker.Open(ctx) (transport.Session, int)`：在 WS 升级**前**调用；失败返回 `nil, HTTP错误码`。成功时为每个连接创建独立的 `session`，把首帧交给 `transport.Dialogue.Hello`，将 `Next` 绑定到该连接的 `session.exchange`，并返回状态 0。
3. `(*session).exchange(ctx, raw) transport.Reply`：一条客户端业务消息对应一次调用；只在当前对象保留下一步所需状态，最后一条成功响应设 `End=true`。遵守 ctx 取消和超时；不要自己接管套接字、重新计数或重复关闭连接。

### 4.2 切换、验证与退回

| 构建命令（仓库根目录） | 用途 |
|---|---|
| `./build-bt.sh --cgo` | **默认真实实现**；在目标 Linux 机器编译，见 [构建与运行](README.md#linux-原生构建)。 |
| `go build -tags mockworker -o bin/qqtjs-mock .` | 占位版，保留第 2 节的字段、序列和确定性结果（回归/压测对照）。 |
| `go build -tags mockworker -o bin/qqtjs-mock-worker ./mock-worker` | 占位独立 Worker（仅历史/联调模式），用原有 `WORKER_URL` 接入网关。 |

真实实现使用进程内引擎，运行时需提供 `-adi-binary` 或设置 `QQTJS_ADI_BINARY`。关闭 cgo 后不提供引擎；占位版（`-tags mockworker`）保留原来的字段、序列与确定性结果。旧的 `-tags customworker` 仍可编译，等价于默认，可不再使用。

`skeleton-v1.0.0` 是 Git 冻结标签，不是 Go 构建标签。原占位协议回归使用 `-tags mockworker`，空实现不能作为生产就绪或占位压测通过的依据。

接待层的 IP 白名单在业务处理器前检查。被拦截的 HTTP 请求或 WS 握手返回 403（ip_denied），不会转发给 Worker；这不是 WS 关闭码。已升级的连接和 Worker 内部契约不变。
