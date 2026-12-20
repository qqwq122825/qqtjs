# 换服务器：部署 qqtjs

## 自动换机部署

**先选托管方式**：默认由 systemd 启动并设置开机启动；加 `--baota` 则只准备文件、自检并打印 Go 项目参数，由宝塔启动。已有宝塔项目不要直接运行默认模式，否则可能与在用端口冲突。以下命令在**新机**执行，保留旧机，验收后再切流量。

### 1. 准备受信任的源码和 CoreADI

适用 x86_64 Linux：AlmaLinux / Rocky / CentOS Stream 9、Ubuntu 22.04+、Debian 11+。默认模式需要运行中的 systemd，宝塔模式需要已有 `www` 用户。先限制防火墙和云安全组，只允许可信客户端和管理员访问正式端口；不要开放临时自检端口。

如果连 Git 都没有，首次克隆前先装它：Ubuntu/Debian 用 `sudo apt-get update && sudo apt-get install -y git`，EL 9 用 `sudo dnf install -y git`（或 yum）。脚本必须已在远端分支中，且 root 有拉取权限。

```sh
sudo git clone --single-branch --branch main https://github.com/qqwq122825/qqtjs.git /srv/qqtjs
cd /srv/qqtjs
./deploy.sh --dry-run --coreadi /root/CoreADI-26.x86_64
```

把你有权使用的文件另行放到新机（例：`/root/CoreADI-26.x86_64`）。可用 `--coreadi` 或 `sudo env QQTJS_ADI_BINARY=/绝对路径 ./deploy.sh` 指定。未找到时依次找数据目录、`/opt/qqtjs`、仓库根及其 `assets/`、`bin/`、当前目录、`/www/server/qqtjs-data` 和 `/opt` 下的 `CoreADI-26.x86_64`。首个存在的文件必须通过下列 SHA-256 校验，复制后再校验一次；不匹配就停止，不自动下载或跳过校验。

```text
4b6b320f08edcf5d65ed1141399b76a8d9323fee2045c577c5d2f30f35a5dae1
```

### 2. 一条命令发布（任选其一）

```sh
# A. systemd（默认）
sudo ./deploy.sh --coreadi /root/CoreADI-26.x86_64

# B. 已有宝塔：只准备文件和输出参数，不启动 systemd
sudo ./deploy.sh --baota --coreadi /root/CoreADI-26.x86_64 --data-dir /www/server/qqtjs-data
```

| 选项 | 说明 |
|---|---|
| `--listen`、`--port` | 默认 `0.0.0.0:8090`；支持 `--listen 127.0.0.1 --port 8091` 或 `--listen 127.0.0.1:8091`。端口 1024–65535。 |
| `--check-port` | 默认 18090，仅绑定 127.0.0.1。需与正式端口不同，若占用则改成空闲端口，不要杀原进程。 |
| `--data-dir` | 默认 `/var/lib/qqtjs`。使用独立绝对路径，不含空格、符号链接或 `..`，与仓库、发布目录分开。首次可让脚本新建；已有目录须归运行用户所有，组和其他人不可写。 |
| `--rsproxy` | 仅为构建账户设置 Rust 镜像和本次 Cargo sparse 源。也可单独传 `sudo env RUSTUP_DIST_SERVER=https://rsproxy.cn QQTJS_CARGO_MIRROR=https://rsproxy.cn/index/ ./deploy.sh`。 |
| `--dry-run` | 只打印计划，不安装、不拉取、不写文件、不启动服务。非目标系统也可预览，预览不代表实机通过。 |

