# 限时私有调试采样

默认关闭。生产主进程可加 `-debug-dir /www/server/qqtjs-data/debug -debug-duration 15m`，最长30分钟，自动停止记录；此参数需要重启。没有新增 HTTP/pprof 公网入口，没有修改鉴权、白名单、容量或业务协议。

路径必须由服务用户拥有且0700、不能是符号链接；每次运行创建独立0700 `run-*` 子目录。文件0600：

- `request.json`：最多一份HTTP200 POST请求的 `identifier` 和 `adi_pb`，忽略其他字段。它包含敏感设备状态，只留本服务器，不提交Git、不贴聊天，不采集密码、Cookie、IP、完整HTTP头或响应。HTTP200可能是GetHeadersError，不代表业务成功。
- `timings.jsonl`：每10个POST采1个，最多10000行；第一份待捕获请求也会留下对应元数据。固定256项异步队列，满则丢采样，不等磁盘。只记时间、大小、状态和白名单枚举Headers/GetHeadersError，不记响应内容。
- `summary.json`：生效/截止时间、总观察POST数、写入/丢弃行、样本是否保存、写入错误数，每秒更新。有效期结束或正常停止后active=false。

同一请求计量：queue_ms槽等待、read_ms读请求体、backend_ms调用后端含IPC/调度、native_wall_ms兼容旧字段（多进程时含RPC的墙钟）、child_wall_ms子进程实际原生墙钟、rpc_and_dispatch_ms两者之差（IPC/编解码/调度合计，非纯socket耗时）、native_thread_cpu_ms子进程实际线程CPU、total_ms整体处理。非计算请求CPU=-1。它们不是不同请求的滚动均值，不能把跨线程CPU当全进程CPU。超时504保留已经返回的原生计时；槽满429也记录实际等待。

只采POST JSON，不采WS设备认证帧。WS负载使用既有会话/VM/拒载统计与OS线程等待状态观测。采样停止不删除敏感样本；操作者分析完成后应按自己的数据保留策略处理。

回退：删除debug两个启动参数并重启（或等待自动到期仅停止记录）；旧版本程序不认识debug参数，替换旧程序时必须移除它们。自动到期后再次重启仍会按参数开启一段新窗口，正式结束调试应移除启动参数。不同进程/引擎均不改变原生算法，不自动重放采集的设备请求。
