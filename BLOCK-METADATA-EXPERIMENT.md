# 执行块记账候选（默认关闭，尚未上线）

## 改动边界

这是通用 Unicorn 执行器的记账优化，不修改 CoreADI、密码学算法、设备身份或请求结果，不缓存计算头。原实现每个执行块回查 TranslationBlock 的指令数；候选在翻译该块时，把当前块准确的字节数与指令数直接传给回调，不使用可能过期的 PC 缓存。

- 保留每次调用 5 秒墙钟、5000 万条指令上限、最后允许指令、超限污染状态及尾块处理。
- 只允许 x86-64 VM 在首次初始化前选择私有回调格式；不会在已运行的 VM 上切换格式。
- 所有块回调均受该私有格式影响；当前工作区的生产块回调仅有预算记账。将来新增块回调必须理解此格式，不能误当字节数。
- 自修改代码、显式翻译缓存失效、多个回调、最后允许指令和超时均有差分/边界回归。宿主直接改写代码后是否需要显式失效，保持上游语义不变。
- 默认构建仍用查询路径。特性需外部准备的 Unicorn 私有补丁；错配上游归档会链接失败，不可只替换 Go 可执行文件的一部分依赖。

## 可复用的合成基准

先用 `tools/prepare-unicorn-block-meta.py --unicorn-dir UNICORN_SOURCE --workspace RUST_WORKSPACE --output FRESH_EXTERNAL_DIR` 创建外部依赖副本。工具校验三个上游文件的固定 SHA，不写 Cargo 缓存或原工作区。

在工程根目录运行（替换大写路径）：

```sh
python3 tools/bench-block-bookkeeping.py \
  --workspace FRESH_EXTERNAL_DIR/workspace \
  --target-dir EXTERNAL_BUILD_CACHE \
  --cargo-config FRESH_EXTERNAL_DIR/cargo-patch.toml \
  --packed --output FRESH_RESULT_DIR
```

固定非密码学 x86 循环：18000002 条指令、1000001 个块，返回 42。四种实现各 1 次冷运行、6 次热运行，记录墙钟与调用线程 CPU。`SyntheticKnownCount` 只对不可变玩具程序成立，绝不能用于生产。独立内建计数控制也保留相同指令/时间上限。驱动验证输出标记、完整轮次和保护参数，零测试不会被误判为通过。

编译时间不计入计算延迟；运行失败的 stdout、stderr、退出码也保留。结果只能证明该玩具负载的记账成本，不能折算成真实 CoreADI 提速或服务 QPS，更不能用本机 ARM64 结果替代目标 Linux x86-64 测量。

## 可选真实流量对照（未授权再次重启，尚未启用）

`anisette-ffi/packed-block-metadata` 为全量候选；`anisette-ffi/packed-block-metadata-ab` 为候选内部的交错对照。不要当作运行时环境变量：必须重新构建整条 Rust/C/Go 链。

A/B 由服务端选择，每个请求只算一次，不重放、不影子计算。WS 在会话创建时选择，并在首次创建 VM 时应用，后续帧使用同一 VM 模式；POST 每次调用选择。确定性非安全混合仅用于分组，避免每十条采样与交替分组混叠，不用于密钥或身份。模式按实际执行 VM 回报，不用当前帧的分组猜测。

C ABI v2 能力字节为 2，额外标志 0x100=支持候选、0x200=A/B。前 16 个数仍为纳秒阶段耗时；第 17 个是枚举（0=未运行 VM、1=query、2=packed-v1），绝不是耗时。私有 RPC、监控及元数据增加白名单 `native_accounting`；公开业务响应不加字段。分组汇总时必须同时按协议、结果、实际模式分开，不将采样比例当作总成功率或 QPS。

下一步先完成 Linux 构建与合成回归，再取得新的生产切换许可，使用客户端自然流量分组比较原生阶段、CPU/完成请求、总吞吐及 P95。未做这些验证前，不宣称真实请求已加速；不得为达标取消预算、复用脏身份状态、重放保存的业务 JSON 或盲目增加槽位。
