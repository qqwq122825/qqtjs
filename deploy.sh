#!/usr/bin/env bash
# Deploy from a trusted checkout. Python is bootstrapped only on a real install.
set -euo pipefail
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:$PATH
if ! command -v python3 >/dev/null; then
  for arg in "$@"; do
    case "$arg" in
      --dry-run|-h|--help)
        echo 'deploy.sh [--coreadi FILE] [--listen IP] [--port PORT] [--check-port 18090] [--data-dir DIR] [--rsproxy] [--baota] [--dry-run]'
        echo '仅预览：先安装 python3，再检测环境、校验 CoreADI、git pull --ff-only、构建、自检、部署。'
        exit 0 ;;
    esac
  done
  [[ $(uname -sm) == "Linux x86_64" ]] || { echo '仅支持 x86_64 Linux' >&2; exit 1; }
  [[ $EUID == 0 ]] || { echo '请用 sudo 运行 deploy.sh' >&2; exit 1; }
  # Do not source arbitrary repository files for OS metadata.
  grep -Eq '^ID="?(almalinux|rocky|centos|rhel|ubuntu|debian)"?$' /etc/os-release ||
    { echo '不支持的 Linux 发行版' >&2; exit 1; }
  if command -v apt-get >/dev/null; then
    apt-get update && apt-get install -y python3
  elif command -v dnf >/dev/null; then
    dnf -y install python3
  elif command -v yum >/dev/null; then
    yum -y install python3
  else
    echo '请先安装 Python 3.9+' >&2; exit 1
  fi
fi
exec python3 -IB - "$0" "$@" <<'PY'
import argparse
import fcntl
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import platform
import pwd
import re
import shutil
import signal
import stat
import subprocess as sp
import sys
import tempfile
import time

REPO = Path(sys.argv[1]).resolve().parent
PREFIX = Path('/opt/qqtjs')
CACHE = Path('/var/cache/qqtjs-build')
UNIT = Path('/etc/systemd/system/qqtjs.service')
ENV = Path('/etc/qqtjs/qqtjs.env')
SERVICE = UNIT.name
NAME = 'CoreADI-26.x86_64'
DIGEST = '4b6b320f08edcf5d65ed1141399b76a8d9323fee2045c577c5d2f30f35a5dae1'
MARK = '# Managed by qqtjs deploy.sh'
BUILDER = 'qqtjs-build'
step = '参数检查'


def stage(name):
    global step
    step = name
    print('==>', name, flush=True)


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def run(*cmd, user=None, env=None, cwd='/', capture=False, check=True, **kwargs):
    # Never inherit the administrator's secrets or toolchain overrides in builds.
    if user:
        account = pwd.getpwnam(user)
        kwargs.update(user=account.pw_uid, group=account.pw_gid, extra_groups=[])
        env = dict({'HOME': account.pw_dir, 'USER': user, 'PATH': '/usr/local/bin:/usr/bin:/bin'},
                   **(env or {}))
    return sp.run(cmd, cwd=cwd, env=env, check=check, text=True,
                  stdout=sp.PIPE if capture else None, stdin=sp.DEVNULL, **kwargs)


def output(*cmd, **kw):
    return run(*cmd, capture=True, **kw).stdout.strip()


def sha(path):
    h = hashlib.sha256()
    with path.open('rb') as f:
        for block in iter(lambda: f.read(1024*1024), b''):
            h.update(block)
    return h.hexdigest()