脚本入口是 Bash，内嵌 Python 3.9+，目标发行版缺 Python 时由系统包管理器引导安装。根据 apt-get / dnf / yum 补 Git、curl、tar、gzip、binutils（ar）、Make、CMake、clang、gcc/g++、libclang 开发包（Debian 系 `libclang-dev`，EL 9 为 `clang-devel`）、pkg-config 和基础依赖。EL 9 若提示找不到开发包，请检查 AppStream/CRB 软件源。[Red Hat 9 包清单](https://access.redhat.com/documentation/en-us/red_hat_enterprise_linux/9/pdf/package_manifest/red_hat_enterprise_linux-9-package_manifest-en-us.pdf)

构建账户 `qqtjs-build` 使用独立缓存 `/var/cache/qqtjs-build`。可用版本满足 Go ≥ 1.23、rustc/cargo ≥ 1.95 时跳过安装，否则从 [Go 发布清单](https://go.dev/dl/?mode=json) 选择稳定版并核对 SHA-256，或通过 [rustup](https://rust-lang.github.io/rustup/installation/other.html) 安装稳定版 Rust。不替换系统 Go，不改管理员 Cargo 配置。[RsProxy 配置](https://rsproxy.cn/)

### 3. 确认结果、迁移与回退

- 脚本执行 `git pull --ff-only`，备份旧产物，在独立的源码副本中运行 `./build-bt.sh --cgo`，检查 `bin/libanisette_ffi.a` 和 `bin/qqtjs`。用运行账户启动临时实例，不加载正式 IP 白名单；`curl /v3/client_info` 要求非空的 `client_info`、`user_agent` 且非 `sample-a`。停止临时实例后才发布。该检查不代表外部业务联调。
- 发布程序为 `/opt/qqtjs/bin/qqtjs`，ADI 副本为 `/opt/qqtjs/CoreADI-26.x86_64`。私有配置为 `/etc/qqtjs/qqtjs.env`（0600）。密码仅首次生成，在 `PANEL_STATE_DIR/panel-password`（0600），不打印；已有密码应为运行用户所有、长度 12–256 字节。换机需单独迁移 `ip-policy.json` 和 `limits.json` 或在面板重新设置，不要把数据目录提交到 Git。
- **systemd**：以 `qqtjs` 用户运行，unit 为 `/etc/systemd/system/qqtjs.service`，设置 `Restart=always`、`LimitNOFILE=65536`。脚本检查主进程和 `/healthz`。可用 `sudo systemctl status qqtjs`、`sudo journalctl -u qqtjs -n 80` 核对。不要手改托管文件，脚本拒绝覆盖不匹配的配置。
- **宝塔**：按脚本最后打印的执行文件、执行命令、端口和三行环境变量创建或修改 Go 项目，用户选 `www`，手动启动或重启。不要再建同端口的 systemd 服务。宝塔的正式启动与回退由面板管理。
- **重跑**：保持同一种托管模式，省略地址和数据目录时复用已保存值；镜像选项按需重传。相同运行文件和配置且服务健康时不重启。构建或自检失败不替换正式程序；发布失败尝试恢复原程序、unit、环境文件和服务运行状态。成功更换仓库二进制时，上一版保存在 `bin/qqtjs.bak`。已安装的依赖、账户、缓存和快进拉取的 Git 提交不自动撤销。若脚本报告自动恢复未完成，保留其打印的 recovery 目录并按清单核查。
- **切换**：登录新机面板核对白名单、容量、延迟和拒载，再让一个客户端试用。验收通过前不要停旧机；需要回退时把客户端指回旧机。

---

## 宝塔手工方式（未使用 deploy.sh）

以下是另一套手工路径。已使用自动部署的项目，更新也用同一脚本，不要把执行路径改回源码目录。

**部署方式：GitHub 存源码，新服务器编译，宝塔负责启动和重启。** 一个 Go 单进程使用多核，HTTP、WebSocket 和管理面板共用 **8090**。在目标机上原生编译 Rust 静态库和 Go 程序，不用再建 Worker、数据库或第二个端口。

- **第一次换机**：按第 1–7 步操作。先保留旧机，等新机验收通过再切换客户端。
- **已有项目，只更新代码**：直接看第 8 步，不重复克隆或添加项目。
- **两个面板别混淆**：宝塔管理进程、环境变量和防火墙；qqtjs 的 `/panel` 查看压力、设置计算容量和业务 IP 白名单。

> 下文以 Linux 宝塔面板 v13 的菜单为例。网址里的 `NEW_IP` 换成新服务器 IPv4 地址。终端只做 Git 拉取和构建，其余操作都在界面完成。

## 1. 旧机先留好三项设置

1. **宝塔 → 网站 → Go项目 → qqtjs → 设置 → 项目信息**：记下端口、启动命令和环境变量。密码单独保管，不要把密码、带密码的截图或配置文件提交到 GitHub。
2. **旧服务面板 → 计算接口访问权限**：记下是「允许所有 IP」还是「仅白名单」。如启用了白名单，复制规则到安全位置，稍后在新机粘贴。旧机状态文件在 `/www/server/qqtjs-data/ip-policy.json`，不随 Git 迁移。
3. 记录客户端使用的旧地址和可用版本。不要先停旧机。已建立的 WS 会话、面板登录状态和最近 60 秒的统计不会迁移。

## 2. 新机准备：安装工具链、建数据目录

- **宝塔 → 网站 → Go项目 → SDK版本管理**：安装 Go **1.23 或更高版本**，将「命令行版本」选为已安装的版本。本项目原部署用 Go 1.26.12。切换全局版本前先确认不会影响同机其他项目。新机还需安装 Git，并能访问 GitHub 和 Go 模块下载源。
- **宝塔 → 文件 → 根目录 → www → server → 新建 → 新建文件夹**：只新建 `qqtjs-data`。在「权限/所有者」中确认运行用户 `www` 能读写，建议目录权限 `700`、所有者 `www`。不要给整个 `/www/server` 改权限。
- 按 [Linux 原生构建](README.md#linux-原生构建) 配齐 rustc、cargo、CMake、Make 或 Ninja、C 编译器、ar 和 libclang 开发库。另行将匹配的 `CoreADI-26.x86_64` 放到 `/www/server/qqtjs-data/`，确保 `www` 可读；不要提交到 Git。
- 确认 8090 没有被其他项目占用。先保持端口仅可信来源可达，特别是旧机已启用白名单时。

| 用途 | 新机绝对路径 | 谁创建 |
|---|---|---|
| 源码目录 | `/www/server/qqtjs` | 下步 Git 自动创建 |
| 项目执行文件 | `/www/server/qqtjs/bin/qqtjs` | Go 编译生成 |
| 独立配置目录 | `/www/server/qqtjs-data` | 宝塔文件管理新建 |

两个目录是同级目录，不要把它们设成静态网站根目录。源码目录可以属于 `root`，程序由 `www` 运行。

## 3. 在新机拉源码并编译

进入 **宝塔 → 文件 → /www/server → 终端**。以下两条分别执行；第一条成功再执行第二条。已经有本项目仓库时改用第 8 步。

```sh
git clone --single-branch --branch main https://github.com/qqwq122825/qqtjs.git /www/server/qqtjs
/www/server/qqtjs/build-bt.sh --cgo
```

首次编译可能显示下载依赖。等提示符返回且无报错，关闭终端，刷新 **文件 → /www/server/qqtjs/bin**，应看到 `qqtjs` 文件，`www` 需有执行权限（如 `755/root`）。更新时还要核对文件修改时间。编译报错不要启动或重启。

**保留 `--cgo`。** 该分支先编译本机 Rust 静态库，再链接 Go 程序，默认监听所有网卡。不加该选项生成的是不含引擎的交叉编译版。

## 4. 宝塔图形界面添加 Go 项目

打开 **网站 → Go项目 → 添加项目**。建议点第一行右侧的文件夹图标，在 `/www/server/qqtjs/bin` 选中 **qqtjs 文件**，点「确认」，项目名称和执行命令会自动带出。

| 表单字段 | 填写内容 |
|---|---|
| 项目执行文件 | `/www/server/qqtjs/bin/qqtjs`，不是目录、源码或脚本 |
| 项目名称 | `qqtjs` |
| 项目端口 | `8090`，这里先不勾「放行端口」，第 5 步单独配置 |
| 执行命令 | `/www/server/qqtjs/bin/qqtjs`，不要填 `go build`、`bench` 或 `run.sh` |
| 环境变量 | 选「指定变量」，按下方任选一种方案，每行一项 |
| 运行用户 | `www`，无需用 root 启动 |
| 开机启动 | 需要服务器重启后自动恢复就勾选 |
| 项目备注 / 绑定域名 | 备注可填 `qqtjs`；直接用 IP 和端口访问时域名留空 |

### 环境变量：二选一

**方案 A：沿用固定密码。** 把下面 `PANEL_PASSWORD=` 右边整段换成自己保存的密码，再粘贴。不要把示例文字当密码。推荐使用独立的 12–256 字节长密码。

```text
PANEL_STATE_DIR=/www/server/qqtjs-data
QQTJS_ADI_BINARY=/www/server/qqtjs-data/CoreADI-26.x86_64
PANEL_PASSWORD=替换成实际密码
```

**原机若用的是 6–11 字节短密码**，且确实要保持相同的远程登录方式，还需单独加一行 `PANEL_ALLOW_SHORT_PASSWORD=1`。否则短密码只允许本机登录。这个开关只对当前项目生效，不建议在公网启用。

**方案 B：新机自动生成长密码。** 填写以下三行，首次启动后去宝塔「文件」查看下方 `panel-password` 文件。重启后密码不变。不要预先创建空文件。

```text
PANEL_STATE_DIR=/www/server/qqtjs-data
QQTJS_ADI_BINARY=/www/server/qqtjs-data/CoreADI-26.x86_64
PANEL_PASSWORD_FILE=/www/server/qqtjs-data/panel-password
```

两种方案都只需密码，不需要用户名。`PANEL_PASSWORD` 优先于文件；两者都不设时管理面板会关闭，但计算接口仍能运行。

点 **确定**。回到列表查看 `qqtjs` 是否「运行中」，再点 **设置 → 项目日志** 查看是否有 `listening on [::]:8090` 或 `0.0.0.0:8090`。若显示的是 `127.0.0.1:8090`，外部不能直连。列表里「SSL证书」列的「未部署」不等于程序没启动。

## 5. 先通端口，再恢复白名单

1. **宝塔 → 安全 → 系统防火墙 → 端口规则**：搜索 `8090`，已有合适规则就不要重复添加。没有时点「添加端口规则」。
2. 选择 **TCP → 端口 8090 → 来源「指定IP」→ 放行 → 入站**，备注填 `qqtjs HTTP + WebSocket`。先只允许管理员和所需客户端的公网出口 IP。宝塔若提示重载会清空临时防火墙规则，先确认其他服务不依赖这些规则。
3. 如果云厂商还有安全组，同样检查入站 TCP 8090 及来源范围。无需开放 8081，也不要改宝塔管理端口。
4. 在可信网络打开 `http://NEW_IP:8090/panel`，登录后点击右上角 **设置 → 计算接口访问权限**。原机用白名单时，选择「仅白名单」，每行填一个 IP 或规范 CIDR 网段，最多 256 条，点「保存并生效」。**没有策略文件的新实例默认允许所有 IP**，不要误以为 Git 会恢复名单。
5. 只有确实需要所有 IPv4 客户端访问时，才把防火墙来源改为 `0.0.0.0/0`。若应用也选「允许所有 IP」，任何能连上端口的人都能发起计算。**防火墙的全网来源不是应用白名单的填写值**。

宝塔或安全组挡住的请求到不了程序。应用白名单保存后无需宝塔批准或重启，未命中时 POST、GET 和新 WS 握手直接返回 **403**，不影响已建立的 WS、健康检查和面板登录。只认直连 IP；经代理时看到的可能是代理地址。

> HTTP 不加密登录信息。不要在不可信网络用明文 HTTP 输入管理密码。管理面板与计算接口共用端口，业务白名单不能代替管理端访问保护。

### 5.1 设置计算容量（单进程）

**常规上线无需任何容量参数。** 保留原部署脚本生成的启动命令，固定好 `PANEL_STATE_DIR`，首次登录后点「一键识别并应用」。建议在正常负载下复核，再按需手动调低。换机后先复核再开流量；扩大实例后如需扩容，再点击一次。此操作不依赖前端设备配置，不会生成业务请求。不会自动修改外层反向代理、容器、内核或文件描述符的限制。

1. 在 `http://NEW_IP:8090/panel` 登录，点击右上角「设置 → 计算容量设置」。槽位默认取可用核数（1–128），最长等待默认 3 秒（0–60），WS 会话数默认 512（无预算最多 1024，有预算最多 8192）。另有 WS 驻留 VM 上限（默认 1，0 禁止新建）。点「保存」后四项立即生效，不用重启；缩容不会中断已有计算或会话。
2. 满槽等待期间有空位即可执行；填 0 则满槽立即返回 429。WS 会话数留空沿用启动值，达到会话上限立即拒绝新握手（HTTP 429），不等待计算槽。非法输入不保存。优先级为 **面板 > 启动参数 > 默认**。「恢复默认」清除覆盖；若希望自动按核数设置，确认启动命令里没有 `-slots`。
3. 刷新页面确认当前值与来源。按本文目录设置，文件为 `/www/server/qqtjs-data/limits.json`（0600），由运行用户 `www` 读写。重启后重新登录复核。换机不随 Git 迁移：可在新机重新保存；如需照搬，停机时复制到新机同一状态目录并核对所有者、权限及新机容量。配置非法时会提示并回退到启动值。
4. 登录后检查 `/api/stats` 的 `limit`、`queue_wait_seconds`、`max_sessions`；对应 `/metrics` 的 `service_limit`、`service_queue_wait_seconds`、`service_ws_limit`。

<a id="linux-vm"></a>
### 5.2 Linux 复核与 4 核 4 GiB 试配

没有实测时不要把连接数当 VM 数，也不要直接按 macOS 数据扩容。旧版只靠 sessions 限制跨帧占用；未点自动配置且未手动设预算时最多驻留 1 台。预算应用于单个进程，多实例要先分摊总内存。

1. 在授权测试机上确认实际 PID。systemd 可用 `PID=$(systemctl show -p MainPID --value qqtjs.service)`，宝塔按项目实际 PID 设置。使用专用实例；下方命令只读采样，不发请求、不碰身份文件。每次执行一条，在采样开始后从另一个终端使用已有的合规测试负载。每轮之间排空，单次测量不足以定上限。

```sh
python3 tools/vm-sample.py "$PID" --phase baseline --seconds 10
python3 tools/vm-sample.py "$PID" --phase identifier
python3 tools/vm-sample.py "$PID" --phase start
python3 tools/vm-sample.py "$PID" --phase post1 --interval-ms 10
python3 tools/vm-sample.py "$PID" --phase post4 --interval-ms 10
python3 tools/vm-sample.py "$PID" --phase mixed
python3 tools/vm-sample.py "$PID" --phase drain
```

2. 比较同一预热条件下的 `max_observed.rss_kib` 和基线。WS 要覆盖 start、pending、完成/取消；POST 同测单请求与连续四并发，确认实际重叠数、成功数和尾延迟。分别取多轮较高的增量/并发数，转成 MiB 后向上取整并留余量；短峰值可能漏采。进程历史高水位和 cgroup 历史峰值不是单轮峰值。观察 `memory.current`、可用时的 `memory.peak`，`events_delta.oom` 和 `oom_kill` 要为零；null 表示未读到，不能当零。必要时用 `--cgroup` 指定该服务的 cgroup v2 目录。[Linux /proc](https://docs.kernel.org/filesystems/proc.html) · [cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)
3. 净预算 B 要扣除 OS、其他服务、Go、网络缓冲、共享基础和安全余量。若 B=1536 MiB，假设两类各按 32 MiB 计，4 槽保留 128 MiB，WS 预算最多 44；先从较小值逐级验证，不建议直接填满。**仅示例，不是已验证的 Linux 默认值**：

```text
-slots 4 -queue-wait 3s -sessions 64 -vm-budget-mib 1536 -vm-ws-mib 32 -vm-post-mib 32 -ws-vms 32
```

4. **只有选择手工指定预算时**，才在宝塔项目原启动参数后追加；systemd 用服务覆盖文件保留原 ExecStart 命令和路径、地址，并追加参数。三项内存成本与预算、`-ws-vm-idle`、`-ws-start-timeout` 需要重启。核对面板保存的覆盖值；部署脚本不会推算或设置这些成本。等待 finish 的超时要覆盖正常客户端长尾；实测 start 超时后才考虑单独调大，勿盲目放宽。
5. 旧版和候选版在相同负载下交替测试至少五轮，比较成功 POST/s（不要只看 HTTP 200）、错误率、P99 和 WS 完成率。检查排空后 `service_ws_vms` 归零，以及多轮峰值不持续上升。RSS 不要求瞬时回到起点。若为 glibc，可单独 A/B 试验 `MALLOC_ARENA_MAX=2`，同时检查吞吐，不默认启用。[glibc 分配器参数](https://sourceware.org/glibc/manual/latest/html_node/Memory-Allocation-Tunables.html)

## 6. 验收：先在浏览器检查，再让客户端试一次

| 验收项 | 怎么操作 | 正常结果 |
|---|---|---|
| 服务存活 | 浏览器打开 `http://NEW_IP:8090/healthz` | 显示 `ok` |
| GET | 允许访问的客户端打开 `http://NEW_IP:8090/v3/client_info` | HTTP 200，JSON 含 `client_info` 和 `user_agent` |
| 面板 | 打开 `http://NEW_IP:8090/panel` | 整机指标每秒刷新；右上角「设置」管理显示、容量和访问权限。POST 耗时在有计算样本后显示；拒载单独计数 |
| 业务联调 | 用自己的测试客户端验证 POST 和 WS | 按客户端预期完成；不要用占位版的示例字段验收真实引擎 |

浏览器地址栏只能直接测 GET。需要验证白名单时，从**网络层已放行、应用层不在名单**的客户端访问业务接口，应返回 403，并在面板看到「IP 拦截」。

## 7. 切换新机和回退

- 先改一个客户端，把 HTTP 和 WS 的主机地址一起换成新 IP，路径与端口不变。使用域名时另行切换解析。
- 对比新旧面板的成功 QPS、P99、429 和 5xx。确认新机有真实客户端请求且结果正常，再逐步切换其余客户端，让旧会话自然结束。
- **需要回退**：把客户端地址或域名解析指回旧机，WS 客户端重新连接。旧机仍在运行时，不必回滚源码。确认全部迁移后再到旧宝塔「网站 → Go项目 → qqtjs → 设置 → 服务状态」停止旧项目，不要急着删除数据目录。

## 8. 以后更新代码：不用重新添加项目

本地提交并推送到 `main` 后，打开新机宝塔终端，按顺序执行；任一步报错就停下，不要强制覆盖或重启。

```sh
git -C /www/server/qqtjs pull --ff-only origin main
/www/server/qqtjs/build-bt.sh --cgo
```

然后点 **网站 → Go项目 → qqtjs → 设置 → 服务状态 → 重启**。重新查项目日志和 `/healthz`，登录面板复核计算容量和白名单。重启会中断现有 WS 并使面板会话失效，选低流量时段操作。只改说明文档时，无需重新编译或重启。

## 常见问题

| 现象 | 优先检查 |
|---|---|
| `go: command not found` 或不认识 `-C` | SDK版本管理 → 命令行版本；选 Go 1.23+ 后重新打开终端 |
| 目录已存在，克隆失败 | 确认是本项目仓库才用第 8 步；其他目录不要覆盖 |
| 启动后立即停止 | 项目日志中查端口冲突、执行权限、配置目录写权限或密码文件错误 |
| 显示运行中但外网超时或 502 | 顺序查监听地址、宝塔规则、云安全组、代理；502 本身不能确定原因 |
| 健康检查正常，GET 返回 503 | 确认用 `--cgo` 构建，检查 `QQTJS_ADI_BINARY` 绝对路径、文件版本和读取权限；修正后重启 |
| 健康检查正常，业务接口 403 | 对照面板的计算接口访问权限和客户端出口 IP；不必反复放行防火墙 |
| 面板 403 / 503 / 登录 401 | 分别检查短密码限制、是否已配置密码、输入是否正确。更改环境变量后保存并确认项目已重启 |
| 容量设置保存失败或重启后失效 | 检查 `PANEL_STATE_DIR` 是否固定、`www` 是否能写目录及读取 `limits.json`，再检查连接数和内存预算 |
| 白名单保存失败或重启后不见了 | 查看 `PANEL_STATE_DIR` 是否仍指向同一个绝对目录，`www` 能否写入；配置损坏时会拒绝业务请求，可进面板修复 |

参考：[宝塔 Go 项目操作说明](https://blog.bt.cn/baota-go-project-deploy/) · [项目 README](README.md)
