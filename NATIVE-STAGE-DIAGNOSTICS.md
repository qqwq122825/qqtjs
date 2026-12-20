# POST / WS 原生阶段埋点

本次只增加可选计时，不改计算算法、设备状态绑定、超时、指令预算和业务响应，不缓存请求头/OTP。外部所说bid/adb仍走既有identifier/adi_pb请求模型，未增加含义不明的字段别名。

`-debug-dir OWNER_ONLY_DIR -debug-duration 15m` 默认**只记录元数据**，不再保存新请求原文。仅在显式`-debug-capture-request`时保留旧的单份过滤fixture功能；本次不启用该选项。目录0700、文件0600、每10个POST或WS数据帧最多选1个原生trace，合计最多10000条，256事件缓冲满丢采样，不等待磁盘；到期停止接收记录，在途已选调用可能稍后结束。无新增公网调试端口/HTTP接口。重启会开启新的指定窗口，正式结束需移除debug参数。

## 原生计时链路
`Recorder.RequestTrace` → 私有context → Worker → 私有Unix RPC的Profile位 → 新C ABI `anisette_headers_profiled` / `anisette_session_step_profiled` → Rust线程局部固定16槽计时 → 私有RPC时长元数据 → `timings.jsonl`。

同一次同步调用启用，关闭时不读取时钟；不通过HTTP头让客户端开启，不记录输入、设备ID、输入哈希、认证头、OTP、内存内容或错误内文。不打开pprof。Rust退出/异常会清理TLS，线程间不串数据。不能从本请求调用线程CPU推断其他原生辅助线程的开销。

固定阶段（墙钟ms）：json_decode、input_decode、state_decode、state_files、vm_create、vm_boot、header_routing、header_operation、header_encode、ffi_encode、ws_start、ws_finish、ws_routing、ws_set_routing、state_export、native_total。部分阶段嵌套，不能相加；未执行阶段为0（不等于已验证零成本）。`native_total`包含未单列的验证/清理等，差额不是已定位的锁等待。首次原生操作可能含惰性初始化，不能直接删除或缓存。

POST与WS都同时记录queue/backend/child_wall/调用线程CPU/RPC+分发；WS另有write_ms，不将等待客户端下一帧计入服务端本次计算。WS按白名单结果类型区分初始化/start/finish，失败也可分析；WS数据帧/s不是完整成功流程/s，更不是POST Headers/s。

## 构建与取证
新增C ABI是强链接符号，必须重建Rust静态库后再构建Go，不能拿旧archive静默运行缺失的埋点。保留原Unicorn上游，不使用此前实验watchdog模块作为本次默认库。

```
CARGO_TARGET_DIR=EXTERNAL_BUILD cargo build --offline --release --manifest-path rust-anisette/Cargo.toml -p anisette-ffi
CGO_ENABLED=1 CGO_LDFLAGS=-LEXTERNAL_BUILD/release go build -o EXTERNAL_BINARY .
python3 tools/summarize-native-stages.py PRIVATE_RUN/timings.jsonl
```

统计工具只读指定timings.jsonl，最多10000行，只输出固定阶段数字和白名单结果，忽略未知输入字段。按POST/Headers、WS各步骤分组报告平均/P95及有效样本数；少于20条标记不足，不给“已提速”结论。它不重放、不请求第三方，也不打开request.json。

验收先验证协议与隐私，再在候选实例检查真实业务采样。mock单元测试的成功结果只是固定响应夹具，不能当成真实计算成功或性能提升。未部署之前不能让用户以为线上已采到这些新阶段。