def options():
    p = argparse.ArgumentParser(prog='./deploy.sh', allow_abbrev=False,
                                description='qqtjs x86_64 Linux 换机部署（默认 systemd）')
    p.add_argument('--coreadi', metavar='FILE', default=os.getenv('QQTJS_ADI_BINARY'))
    p.add_argument('--port', type=int, help='正式端口，默认 8090')
    p.add_argument('--check-port', type=int, default=18090, help='临时自检端口，默认 18090')
    p.add_argument('--listen', help='监听 IP 或 IPv4:端口，默认 0.0.0.0')
    p.add_argument('--data-dir', help='独立绝对路径，默认 /var/lib/qqtjs')
    p.add_argument('--rsproxy', action='store_true', help='Rustup 和 Cargo 使用 rsproxy.cn')
    p.add_argument('--baota', action='store_true', help='只准备宝塔 Go 项目，不启用 systemd')
    p.add_argument('--dry-run', action='store_true', help='只预览，不安装、不下载、不写入、不启动')
    args = p.parse_args(sys.argv[2:])
    saved = {}
    if os.access(ENV, os.R_OK) and ENV.exists():
        lines = ENV.read_text().splitlines()
        require(lines and lines[0] == MARK, f'拒绝覆盖非托管配置：{ENV}')
        saved = dict(line.split('=', 1) for line in lines if '=' in line and not line.startswith('#'))
    host, port = saved.get('QQTJS_LISTEN', '0.0.0.0:8090').rsplit(':', 1)
    if args.listen:
        host = args.listen
        if ':' in host:
            host, port = host.rsplit(':', 1)
            require(args.port is None or args.port == int(port), '--listen 与 --port 冲突')
    args.host = str(ipaddress.IPv4Address(host))
    args.port = int(port) if args.port is None else args.port
    require(1024 <= args.port <= 65535 and 1024 <= args.check_port <= 65535
            and args.port != args.check_port, '正式和自检端口应在 1024–65535 且不能相同')
    args.addr = f'{args.host}:{args.port}'
    args.data = Path(args.data_dir or saved.get('PANEL_STATE_DIR', '/var/lib/qqtjs'))
    require(args.data.is_absolute() and len(args.data.parts) >= 3 and
            re.fullmatch(r'/[a-zA-Z0-9_./-]+', str(args.data)) and '..' not in args.data.parts,
            '--data-dir 需要独立绝对目录，不能含空格、符号链接或 ..')
    require(all(args.data != d and d not in args.data.parents and args.data not in d.parents
                for d in (REPO, PREFIX, CACHE, ENV.parent, UNIT.parent)), '数据目录不得与源码、程序、配置目录重叠')
    args.user = 'www' if args.baota else 'qqtjs'
    require(saved.get('QQTJS_USER', args.user) == args.user,
            '已有部署由另一种方式管理，请勿混用宝塔与 systemd')
    mirror = os.environ.get('QQTJS_CARGO_MIRROR', 'https://rsproxy.cn/index/' if args.rsproxy else '')
    require(not mirror or re.fullmatch(r'https://[A-Za-z0-9._:/-]+/', mirror),
            'QQTJS_CARGO_MIRROR 应为以 / 结尾的 HTTPS sparse 索引地址')
    args.mirror = mirror
    if saved:
        # Only replace previously generated files. Keep hand-edited units/env intact.
        old = argparse.Namespace(data=Path(saved['PANEL_STATE_DIR']),addr=saved['QQTJS_LISTEN'],
                                 user=args.user)
        previous, unit = config(old)
        require(ENV.read_text()==previous, f'已有手工修改，未覆盖：{ENV}')
        if not args.baota and UNIT.is_file():
            require(UNIT.read_text()==unit, f'已有手工修改，未覆盖：{UNIT}')
    return args


def platform_info():
    release = {}
    if Path('/etc/os-release').is_file():
        for line in Path('/etc/os-release').read_text().splitlines():
            key, _, val = line.partition('=')
            release[key] = val.strip('"')
    distro = release.get('ID', 'unknown')
    print('系统:', platform.system(), distro, release.get('VERSION_ID', ''), platform.machine())
    managers = ('apt-get',) if distro in ('ubuntu', 'debian') else ('dnf', 'yum')
    return distro, next((m for m in managers if shutil.which(m)), None)


def find_core(a):
    paths = ([Path(a.coreadi).absolute()] if a.coreadi else []) + [
        a.data/NAME, PREFIX/NAME, REPO/NAME, REPO/'assets'/NAME, REPO/'bin'/NAME,
        Path.cwd()/NAME, Path('/www/server/qqtjs-data')/NAME, Path('/opt')/NAME]
    for path in paths:
        try:
            if path.is_file():
                return path
        except PermissionError:
            if not a.dry_run:
                raise
    return None


