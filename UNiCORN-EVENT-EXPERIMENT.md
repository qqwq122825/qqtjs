# 实验：Unicorn Linux 超时看门狗事件唤醒

**非默认构建，尚未作性能承诺。** 上游Unicorn2.1.5 uc.c的TIMEOUT_STEP=2微秒，看门狗循环usleep后检查结束/超时。高并发下可能有额外唤醒、上下文切换和系统CPU成本；发现代码不等于已证明其占大头。

实验只改Linux超时看门狗，不改ADI、指令语义、返回结果、指令预算和超时值。改为CLOCK_MONOTONIC绝对截止时间条件变量等待，正常结束主动signal并join；到期仍uc_emu_stop并设置timed_out。初始化失败或不常用的大超时回退原实现。保留5秒执行截止和5000万指令预算，绝不通过关掉保护加速。

`tools/prepare-unicorn-event.py`校验官方2.1.5 uc.c SHA256，复制Cargo缓存包和本项目Rust工作区到新的外部目录，只改副本uc.c，生成真实patch、manifest和Cargo override。原Cargo缓存、原Cargo.lock和默认构建不变。输出目录必须新建且在源目录外。构建时向Cargo显式传该config，且只用副本manifest；副本lock允许为路径覆盖重新解析，但不得升级其他依赖。

Linux先运行`tools/test-unicorn-event.c`：200次提前完成不误超时、10ms截止确实触发、超大超时回退。再对修改前后Rust release单测运行完整预算/故障/状态隔离回归，以及授权真实输入的最多4次分段测试（外层60s硬限时）。未知收益不得直接替换生产。MacOS构建走原始看门狗，不得用Mac测试声称Linux路径通过。

回退：默认上游构建或原生库/程序备份；不更改容量、密码、设备状态；试验目录保留取证。此实验不是现成GPU/AES加速模块，不缓存请求头，不更换为未经验证的第三方fork。
