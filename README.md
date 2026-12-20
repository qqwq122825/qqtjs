# qqtjs · 接待服务骨架

> **换服务器或更新版本？** 看 [宝塔图形化部署与换机手册](DEPLOY-BAOTA.md)，按表填写项目参数、迁移白名单并验收。

**单进程、单端口（8090）**。默认 Worker 通过 cgo 调用进程内的 Rust 引擎，无需另启 Worker。占位版使用 `-tags mockworker`，只用于回归和压测。见 [Worker 边界](WORKER-CONTRACT.md#4-worker-替换边界)。

## Linux 原生构建

在**目标 Linux 服务器**的仓库根目录执行。需要 Go ≥ 1.23、Rust ≥ 1.95（rustc、cargo）、CMake、Make 或 Ninja、clang 或 gcc、ar 和 libclang 开发库（即使选用 gcc，bindgen 也需要 libclang）。首次构建需能下载 Go 和 Cargo 依赖。

```sh
./build-bt.sh --cgo
```

等价的分步命令：

```sh
./build-anisette.sh
CGO_ENABLED=1 go build -trimpath -ldflags="-s -w -X main.defaultHost=0.0.0.0" -o bin/qqtjs .
```

[独立 Rust 工作区](rust-anisette/Cargo.toml)包含 `anisette`、`adi-macos` 和 `anisette-ffi`。第一步按 `Cargo.lock` 编译，在 `bin/` 生成 `libanisette_ffi.a`。macOS 构建会用 Perl 把残留的 Mach-O 段名 `__LLVM` 等长替换为 `__LVMX`，不改 Cargo 原件；Linux 直接使用 ELF 归档。第二步链接生成 `bin/qqtjs`，默认监听 `0.0.0.0:8090`。静态库只在链接时使用，更新 Rust 源码后须重新执行两步。

`--cgo` 只构建本机系统与架构，不要把 macOS 的库拷给 Linux。原来的 `./build-bt.sh [输出目录]` 仍可交叉编译 Linux amd64、arm64，默认输出到 `bin/linux/<架构>/qqtjs`。**这两个版本关闭了 cgo，没有进程内引擎**，传入 `-adi-binary` 也不能启用它。

## 运行：指定 ADI 文件

构建不需要 Apple 二进制，仓库也不包含它。运行时提供与 [adi-macos 固定校验值](rust-anisette/crates/adi-macos/src/lib.rs) 匹配、服务用户可读的文件。以下两种方式任选一种：

```sh
./bin/qqtjs -adi-binary /www/server/qqtjs-data/CoreADI-26.x86_64
# 或在宝塔项目的环境变量中设置 QQTJS_ADI_BINARY
QQTJS_ADI_BINARY=/www/server/qqtjs-data/CoreADI-26.x86_64 ./bin/qqtjs
```

`-adi-binary` 优先于环境变量。两者都未设置时，按**进程工作目录**依次查找 `CoreADI-26.x86_64`、`assets/CoreADI-26.x86_64`、`bin/CoreADI-26.x86_64`。宝塔建议用绝对路径。引擎在首次使用时初始化一次；缺文件、权限不足或校验不通过时，`/healthz` 仍可能正常而 `/v3/client_info` 返回 503。修正后重启进程再检查。

| 运行方式 | 实际默认值 | 如何调整 |
|---|---|---|
| **宝塔单文件版（推荐）** | **`-slots` 默认= 本机可用核数（GOMAXPROCS(0)，1..128）、`-sessions 512`**，单端口 8090 | 自动按核数取槽位；要手工指定再在项目执行命令末尾加 `-slots N`。不要设置为 0；这里不读取 INFLIGHT / EDGE_SESSIONS。 |
| 双进程网关（历史/联调） | `INFLIGHT=0`、`EDGE_SESSIONS=0` | **0 只是计数**，不按这两项拦截，不代表关闭服务或取消 Worker 的保护。 |
| 双进程 Worker（历史/联调） | `SLOTS=32`、`SESSIONS=512` | 由 run.sh 传给 Worker。默认 8081 仅内部使用。 |

槽位表示同时执行的计算，不是每秒能完成的请求数。连接、超时、报文大小、IP 策略等独立生效。切勿把 `./run.sh start` 与同端口的单文件版同时启动。

## 宝塔部署

1. 首次将仓库克隆到独立目录。更新时在仓库根目录执行 `git pull --ff-only origin main`，再执行 `./build-bt.sh --cgo`，成功后才重启。不要将源码目录当作静态网站根目录。
2. 在宝塔「网站 → Go项目 → 添加项目」，选择刚生成的 bin/qqtjs，运行用户 www，端口 8090，使用默认执行命令，设置上文的 `QQTJS_ADI_BINARY`。不要把编译或压测写进启动命令。另建一个仅供此应用使用、www 可写、在仓库和网站之外的目录，设置 PANEL_STATE_DIR 为该目录，PANEL_PASSWORD_FILE 为其中一个新文件的绝对路径。首次启动自动生成随机密码，后续重启复用。无需再启动独立 Worker。以后拉取、编译后在这个项目里点重启。
3. 只允许你自己的客户端 IP 访问端口。HTTP 没有传输加密，计算接口没有认证；只在可信网络用，不建议直接暴露公网。如不用随机密码文件，也可在宝塔项目环境变量设置 `PANEL_PASSWORD`（至少 12 字节，至多 256 字节），重启生效。只需密码，无用户名。未设置密码时管理端点关闭，计算接口不受影响。短于 12 字节的密码默认仅限本机。兼容开关 `PANEL_ALLOW_SHORT_PASSWORD=1` 仅允许当前进程显式配置的 6–11 字节环境变量密码用于远程登录，不适用于密码文件；默认关闭，不建议在公网使用。不要把密码写入仓库。[HTTP 传输说明](https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html#transport-layer-security)
4. 客户端地址为 http://服务器IP:8090/v3/get_headers、http://服务器IP:8090/v3/client_info、ws://服务器IP:8090/v3/provisioning_session；面板 http://服务器IP:8090/panel。健康检查 /healthz。面板登录后可浏览 /api/stats 和 /metrics。登录 Cookie 有效 8 小时，重启失效；退出清除当前浏览器 Cookie。管理密码不要放进 URL。

**只看一个压力百分比**：首页直接显示整机 CPU 和内存使用率、内存已用/总量、服务 CPU、P99 响应延迟、平均耗时与在途数。P99 超过 100 ms 时独立提示慢响应。每秒取整机 CPU、整机内存、服务 CPU 占可用核的比例、计算槽、WS 会话、连接占用率的最大值，若当秒有拒载则标为 100%。70% 提醒，90% 建议减量；不启用 CPU 自动限流。它是服务压力指数，并非宝塔整机 CPU，也不是“还可加多少 QPS”。采样不可用显示 —。详情默认折叠。主机内存 = 总量 − 系统可用量，含其他程序；CPU 是相邻采样差值；容器内可能反映宿主机口径。没有完成请求时显示 —，并提示处理中数量。服务 P99 为固定直方图桶上界，不代表客户端网络延迟。单文件版只有内置计算服务的资源保护（计算槽默认 = 本机可用核数、512 个 WS 会话、4096 个 TCP 连接，-slots、-sessions、-connections 可调），不再叠加网关准入门槛。

## 选择 Worker（不改网关）

本地调试可保留默认回环监听地址，分别构建：

```sh
./build-anisette.sh
CGO_ENABLED=1 go build -trimpath -o bin/qqtjs .
# 独立的占位版，无需先编译 Rust 库
CGO_ENABLED=0 go build -trimpath -tags mockworker -o bin/qqtjs-mock .
```

`mockworker` 是 **Go 构建标签**，不是启动参数。下文的合成数据和压测场景只适用于占位版。

## 查看统计：先登录面板

单文件版和双进程网关的 `/api/stats`、`/metrics` 不是公开接口。配置好面板密码后，不带登录 Cookie 直接 curl 会返回 **401 login required**。未配置密码时返回 503；短密码的来源限制也可能先返回 403。`/healthz` 无需登录。

- **浏览器**：访问 `/panel` 登录，再在相同协议、主机和端口下打开 [JSON](http://127.0.0.1:8090/api/stats) 或 [Prometheus](http://127.0.0.1:8090/metrics)。这里链接是本机示例。浏览器会自动带 Cookie。
- **本机命令行**：如果当前终端已有与服务一致的 `PANEL_PASSWORD`，可用 `bin/qqtjs bench -inspect stats` 和 `bin/qqtjs bench -inspect metrics`。这两个命令先登录再读取；不会自动读取宝塔的项目环境变量或密码文件。
- **本机 curl 示例（Bash）**：密码通过标准输入传递，临时 Cookie 文件用完删除，不要把密码或 Cookie 提交到仓库。

```bash
(
  set -eu
  url=http://127.0.0.1:8090
  jar=$(mktemp)
  trap 'rm -f "$jar"' EXIT
  read -rs -p '面板密码：' pw; echo
  code=$(printf '%s' "$pw" | curl -sS -o /dev/null -w '%{http_code}' -c "$jar" --data-urlencode 'password@-' "$url/panel/login")
  unset pw
  [ "$code" = 303 ] || { echo "登录失败 HTTP $code"; exit 1; }
  curl -fsS -b "$jar" "$url/api/stats"
  curl -fsS -b "$jar" "$url/metrics"
)
```

## 计算接口 IP 访问控制

面板「计算接口访问权限」默认允许所有 IP；选「仅白名单」后每行填写一个 IPv4、IPv6 或规范 CIDR 网段，最多 256 条，保存即可生效。空白名单、/0 和带主机位的网段不接受。切回全部允许可保留规则。仅过滤三个业务路由，先于计算和 WS 升级，未命中直接返回 HTTP 403。已升级的连接不强制断开。管理面板、统计及访问设置仍单独鉴权；健康检查不受影响。只认直连地址，不读取转发头。若接反向代理，看到的是代理地址；不要将共享代理直接加入白名单。

设置存储在 PANEL_STATE_DIR 下的 ip-policy.json（默认 .run/），运行用户需有写权限，建议使用独立持久目录；写入失败保留原规则，已有文件损坏时拒绝所有业务请求，仍可登录修复。仅开放可信管理网络使用面板，明文 HTTP 不适合跨不可信网络登录。

密码可通过 PANEL_PASSWORD 设置，也可指定 PANEL_PASSWORD_FILE 为站点和仓库之外的绝对文件路径。首次启动在该路径生成仅属主可读写的随机密码文件，请在服务器文件管理中查看，不要公开文件。环境变量密码优先。不要提交密码文件、状态目录或日志。

## 故障定位

面板每秒采样。最近 60 秒展示完成次数、成功次数、429、其他 4xx、5xx 和超时；超时是 408/504 的子集，不能再加一次。HTTP 按请求、WS 按业务消息计，WS 握手拒绝只列在拒载来源。拒载来源和已完成请求的 429 有重叠，不相加。适用于已进入业务处理器的调用，不包括探活、面板或陌生路径。内存只留 60 个采样点，不记录请求内容。展开异常记录可查看时刻、错误与同一秒的 CPU、内存、在途、P99。无采样不是 0。

面板不能自动知道客户端没有发出的请求。将 bench 最后一行 JSON 粘贴到「压测对账」可在浏览器本地核对，不上传。scheduled = started + dropped；started 是已启动的客户端事务，不保证抵达服务；dropped = dropped_late（调度迟到超过 5ms）+ dropped_full（客户端并发已满）+ dropped_end（压测窗口已结束）。旧报告只有总数，不能追溯原因。transport_errors 是已尝试但通讯失败，不等于 429 或未发出。WS 压测以会话为单位，不能与服务端 WS 消息计数直接相减。

本机预览请先在启动环境设置 PANEL_PASSWORD，bench -inspect 使用相同环境变量。不要把真实密码放在命令参数、截图或提交记录里。

## 在你自己的服务器测 1 万次/秒

先在隔离环境启动 `bin/qqtjs-mock`，不要和真实服务共用端口。另开终端在项目根目录运行。默认只访问本机 127.0.0.1:8090，不使用真实业务。先低速试，再逐步加量。以下数值是目标，不是承诺：

```sh
bin/qqtjs-mock bench -mode post -once
bin/qqtjs-mock bench -rate 1000 -duration 5s
bin/qqtjs-mock bench -mode post -workload small -rate 10000 -duration 30s -conns 256
bin/qqtjs-mock bench -mode post -workload small -rate 10500 -duration 60s -conns 512
bin/qqtjs-mock bench -mode ws -workload small -rate 300 -duration 10s -conns 64
```

看 success_qps（校验通过的完成速率）、p99_ms、dropped（压测端未发出）、429、5xx、mismatch、transport_errors。peak_inflight 是客户端同时执行中的事务峰值，**不是每秒吞吐**。压测程序与被测服务同机抢 CPU，不能当公网性能。程序只允许回环压测。

## 占位计算在哪里？能用多核吗？

- [internal/compute/protocol.go](internal/compute/protocol.go) 的 Worker.calculate 选择 small/medium/large；[internal/kernel/reference.go](internal/kernel/reference.go) 的 Run 负责双整数迭代。小档每请求 2048 轮，非外部业务。
- 计算按不同请求分配给 Go 协程，可并行使用多核；单次迭代依赖上轮结果，不会把一条请求自动拆成多核。不要把生产 GOMAXPROCS 固定为 4；换核后重启，展开面板确认可用并行度。[Go 运行时](https://pkg.go.dev/runtime#GOMAXPROCS)
- 可选 `./build-rust.sh` 需要本机构建工具 rustc、ar、Go、C 编译器；在目标系统构建 bin/qqtjs-rust 即可。它是同一个 Go 程序静态链接 [Rust 运算内核](rust-worker/lib.rs)，不是额外的独立 Rust 服务器。该脚本只用于占位版，与 `build-anisette.sh` 无关。
- 若只做本机开发：`go run -tags mockworker .`，另开终端 `go run -tags mockworker . bench -once`。面板 [http://127.0.0.1:8090/panel](http://127.0.0.1:8090/panel)。

---

## 双进程（历史/联调模式，非宝塔默认）

仅在需要远端替换 Worker 时使用，和单文件版二选一。运行 ./run.sh start 将占用 8090、8081。网关管理接口也需要登录。双进程数据不能当成单文件版结果。


**默认网关只计数。** 不按 QPS、CPU、在途量或 WS 会话数自动限流；手动启用 IP 白名单时仍会按名单过滤。网关的 INFLIGHT 与 EDGE_SESSIONS 默认 0，表示只计数，不是拒绝全部。面板阈值只告警。常规启动不再写死 4 核，重启后按 Go 运行时可用并行度工作；不要在环境里残留固定的 GOMAXPROCS。4 核只用于验收脚本。

这不是无限容量承诺。Worker 的计算槽与会话上限独立、满载时仍可拒绝；TCP 连接、文件描述符、报文大小、内存和超时仍有资源边界。面板分开计数 **网关本地 429** 和 **来自 Worker 的 429**。观察第二项和 Worker 槽位，可避免把慢计算误判成网关 CPU 瓶颈。

`./run.sh build` 构建 `bin/qqtjs`、`bin/qqtjs-gateway`、`bin/qqtjs-worker`、`bin/qqtjs-alt-worker`。上面的单文件版无需运行网关。`build-bt.sh` 的交叉编译产物分别是 `bin/linux/amd64/qqtjs` 和 `bin/linux/arm64/qqtjs`。

### 历史模式：启动与联调

macOS / Linux，Go ≥ 1.23，POSIX sh，curl 或 wget。WebSocket 使用 gorilla/websocket，主机采样使用 gopsutil。所有命令都在本目录执行，默认仅监听本机。使用合成数据，不需要账号或外部服务。

```sh
cd qqtjs   # 如已在仓库根目录则跳过
# 如需看面板，先在运行环境设置 PANEL_PASSWORD（不在脚本中硬编码）
./run.sh start                       # 构建、启动、检查存活
./run.sh smoke                       # POST + WS，全字段精确断言
curl -sS http://127.0.0.1:8090/v3/client_info
curl -sS http://127.0.0.1:8090/v3/get_headers -H 'Content-Type: application/json' \
  -d '{"id":"demo-07","blob":"sample-data"}'
bin/qqtjs bench -mode ws -once -scenario bench/ws.json
bin/qqtjs bench -mode post -once -scenario bench/post.json
```

- [压力面板](http://127.0.0.1:8090/panel) · [JSON](http://127.0.0.1:8090/api/stats) · [Prometheus](http://127.0.0.1:8090/metrics) · [健康](http://127.0.0.1:8090/healthz)
- 网关 127.0.0.1:8090，Worker 127.0.0.1:8081。可设置 EDGE_PORT、WORKER_PORT；同一组命令保持环境一致。
- 独立构建：`./run.sh build`。用已编译文件启动：`NO_BUILD=1 ./run.sh start`。停止：`./run.sh stop`。PID 与启动日志在 .run/，不写请求内容。
- 浏览器控制台或任意 WS 客户端均可按[契约](WORKER-CONTRACT.md)连接 ws://127.0.0.1:8090/v3/provisioning_session。先等 S1，不能先发。响应示例、字段约束和错误码见契约。

### 历史模式：开环定速与验收

```sh
# 需要服务已启动。以下速率、持续时间都是场景参数。
./run.sh bench
bin/qqtjs bench -mode post -rate 1000 -duration 10s -conns 64 -workload small
bin/qqtjs bench -mode ws -rate 300 -duration 10s -conns 64 -workload small
bin/qqtjs bench -mode post -rate 60 -duration 10s -workload medium -delay-ms 20
bin/qqtjs bench -mode ws -once -workload large
./run.sh stop

# 以下脚本自行启停，须空闲端口。accept 会替换测试 Worker。
go vet ./...
go test -race -count=1 ./...
./run.sh build
./accept.sh
./burst.sh
```

- 开环调度按开始时间计算下一次到达；没有积压任务队列。超过并发上限、落后超过 5 ms 或超出到达窗口记 dropped，不静默补跑。rate 1–20000，duration 1 s–30 min，conns 1–1024，总超时 50 ms–30 s。只对自己的本地测试服务运行。
- POST 一次到达对应一条请求；WS 一次到达对应一条完整会话（握手、收 S1、F1/S2、F2/S3），不是一条帧。qps 按实际耗时（含收尾）计算有结果的事务数，含拒绝；success_qps 只统计通过校验的事务；responses_qps 统计实际收到的 HTTP 响应或 WS 回答消息，不含 S1 和 close。
- p50/p95/p99 从客户端开始发送或建连到结果校验结束，含拒载，不含纯传输失败和漏发；对数直方图约 1% 分辨率。分别报告 429、5xx、other、transport_errors、mismatch、dropped。5xx、传输失败、断言失败、其他异常或零完成使工具非零退出；429 与 dropped 保留在输出，验收需单独检查。
- 可自备 `-scenario 文件.json`，覆盖内置场景。数组最多 16 轮，文件最多 64 KiB；省略 send 表示先收，expect 要求 JSON 对象完整键集合及值相等。场景文件不进入网关。

### 历史模式：选型与替换

仅此联调模式默认是**两个 Go 服务进程**。网关只做传输和观测；HTTP 使用 keep-alive 池，WS 固定后端连接，单写者顺序转发。Worker 持有会话状态。CPU 迭代、延迟注入和字段映射只在 Worker。面板静态嵌入，读取每秒一次的不可变快照；资源查询、独立连接池采集 Worker 都在采样协程。没有同步落盘日志或真实上游。

第一版不用 Go + Rust：多一种编译、发布、性能剖析与排障工具链，不能解决 Worker 在等待时占满槽位的问题。只有实测证明内核是 CPU 或内存瓶颈、且第二实现有收益时，再独立换 Worker。协议不依赖语言。

```sh
./run.sh start
./run.sh smoke
./run.sh swap alt-worker             # 同地址换二进制，不重启网关
./run.sh smoke
./run.sh swap mock-worker
./run.sh stop
# 已另行启动同契约的本机 Worker 时：
WORKER_URL=http://127.0.0.1:8082 ./run.sh start
```

替换有短暂不可用窗口，不续接旧会话。外部管理的 Worker 不由 stop 终止。变更点见 [WORKER-CONTRACT.md §4](WORKER-CONTRACT.md)。

### 历史模式：资源配置（不是容量实测）

| 配置 | 默认 / 范围 |
|---|---|
| INFLIGHT / EDGE_SESSIONS | 网关 0 / 0，仅统计；显式正值才启用旧准入开关，上限 2048 / 1024 |
| SLOTS / SESSIONS | Worker 32 / 512；分别为 1–128 / 1–1024 |
| CONNECTIONS | 每进程最多接收 4096 个 TCP 连接，配置 1–8192；到顶关闭新 socket，不伪装成应用 429。脚本将过高 FD 软上限降至 16384 |
| BODY / MESSAGE | HTTP 请求 16384 字节（1024–262144）；WS 65536 字节（65536–262144）；HTTP 后端响应最多 65536 字节 |
| EDGE_TIMEOUT / WORKER_TIMEOUT | 6 s / 5 s，范围 10 ms–10 s；建议前者大于后者 |
| IDLE / LIFETIME | 30 s / 5 min；空闲 1–120 s，总时长 ≥ 空闲、≤ 15 min |
| -memory（直接运行二进制） | 网关 768、Worker 1024 MiB，范围 128–1400；Go 软目标，不是物理上限 |

配置检查：并行输入上界 × BODY + 会话上界 × MESSAGE 不超过进程软目标的一半。仅统计时用 CONNECTIONS 作上界。超界拒绝启动，不在运行中按压力自动调节。硬 CPU/内存隔离由机器、VM 或 cgroup 提供。验收在独立 4 vCPU / 4 GiB VM 完成；不能把 GOMAXPROCS 当作整机限额。

面板 CPU 是每个进程 user+sys 的秒差，100% 表示使用一颗核；并行度为 Go 当前可用核数，不是 CPU 占用。RSS 为实驻内存，-1 表示采不到；每秒快照可能错过极短的峰值，Worker 样本可能比网关晚一个采样周期。60 秒滚动曲线。网关服务端 p99 取固定桶上界，与客户端分位数分开解读。告警：429 ≥1%、5xx ≥0.1%、p99 >100 ms、非零上限的在途 ≥80%、进程 CPU > 可用核数的 70%。这些阈值只影响颜色。