def preview(a, pm, core):
    print('[dry-run] 仅预览；实际部署要求 x86_64 Linux、root、受信任的干净 Git 仓库。')
    if a.coreadi:
        print('指定路径（本次不校验）：', a.coreadi)
    print('CoreADI:', core or f'未找到可访问的 {NAME}，请提供 --coreadi；不自动下载', 'SHA-256:', DIGEST)
    print(pm or '按发行版选择 apt-get/dnf/yum', '按需安装 git curl tar gzip binutils make cmake clang gcc g++ libclang 开发包')
    print('检查 Go >= 1.23、rustc/cargo >= 1.95；缺失时在构建账户下安装，rustup:', 'rsproxy' if a.rsproxy else '默认或环境变量', 'Cargo:', a.mirror or '默认')
    print('git pull --ff-only → 备份 bin/qqtjs → 隔离执行 ./build-bt.sh --cgo → 检查 bin/libanisette_ffi.a 和 bin/qqtjs')
    print(f'curl http://127.0.0.1:{a.check_port}/v3/client_info → 停止临时实例 → 发布；失败恢复旧文件')
    print('生成', ENV, '和新密码文件（仅首次，0600）')
    print('宝塔模式：不操作 systemd' if a.baota else f'写入 {UNIT}，启动、检查 /healthz 并启用开机启动')
    show_config(a)


def show_config(a):
    print(f'''
宝塔 Go 项目等价配置（不要与 systemd 同时启动）
执行文件：{PREFIX}/bin/qqtjs
执行命令：{PREFIX}/bin/qqtjs -listen {a.addr} -adi-binary {PREFIX}/{NAME}
用户：{a.user}    端口：{a.port}
QQTJS_ADI_BINARY={PREFIX}/{NAME}
PANEL_STATE_DIR={a.data}
PANEL_PASSWORD_FILE={a.data}/panel-password
只放行可信客户端和管理 IP 到 {a.port}，不要开放 {a.check_port}。请妥善保管强密码，不要公开面板。''')


def packages(pm):
    apt = pm == 'apt-get'
    required = {'git':'git', 'curl':'curl', 'tar':'tar', 'gzip':'gzip', 'ar':'binutils',
                'make':'make', 'cmake':'cmake', 'clang':'clang', 'gcc':'gcc',
                'g++':'g++' if apt else 'gcc-c++', 'useradd':'passwd' if apt else 'shadow-utils',
                'pkg-config':'pkg-config' if apt else 'pkgconf-pkg-config'}
    needed = [pkg for tool, pkg in required.items() if not shutil.which(tool)]
    for pkg in ['ca-certificates', 'libclang-dev' if apt else 'clang-devel',
                'libc6-dev' if apt else 'glibc-devel']:
        if apt:
            ok = output('dpkg-query','-W','-f=${Status}',pkg,check=False,stderr=sp.DEVNULL) == 'install ok installed'
        else:
            ok = run('rpm','-q',pkg,check=False,capture=True).returncode == 0
        if not ok:
            needed.append(pkg)
    if needed:
        print('安装缺失包：', *needed, flush=True)
        if apt:
            run(pm, 'update')
            run(pm, 'install', '-y', *needed, env=dict(os.environ, DEBIAN_FRONTEND='noninteractive'))
        else:
            run(pm, '-y', 'install', *needed)
    require(all(shutil.which(t) for t in required), '基础工具未装齐，请检查软件源或 PATH')


def account(name, home):
    try:
        info = pwd.getpwnam(name)
    except KeyError:
        require(name != 'www', '宝塔模式需要已存在的 www 用户')
        run('useradd', '--system', '--user-group', '--no-create-home', '--home-dir', home,
            '--shell', '/sbin/nologin' if Path('/sbin/nologin').exists() else '/usr/sbin/nologin', name)
        info = pwd.getpwnam(name)
    require(info.pw_uid != 0, '运行和构建账户均不得为 root')
    return info


def private_dir(path, owner):
    if not path.exists():
        path.mkdir(mode=0o700, parents=True)
        os.chown(path, owner.pw_uid, owner.pw_gid)
    st = path.lstat()
    require(stat.S_ISDIR(st.st_mode) and st.st_uid == owner.pw_uid and not st.st_mode & 0o022,
            f'{path} 必须是 {owner.pw_name} 拥有且其他人不可写的独立目录')


def fetch(url, dest, env):
    run('curl', '-q', '--proto', '=https', '--proto-redir', '=https', '-fsSL',
        '--retry', '3', '--connect-timeout', '15', '--max-time', '600', '-o', dest, url,
        user=BUILDER, env=env)


