# Go 多进程计算试验（不替换 8090）

目标：将原生 VM 创建/销毁所争用的单进程地址空间拆开，比较 1/4/8 个进程的有效吞吐。不是“增加 goroutine 就增加 CPU”，也不是 3000 成功计算/s 的承诺。

## 构建与部署

```sh
CGO_ENABLED=0 go build -trimpath -o bin/qqtjs-canary ./cmd/qqtjs-canary
# 以下 worker-binary 必须是原有原生 cgo 构建，不能是 mock/nocgo 计算版。
bin/qqtjs-canary -plan -workers 4 -slots 40 -sessions 3000 -ws-vms 3000 -cpus 40
```

新建独立 0700、运行用户所有的状态目录。以现有服务用户运行试验，不以 root 跑计算；例如：

```sh
runuser -u www -- /opt/qqtjs/canary/qqtjs-canary \
  -worker-binary /opt/qqtjs/bin/qqtjs \
  -coreadi /opt/qqtjs/CoreADI-26.x86_64 \
  -listen 127.0.0.1:18080 -state-dir /www/server/qqtjs-canary \
  -workers 4 -slots 40 -cpus 40 -sessions 3000 -ws-vms 3000
```

入口和 worker 都仅绑定回环地址；不调整防火墙、不改生产配置/二进制、不占用 8090。只转发原有三个计算路径；管理面板、密码、Cookie、Authorization 不向子进程或上游传递。worker 分配到独立 state-dir 和后台端口。每条 WS 由同一个后端承载至连接结束；POST 只尝试一个后端，不重放可能有状态的调用。

父进程退出/任一子进程退出：关闭入口并终止、回收全部子进程；8 秒内不退出则 kill。向父进程发送 SIGTERM 即回滚本次试验；保留私有日志与配置用于审计。**不是生产高可用实现**：没有线上管理面板聚合、滚动升级和跨进程会话迁移；目前不能直接替换 8090。

总槽位/会话/VM/Go CPU 与 Go 软内存预算会精确分摊，不会给每个进程都设置 3000。GoMemory 不包括 Rust/Unicorn 原生内存；GOMAXPROCS 也不限制 cgo CPU，真正的原生并发仍受分配的槽位控制。每个进程单独的启动级 TCP 连接上限仍存在。

## 本地测试 JSON 与压测

```sh
python3 tools/canary-bench.py --generate-fixture /private/path/synthetic-lifecycle.json
python3 tools/canary-bench.py --url http://127.0.0.1:18080 \
  --fixture /private/path/synthetic-lifecycle.json --kind synthetic-lifecycle \
  --rate 5 --seconds 10 --concurrency 8
```

合成 fixture 是未 provision 的公开固定测试身份和空状态文件系统，用于走 Runtime new/boot/销毁生命周期和错误路径；预期不能产生有效认证结果。`business_error` 和 HTTP 200 都不会算作 `business_success_qps`。只有结构合法、字段可解码的真实 headers 才计入协议级成功；不代表第三方业务验收。

工具仅访问字面回环 IP，不使用环境代理、不跟随重定向、不记录请求或响应秘密；默认 85% 整机 CPU 或内存余量低于 10%/2GiB 时停止继续投递。guard 为保护线上设置，不是容量限制；并发/速率可显式调整。线程型 Python 客户端可能先成为瓶颈，因此此工具定位为受控对照，不用于单独证明 3000/s。

## 对照矩阵

- 进程数：1 / 4 / 8；总槽：40 / 64 / 88；1/4/8 进程总 Go CPU 预算均 40。
- 先少量合成生命周期请求验证；再使用真实、已授权、同分布的有效 fixture 比较成功 QPS 和 P95；合成错误路径吞吐不得替代真实业务吞吐。
- 不同时跑多组大负载，不向第三方发请求。CPU 已高时不继续加压。
- 采集相同窗口的进程/整机 CPU、D 状态、rwsem 等待、RSS、业务成功率、429、排队及端到端 P95。
- 若多进程提高有效吞吐且降低 rwsem 等待，才设计生产接管和管理聚合。未通过时保留原服务，不升级 8090。
