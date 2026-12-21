# 已上线原生快路径的显式重建步骤（Linux x86-64）

普通 `build-anisette.sh` 仅执行锁定的 Cargo 构建，不会自动选择外部 Unicorn 补丁。不要假定一次普通 git pull/编译能复现线上原生优化。此文档与新 preparer 固化的是已验证的 metadata-analysis + move-dispatch 源码，不是整库或定向 `-mtune=ivybridge` 候选；后两者未获推广。

## 条件与外部输入

需项目锁定版本的原始 Unicorn sys 源码 `UPSTREAM_UNICORN_SYS`、目标主机上已有的 GCC8 绝对路径 `HOST_GCC`、项目 Rust workspace、Cargo 缓存和 `patch`。所有生成物放在项目外 `WORK`，隔离 Go 源码副本为 `SERVICE_COPY`。不会设置全局 CC、改生产二进制或自动重启。源码和补丁摘要不匹配时失败，不会静默降级或覆盖原件。

```sh
# 先设置 UPSTREAM_UNICORN_SYS、HOST_GCC、WORK、SERVICE_COPY。WORK 是空的外部父目录。
python3 tools/prepare-unicorn-runtime-combined.py --unicorn-dir "$UPSTREAM_UNICORN_SYS" --workspace rust-anisette --output "$WORK/runtime"
python3 tools/prepare-unicorn-host-opt.py --parent-manifest "$WORK/runtime/MANIFEST.json" --output "$WORK/o3"
python3 tools/prepare-unicorn-host-compiler.py --parent-manifest "$WORK/o3/MANIFEST.json" --compiler "$HOST_GCC" --output "$WORK/compiler"
python3 tools/prepare-unicorn-tcg-fastpaths.py --parent-manifest "$WORK/compiler/MANIFEST.json" --workspace rust-anisette --output "$WORK/current"
RUSTFLAGS="-C embed-bitcode=no" cargo --config "$WORK/current/cargo-patch.toml" build --release -p anisette-ffi --features packed-block-metadata-ab,stage-host-cpu --locked --offline --manifest-path "$WORK/current/workspace/Cargo.toml" --target-dir "$WORK/target"
mkdir -p "$SERVICE_COPY/bin"
cp "$WORK/target/release/libanisette_ffi.a" "$SERVICE_COPY/bin/libanisette_ffi.a"
NATIVE_ARCHIVE_SHA=$(sha256sum "$SERVICE_COPY/bin/libanisette_ffi.a" | awk '{print $1}')
(cd "$SERVICE_COPY" && QQTJS_REQUIRE_STAGE_HOST_CPU=1 CGO_ENABLED=1 go test -p=2 -ldflags="-buildid=qqtjs-native-$NATIVE_ARCHIVE_SHA" ./internal/worker -run '^(TestNativeProfiledErrorProtocol|TestNativeStageCPUCapabilityAndActualBuffer|TestNativeRequiredSourceProfile)$' -count=1 -v)
(cd "$SERVICE_COPY" && CGO_ENABLED=1 go build -p=2 -ldflags="-buildid=qqtjs-native-$NATIVE_ARCHIVE_SHA" -trimpath -o "$WORK/qqtjs" .)
```

`--workspace` 必须显式提供当前 Rust 源码，避免误用旧 compiler manifest 的历史副本。只在新副本内去掉一个 `unicorn-engine-sys` 锁条目的 registry source/checksum，以对应 Cargo path patch；不改变任何依赖版本，原 workspace/lock 不动。`--locked --offline` 的真实目标机校验不可省略；若缺缓存或依赖关系不一致，应停止检查，不去掉门槛强行构建。

## 验收边界

准备后 `qemu/tcg/optimize.c` SHA 为 `2df71d6a365ba772a4f9fda38d3b45d563d224c71550171f661c3fcc52108bed`，`qemu/tcg/tcg.c` SHA 为 `c95b8adc44992810e2e95c9d429951727414193596d934c04d08a4cf1b3d6ee8`。这只证明源码配方，不保证二进制逐字节重现 D747；编译路径、工具链及 Rust 构建还须核验。ABI/无效输入测试也不等于真实业务正确或实际加速，仍需公开原生功能测试、隔离回滚及经批准的客户端流程验收。

不读取 CoreADI 映像、请求头、设备数据或密钥，不改变客体/密码学算法、指令预算、超时、隔离或代码失效规则。补丁保留上游许可和版权上下文。

关键 parent 文件亦使用固定摘要，而非信任可编辑 manifest 自报的值。当前 profile 对应 `/opt/rh/devtoolset-8/root/usr/bin/gcc`；其它编译器路径/版本需要独立资格验证，不能冒充当前配方。这里核验关键源码和补丁，不是全目录供应链认证。

显式重建必须同时启用 `packed-block-metadata-ab,stage-host-cpu`。只开前者会得到 `0x302 / 17`，不能冒充线上 `0x702 / 34` 的配对 CPU 测量版。验收设置仅用于测试的 `QQTJS_REQUIRE_STAGE_HOST_CPU=1`，使严格 ABI 检查拒绝缺失特性的库；不改变运行时请求、鉴权或资源限制。

原生静态库不应隐含在 Go 链接缓存之外：以上将其 SHA 放入本次链接标识，验收基线/修改/回滚使用各自库摘要，保证执行对应归档，而不是复用此前的测试二进制。