def toolchains(a, work):
    env = {'HOME': str(CACHE), 'CARGO_HOME': str(CACHE/'.cargo'), 'RUSTUP_HOME': str(CACHE/'.rustup'),
           'PATH': f'{CACHE}/go/bin:{CACHE}/.cargo/bin:/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin',
           'GOTOOLCHAIN': 'local'}
    for var in ('RUSTUP_DIST_SERVER','RUSTUP_UPDATE_ROOT','GOPROXY','CARGO_BUILD_JOBS'):
        if os.getenv(var):
            env[var] = os.environ[var]
    if a.rsproxy or env.get('RUSTUP_DIST_SERVER') == 'https://rsproxy.cn':
        env.update(RUSTUP_DIST_SERVER='https://rsproxy.cn', RUSTUP_UPDATE_ROOT='https://rsproxy.cn/rustup')

    def version(tool):
        try:
            v = output(tool, 'version' if tool == 'go' else '--version', user=BUILDER,
                       env=env, check=False, stderr=sp.DEVNULL)
        except (FileNotFoundError, PermissionError):
            return (0,0)
        m = re.search(r'\b(?:go)?(\d+)\.(\d+)(?:\.\d+)?(?:\s|$)', v)
        return tuple(map(int,m.groups())) if m else (0,0)

    if version('go') < (1,23):
        stage('安装 Go（独立工具链，不覆盖系统 Go）')
        meta = work/'go.json'
        fetch('https://go.dev/dl/?mode=json', meta, env)
        release = next(f for r in json.loads(meta.read_bytes()) if r['stable'] for f in r['files']
                       if f['os']=='linux' and f['arch']=='amd64' and f['kind']=='archive')
        archive = work/'go.tar.gz'
        fetch('https://go.dev/dl/'+release['filename'], archive, env)
        require(sha(archive) == release['sha256'], 'Go 归档 SHA-256 校验失败')
        run('tar','-xzf',archive,'-C',work,user=BUILDER,env=env)
        run('rm','-rf',CACHE/'go',user=BUILDER,env=env)
        run('mv',work/'go',CACHE/'go',user=BUILDER,env=env)
    if min(version('rustc'),version('cargo')) < (1,95):
        stage('rustup 安装或更新 Rust 工具链')
        env['RUSTUP_TOOLCHAIN'] = 'stable'
        if not (CACHE/'.cargo/bin/rustup').exists():
            url = env.get('RUSTUP_UPDATE_ROOT','https://static.rust-lang.org/rustup').rstrip('/')
            url += '/dist/x86_64-unknown-linux-gnu/rustup-init'
            exe = work/'rustup-init'
            fetch(url,exe,env)
            fetch(url+'.sha256',work/'rust.sha256',env)
            require(sha(exe)==(work/'rust.sha256').read_text().split()[0], 'rustup-init SHA-256 校验失败')
            run('chmod','700',exe,user=BUILDER,env=env)
            run(exe,'-y','--no-modify-path','--profile','minimal','--default-toolchain','stable',
                user=BUILDER,env=env)
        else:
            run('rustup','toolchain','install','stable','--profile','minimal','--no-self-update',
                user=BUILDER,env=env)
    require(version('go') >= (1,23) and min(version('rustc'),version('cargo')) >= (1,95),
            '请为 qqtjs-build 安装 Go ≥ 1.23 及 rustc/cargo ≥ 1.95 后重试')
    return env


def build(a, work, env):
    stage('隔离构建 ./build-bt.sh --cgo')
    src = work/'src'
    archive = work.parent/'source.tar'
    run('git','archive','--format=tar','-o',archive,'HEAD',cwd=REPO)
    archive.chmod(0o644)
    run('mkdir',src,user=BUILDER)
    run('tar','-xf',archive,'-C',src,user=BUILDER)
    if a.mirror:
        # Scoped to the disposable source tree, never edit ~/.cargo/config.toml.
        config = ('[source.crates-io]\nreplace-with = "deploy-mirror"\n'
                  f'[source.deploy-mirror]\nregistry = "sparse+{a.mirror}"\n')
        run('mkdir','-p',src/'.cargo',user=BUILDER)
        run('sh','-c','set -C; printf "%s" "$1" > .cargo/config.toml','sh',config,
            cwd=src,user=BUILDER)
    run('./build-bt.sh','--cgo',cwd=src,user=BUILDER,env=env)
    for name in ('libanisette_ffi.a','qqtjs'):
        path = src/'bin'/name
        require(path.is_file() and not path.is_symlink() and path.stat().st_size > 0,
                f'构建产物缺失或为空：bin/{name}')
    require(os.access(src/'bin/qqtjs',os.X_OK),'bin/qqtjs 不可执行')
    require(output('ar','t','bin/libanisette_ffi.a',cwd=src,user=BUILDER),'静态库中没有目标文件')
    return src/'bin'


def get_local(host, route):
    return output('curl','-q','--noproxy','*','-fsS','--max-time','2',
                  f'http://{host}{route}',stderr=sp.DEVNULL)


def smoke(a, test):
    stage(f'{a.check_port} 临时实例 /v3/client_info 自检')
    addr = f'127.0.0.1:{a.check_port}'
    info = pwd.getpwnam(a.user)
    log = test/'smoke.log'
    with log.open('w') as f:
        proc = sp.Popen([test/'qqtjs','-listen',addr,'-adi-binary',test/NAME],
                        cwd=test, user=info.pw_uid, group=info.pw_gid, extra_groups=[],
                        env={'PANEL_STATE_DIR':str(test/'empty-state'), 'PATH':'/usr/bin:/bin'},
                        stdin=sp.DEVNULL, stdout=f, stderr=sp.STDOUT)
        try:
            for _ in range(100):
                require(proc.poll() is None, '临时进程退出：'+log.read_text()[-800:])
                # Do not mistake an existing listener on 18090 for our new process.
                if 'listening on '+addr+' ' in log.read_text():
                    break
                time.sleep(.1)
            else:
                raise RuntimeError('临时进程未就绪，请确认自检端口空闲或改用 --check-port')
            raw = get_local(addr, '/v3/client_info')
            data = json.loads(raw)
            require(proc.poll() is None and isinstance(data,dict) and 'sample-a' not in raw
                    and all(isinstance(data.get(k),str) and data[k].strip()
                            for k in ('client_info','user_agent')),
                    'profile 缺失或为占位响应，拒绝发布')
        finally:
            if proc.poll() is None:
                proc.terminate()
            try:
                proc.wait(10)
            except sp.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise RuntimeError('临时实例停止超时')
    print('profile 结构正常，临时实例已停止')


def config(a):
    env = f'''{MARK}
QQTJS_ADI_BINARY={PREFIX}/{NAME}
PANEL_STATE_DIR={a.data}
PANEL_PASSWORD_FILE={a.data}/panel-password
QQTJS_LISTEN={a.addr}
QQTJS_USER={a.user}
'''
    unit = f'''{MARK}
[Unit]
Description=qqtjs
After=network.target

[Service]
Type=simple
User={a.user}
WorkingDirectory={PREFIX}
EnvironmentFile={ENV}
ExecStart={PREFIX}/bin/qqtjs -listen {a.addr} -adi-binary {PREFIX}/{NAME}
Restart=always
RestartSec=3
LimitNOFILE=65536
UMask=0077
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
'''
    return env,unit


def ensure_password(a, owner):
    private_dir(a.data,owner)
    path = a.data/'panel-password'
    if not path.exists() and not path.is_symlink():
        # Create and read as the service account, never follow a service-owned
        # link as root. No passwords in arguments, logs, or the unit.
        run('python3','-IB','-c',
            'import os,secrets; os.umask(0o077); f=open("panel-password","x"); '
            'f.write(secrets.token_urlsafe(32)+"\\n"); f.close()',cwd=a.data,user=a.user)
        return True
    st = path.lstat()
    require(stat.S_ISREG(st.st_mode) and st.st_uid==owner.pw_uid and stat.S_IMODE(st.st_mode)==0o600
            and 12 <= st.st_size <= 258, f'请检查 {path}：运行用户所有、0600、密码 12–256 字节')
    run('python3','-IB','-c',
        'import sys; sys.exit(not 12<=len(open("panel-password","rb").read().strip())<=256)',
        cwd=a.data,user=a.user)
    return False


def systemctl(*args, check=True):
    return run('systemctl', *args, check=check).returncode == 0


def preflight_service(a):
    if a.baota:
        require(not UNIT.exists(), '已存在 qqtjs.service，不可同时托管')
        return False, False
    require(shutil.which('systemctl') and Path('/run/systemd/system').is_dir(),
            '需要正在运行的 systemd；宝塔主机请用 --baota')
    fragment = output('systemctl','show','-p','FragmentPath','--value',SERVICE,check=False)
    require(not fragment or fragment == str(UNIT), '已有其他位置的 qqtjs.service，未接管')
    if UNIT.exists():
        require(ENV.is_file() and not UNIT.is_symlink() and UNIT.read_text().startswith(MARK+'\n'),
                f'拒绝覆盖非托管 unit：{UNIT}')
    return (systemctl('is-active','--quiet',SERVICE,check=False),
            systemctl('is-enabled','--quiet',SERVICE,check=False))


def verify_service(a):
    host = '127.0.0.1' if a.host == '0.0.0.0' else a.host
    for _ in range(40):
        pid = output('systemctl','show','-p','MainPID','--value',SERVICE,check=False)
        try:
            if (pid.isdecimal() and int(pid) > 0 and
                    Path('/proc',pid,'exe').samefile(PREFIX/'bin/qqtjs') and
                    get_local(f'{host}:{a.port}','/healthz') == 'ok' and
                    systemctl('is-active','--quiet',SERVICE,check=False)):
                return
        except (OSError,sp.CalledProcessError):
            pass
        time.sleep(.25)
    raise RuntimeError('正式服务未就绪，检查端口、SELinux 和 journalctl -u qqtjs')


class Release:
    """Keep rollback material private until the new service is healthy."""
    def __init__(self, tmp):
        self.dir = tmp/'backup'
        self.dir.mkdir(mode=0o700)
        self.old = {}
        self.changed = []

    def backup(self, path):
        if path in self.old:
            return
        require(not path.is_symlink(), f'拒绝覆盖符号链接：{path}')
        old = None
        if path.exists():
            require(path.is_file(), f'不是普通文件：{path}')
            old = self.dir/(str(len(self.old)) + '-' + path.name)
            run('cp','-a',path,old)
        self.old[path] = old
        with (self.dir/'manifest.txt').open('a') as f:
            print(old.name if old else '(new)',path,file=f)

    def put(self, src, dst, mode, gid=0):
        self.backup(dst)
        if dst.exists() and sha(dst)==sha(src):
            st = dst.stat()
            if (stat.S_IMODE(st.st_mode),st.st_uid,st.st_gid)==(mode,0,gid):
                return
        self.changed.append(dst)
        self.replace(src,dst,mode,gid)

    @staticmethod
    def replace(src,dst,mode=None,gid=0):
        with tempfile.TemporaryDirectory(dir=dst.parent) as folder:
            new = Path(folder)/'next'
            if mode is None:
                run('cp','-a',src,new)
            else:
                run('install','-m',format(mode,'o'),'-g',str(gid),src,new)
            os.replace(new,dst)

    def restore(self):
        for path in reversed(self.changed):
            if self.old[path] is None:
                path.unlink(missing_ok=True)
            else:
                self.replace(self.old[path],path)


def deploy(a,core,tmp,owner,active,enabled):
    work = tmp/'build'
    private_dir(work,pwd.getpwnam(BUILDER))
    stage('git pull --ff-only')
    require(not output('git','status','--porcelain',cwd=REPO),
            '仓库有未提交修改，请先提交或使用干净的部署副本')
    run('git','pull','--ff-only',cwd=REPO)
    stage('构建前备份')
    repo_bin = REPO/'bin'
    trusted_dir(repo_bin)
    release = Release(tmp)
    release.backup(repo_bin/'qqtjs')
    release.backup(repo_bin/'libanisette_ffi.a')
    stage('构建工具链检查')
    env = toolchains(a,work)
    built = build(a,work,env)
    test = tmp/'test'
    test.mkdir()
    test.chmod(0o755)
    for src, dst, mode in [(core,NAME,'640'),(built/'qqtjs','qqtjs','755')]:
        run('install','-m',mode,'-g',str(owner.pw_gid),src,test/dst)
    require(sha(test/NAME)==DIGEST,'CoreADI 复制后校验失败')
    smoke(a,test)
    stage('运行配置与原子发布')
    env_text, unit_text = config(a)
    (tmp/'config').write_text(env_text)
    (tmp/'unit').write_text(unit_text)
    trusted_dir(ENV.parent)
    trusted_dir(PREFIX/'bin')
    created = touched = enabling = False
    try:
        created = ensure_password(a,owner)
        release.put(test/NAME,PREFIX/NAME,0o640,owner.pw_gid)
        release.put(tmp/'config',ENV,0o600)
        release.put(test/'qqtjs',PREFIX/'bin/qqtjs',0o755)
        if not a.baota:
            release.put(tmp/'unit',UNIT,0o644)
        runtime_changed = created or bool(release.changed)
        backup = release.old[repo_bin/'qqtjs']
        if backup and sha(backup) != sha(test/'qqtjs'):
            release.put(backup,repo_bin/'qqtjs.bak',0o755)
        release.put(built/'libanisette_ffi.a',repo_bin/'libanisette_ffi.a',0o644)
        release.put(test/'qqtjs',repo_bin/'qqtjs',0o755)
        if not a.baota:
            stage('systemd 启动及健康检查')
            if runtime_changed or not active:
                if shutil.which('restorecon'):
                    run('restorecon',PREFIX/'bin/qqtjs',PREFIX/NAME,UNIT,ENV)
                touched = True
                systemctl('daemon-reload')
                systemctl('restart' if active else 'start',SERVICE)
            verify_service(a)
            if not enabled:
                enabling = True
                systemctl('enable',SERVICE)
    except BaseException:
        print('发布失败：正在恢复原程序、配置和服务状态',file=sys.stderr)
        try:
            if enabling:
                systemctl('disable',SERVICE,check=False)
            if touched:
                systemctl('stop',SERVICE,check=False)
            release.restore()
            if created:
                (a.data/'panel-password').unlink(missing_ok=True)
            if touched:
                systemctl('daemon-reload')
                if active:
                    systemctl('start',SERVICE)
        except BaseException:
            rescue = PREFIX/('recovery-' + tmp.name)
            release.dir.rename(rescue)
            print(f'自动恢复未完成，备份保留在 {rescue}，请人工检查！',file=sys.stderr)
            raise
        raise


def trusted_dir(path):
    if not path.exists():
        path.mkdir(parents=True,mode=0o755)
        path.chmod(0o755)
    st = path.lstat()
    require(stat.S_ISDIR(st.st_mode) and path.resolve()==path and st.st_uid==0
            and not st.st_mode & 0o022, f'{path} 需要 root 所有、非符号链接且其他用户不可写')


def main():
    a = options()
    distro, pm = platform_info()
    if a.dry_run:
        preview(a,pm,find_core(a))
        return
    require(platform.system()=='Linux' and platform.machine()=='x86_64', '仅支持 x86_64 Linux')
    require(distro in ('almalinux','rocky','centos','rhel','ubuntu','debian') and pm,
            '请使用带 apt-get、dnf 或 yum 的 EL 9 / Ubuntu 22.04+ / Debian 11+')
    require(os.geteuid()==0,'请用 sudo 运行 ./deploy.sh')
    require(sys.version_info >= (3,9),'请安装 Python 3.9+')
    require(a.data.resolve() == a.data, '数据目录路径不能含符号链接')
    require(REPO!=PREFIX and PREFIX not in REPO.parents and REPO not in PREFIX.parents,
            '请把源码克隆到独立目录（例如 /srv/qqtjs），/opt/qqtjs 用于发布')
    trusted_dir(REPO)
    require((REPO/'.git').is_dir(),'在目标机上使用 root 拥有的 Git 克隆目录，不是源码压缩包')
    with open('/run/qqtjs-deploy.lock','a') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        stage('CoreADI SHA-256 校验')
        core = find_core(a)
        require(core,f'找不到 {NAME}，请提供 --coreadi /绝对路径/{NAME} 或 QQTJS_ADI_BINARY')
        print('使用',core)
        require(sha(core)==DIGEST,f'{core} SHA-256 不符，应为 {DIGEST}，已停止')
        active,enabled = preflight_service(a)
        stage('系统依赖')
        packages(pm)
        builder = account(BUILDER,CACHE)
        owner = account(a.user,a.data)
        require(builder.pw_uid != owner.pw_uid,'构建与运行用户必须独立')
        private_dir(CACHE,builder)
        trusted_dir(PREFIX)
        with tempfile.TemporaryDirectory(prefix='.deploy-',dir=PREFIX) as name:
            tmp = Path(name)
            tmp.chmod(0o711)
            deploy(a,core,tmp,owner,active,enabled)
    print('宝塔文件就绪，请在面板启动或重启项目。' if a.baota else 'qqtjs.service 已通过自检与正式健康检查。')
    show_config(a)


if __name__ == '__main__':
    signal.signal(signal.SIGTERM,lambda *_: sys.exit(143))
    try:
        main()
    except (Exception, KeyboardInterrupt) as exc:
        print(f'部署失败 [{step}]：{exc or "操作中断"}。请检查以上错误后重试。',file=sys.stderr)
        sys.exit(1)
PY
