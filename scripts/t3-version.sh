#!/usr/bin/env bash
# 解析 t3code 子模块给定提交（默认 HEAD）的完整提交号、10 位短提交号与产物版本号：
#   t3_sha     40 位完整提交号
#   t3_rev     前 10 位（不受 git core.abbrev 或对象碰撞影响）
#   t3_version 精确指向 v<base> 标签时为 <base>；<base> 已含预发布段时为 <base>.og-<t3_rev>；否则为 <base>-og-<t3_rev>
resolve_t3_version() {
  local ref=${1:-HEAD}
  t3_sha=$(git -C t3code rev-parse "${ref}^{commit}")
  t3_rev=${t3_sha:0:10}
  local base
  base=$(git -C t3code show "${t3_sha}:apps/server/package.json" | sed -n 's/^  "version": "\([^"]*\)",\{0,1\}$/\1/p' | head -n 1)
  [ -n "$base" ] || { echo "cannot read the version from t3code/apps/server/package.json at $t3_rev" >&2; return 1; }
  if git -C t3code tag --points-at "$t3_sha" | grep -qxF "v$base"; then
    t3_version=$base
  else
    case "$base" in *-*) t3_version="${base}.og-${t3_rev}" ;; *) t3_version="${base}-og-${t3_rev}" ;; esac
  fi
}

# 按与 resolve_t3_version 一致的规则校验归档版本号 $1 是否对应目标 10 位修订号 $2（供 fetch-t3-runtime.sh 使用；build-runtime-multiarch.sh 在其 Python 校验段内保持相同规则）：
#   - 拒绝版本号中任意 10 位十六进制 -og-<rev> / .og-<rev> 标记指向其他提交（如 0.1.7-og-cccccccccc+buildlog.og-bbbbbbbbbb）；
#   - 以 -og-<10hex> 或 .og-<10hex> 结尾时直接证明对应目标提交；
#   - 其余纯发布或精确匹配 v<base> 标签的预发布版本（如 0.1.7 或 0.1.7-og-preview）仅在 $3="1"（已由 git 提交或镜像 org.opengent.t3code.commit 标签独立证明）时通过。
verify_t3_archive_version() {
  python3 -c '
import re, sys
ver, rev, commit_proven = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
if not ver or not re.fullmatch(r"[0-9a-f]{10}", rev):
    sys.exit(1)
for m in re.finditer(r"[-.]og-([0-9a-f]{10})(?=$|[^0-9a-zA-Z])", ver):
    if m.group(1) != rev:
        sys.exit(1)
if re.search(r"[-.]og-[0-9a-f]{10}$", ver):
    sys.exit(0)
sys.exit(0 if commit_proven else 1)
' "$1" "$2" "${3:-0}"
}

# 持 runtime/.build/.t3-archive.lock 排他锁监督暂存构建子进程，并由持锁父进程亲自完成最终内核级原子目录交换：
#   - 子进程只负责在私有暂存目录准备并校验归档，再经 commit_t3_archive_stage 登记暂存路径，子进程自身绝不执行目标目录交换；
#     即使持锁父进程遭 SIGKILL 立即死亡，失锁子进程也无任何交换逻辑，绝不可能改写 runtime/.build/t3-archive；
#   - 信号处理器只写自唤醒管道并记录取消信号（不调用非重入的 Popen.wait），由主循环统一终止并回收整个子进程组后再释放排他锁。
exec_t3_archive_writer() {
  if [ -n "${_T3_STAGE_OUT_FILE:-}" ]; then
    return 0
  fi
  mkdir -p runtime/.build
  exec python3 -c '
import ctypes, errno, fcntl, os, platform, select, shutil, signal, subprocess, sys, tempfile, time

def atomic_swap_dir(src, dst):
    if cancel_sig != 0:
        sys.exit(128 + cancel_sig)
    if not os.path.lexists(dst):
        os.rename(src, dst)
        return
    sysname = platform.system()
    libc = ctypes.CDLL(None, use_errno=True)
    if sysname == "Darwin":
        rc = libc.renamex_np(os.fsencode(src), os.fsencode(dst), ctypes.c_uint(2))
        if rc != 0:
            err = ctypes.get_errno()
            raise OSError(err, os.strerror(err), src, None, dst)
    elif sysname == "Linux":
        AT_FDCWD = -100
        RENAME_EXCHANGE = 2
        if hasattr(libc, "renameat2"):
            rc = libc.renameat2(
                ctypes.c_int(AT_FDCWD), os.fsencode(src),
                ctypes.c_int(AT_FDCWD), os.fsencode(dst),
                ctypes.c_uint(RENAME_EXCHANGE),
            )
        else:
            arch = platform.machine()
            nr = {"x86_64": 316, "aarch64": 276, "riscv64": 276}.get(arch)
            if nr is None:
                raise RuntimeError(f"unsupported Linux architecture for renameat2: {arch}")
            libc.syscall.restype = ctypes.c_long
            rc = libc.syscall(
                ctypes.c_long(nr),
                ctypes.c_int(AT_FDCWD), ctypes.c_char_p(os.fsencode(src)),
                ctypes.c_int(AT_FDCWD), ctypes.c_char_p(os.fsencode(dst)),
                ctypes.c_uint(RENAME_EXCHANGE),
            )
        if rc != 0:
            err = ctypes.get_errno()
            raise OSError(err, os.strerror(err), src, None, dst)
    else:
        raise RuntimeError(f"unsupported platform for atomic directory swap: {sysname}")

def pg_alive(pgid):
    try:
        os.killpg(pgid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True

def reap_group(proc):
    pgid = proc.pid
    try:
        os.killpg(pgid, signal.SIGTERM)
        os.killpg(pgid, signal.SIGCONT)
    except ProcessLookupError:
        pass
    deadline = time.monotonic() + 1.0
    while time.monotonic() < deadline:
        if proc.poll() is not None and not pg_alive(pgid):
            break
        time.sleep(0.02)
    try:
        os.killpg(pgid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    proc.wait()
    kill_deadline = time.monotonic() + 1.0
    while time.monotonic() < kill_deadline and pg_alive(pgid):
        time.sleep(0.02)

cancel_sig = 0
wake_r, wake_w = os.pipe()
os.set_blocking(wake_r, False)
os.set_blocking(wake_w, False)
os.set_inheritable(wake_r, False)
os.set_inheritable(wake_w, False)

def on_signal(signum, _frame):
    global cancel_sig
    cancel_sig = signum
    try:
        os.write(wake_w, b"\x01")
    except OSError:
        pass

CANCEL_SIGS = (signal.SIGTERM, signal.SIGINT, signal.SIGHUP)
for sig in CANCEL_SIGS:
    signal.signal(sig, on_signal)

def launch_child(argv, env):
    # 启动取消截止点：先屏蔽取消信号再检查已记录的 cancel_sig，确保截止点前已记录的信号必定阻止 Popen 并返回 128+sig。
    signal.pthread_sigmask(signal.SIG_BLOCK, CANCEL_SIGS)
    try:
        if cancel_sig != 0:
            sys.exit(128 + cancel_sig)
        return subprocess.Popen(
            argv,
            env=env,
            start_new_session=True,
            preexec_fn=lambda: signal.pthread_sigmask(signal.SIG_UNBLOCK, CANCEL_SIGS),
        )
    finally:
        signal.pthread_sigmask(signal.SIG_UNBLOCK, CANCEL_SIGS)

def publish_stage(src, dst):
    # 发布取消截止点：先屏蔽取消信号再检查已记录的 cancel_sig，确保截止点前已记录的信号必定阻止目录交换并返回 128+sig。
    signal.pthread_sigmask(signal.SIG_BLOCK, CANCEL_SIGS)
    try:
        if cancel_sig != 0:
            sys.exit(128 + cancel_sig)
        atomic_swap_dir(src, dst)
    finally:
        signal.pthread_sigmask(signal.SIG_UNBLOCK, CANCEL_SIGS)

with open("runtime/.build/.t3-archive.lock", "a") as lock_file:
    os.set_inheritable(lock_file.fileno(), False)
    while True:
        if cancel_sig != 0:
            for fd in (wake_r, wake_w):
                try:
                    os.close(fd)
                except OSError:
                    pass
            sys.exit(128 + cancel_sig)
        try:
            fcntl.flock(lock_file.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            break
        except BlockingIOError:
            try:
                select.select([wake_r], [], [], 0.05)
                while os.read(wake_r, 64):
                    pass
            except OSError as exc:
                if exc.errno not in (errno.EAGAIN, errno.EWOULDBLOCK, errno.EINTR):
                    raise

    if cancel_sig != 0:
        for fd in (wake_r, wake_w):
            try:
                os.close(fd)
            except OSError:
                pass
        sys.exit(128 + cancel_sig)

    stage_fd, stage_out_path = tempfile.mkstemp(dir="runtime/.build", prefix=".t3-stage-out.")
    os.close(stage_fd)
    parent_stage_dir = tempfile.mkdtemp(dir="runtime/.build", prefix=".t3-archive.")
    parent_work_dir = tempfile.mkdtemp(prefix="t3-build-work.")
    committed_stage = ""
    try:
        env = dict(
            os.environ,
            _T3_ARCHIVE_LOCKED="ex",
            _T3_STAGE_DIR=parent_stage_dir,
            _T3_WORK_DIR=parent_work_dir,
            _T3_STAGE_OUT_FILE=stage_out_path,
        )
        proc = launch_child(sys.argv[1:], env)

        while cancel_sig == 0 and proc.poll() is None:
            try:
                select.select([wake_r], [], [], 0.05)
                while os.read(wake_r, 64):
                    pass
            except OSError as exc:
                if exc.errno not in (errno.EAGAIN, errno.EWOULDBLOCK, errno.EINTR):
                    raise

        if cancel_sig != 0:
            reap_group(proc)
            sys.exit(128 + cancel_sig)

        rc = proc.wait()
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        if cancel_sig != 0:
            sys.exit(128 + cancel_sig)
        if os.path.isfile(stage_out_path):
            committed_stage = open(stage_out_path, encoding="utf-8").read().strip()
        if rc != 0:
            sys.exit(rc)
        if not committed_stage or committed_stage != parent_stage_dir or not os.path.isdir(parent_stage_dir):
            sys.stderr.write("t3-archive writer completed without producing a staged directory\n")
            sys.exit(1)

        dst = "runtime/.build/t3-archive"
        publish_stage(parent_stage_dir, dst)
        for name in sorted(os.listdir(dst)):
            if not name.startswith("."):
                print(name)
        sys.exit(0)
    finally:
        for path in (parent_stage_dir, parent_work_dir):
            if path and os.path.lexists(path):
                if os.path.isdir(path) and not os.path.islink(path):
                    shutil.rmtree(path, ignore_errors=True)
                else:
                    try:
                        os.unlink(path)
                    except OSError:
                        pass
        try:
            os.remove(stage_out_path)
        except OSError:
            pass
        for fd in (wake_r, wake_w):
            try:
                os.close(fd)
            except OSError:
                pass
' "$@"
}

# 校验单份 T3 归档 $1（类型 $2 取 cli 或 web，目标修订 $3）：
#   - 完整读取 gzip 流至 EOF（检测截断或损坏的 8 字节 gzip 尾校验 CRC/ISIZE）；
#   - 拒绝符号链接、硬链接、设备/管道等非普通文件/目录成员，拒绝绝对路径与 .. 遍历；
#   - CLI 归档拒绝 ./ 前缀（与 runtime/Dockerfile 的 tar --strip-components=1 对齐），校验 <top>/t3 与 <top>/client/index.html
#     共享同一顶层目录、无重复路径、非空且对 runtime UID 10001 可读可执行（t3 mode & 0005 == 0005，index.html mode & 0004 == 0004），
#     且任何显式父目录条目必须是目录且 mode & 0005 == 0005；
#   - Web 归档校验无重复 index.html、非空且 mode & 0004 == 0004，若含显式 . 目录条目也必须 mode & 0005 == 0005。
verify_t3_archive_file() {
  python3 - "$1" "$2" "$3" <<'PY'
import gzip, os, posixpath, re, sys, tarfile, zlib

path, kind, rev = sys.argv[1], sys.argv[2], sys.argv[3]
if kind not in ("cli", "web"):
    sys.stderr.write(f"unknown archive kind {kind!r}\n")
    sys.exit(2)
label = os.path.basename(path)
if not os.path.isfile(path):
    sys.stderr.write(f"missing {kind} archive {label} for t3code {rev}\n")
    sys.exit(1)
if os.path.getsize(path) <= 0:
    sys.stderr.write(f"empty {kind} archive {label} for t3code {rev}\n")
    sys.exit(1)
try:
    # 必须把 gzip 流完整读到 EOF，才会触发 CRC32/ISIZE 尾校验（tarfile 在 tar 零块结束时会提前停止）。
    with gzip.open(path, "rb") as gz:
        while gz.read(65536):
            pass
    with tarfile.open(path, "r:gz") as tf:
        members = tf.getmembers()
except (tarfile.TarError, gzip.BadGzipFile, zlib.error, EOFError, OSError) as exc:
    sys.stderr.write(f"corrupt {kind} archive {label} for t3code {rev}: {exc}\n")
    sys.exit(1)

cli_bin_re = re.compile(r"^[^/]+/t3$")
cli_index_re = re.compile(r"^[^/]+/client/index\.html$")
effective = {}
counts = {}

for m in members:
    if not (m.isfile() or m.isdir()):
        sys.stderr.write(f"unsupported tar member type {m.name!r} in {label} for t3code {rev}\n")
        sys.exit(1)
    raw = m.name
    if not raw or raw.startswith("/"):
        sys.stderr.write(f"unsafe absolute tar path {raw!r} in {label} for t3code {rev}\n")
        sys.exit(1)
    raw_parts = [p for p in raw.split("/") if p]
    if ".." in raw_parts:
        sys.stderr.write(f"unsafe traversal tar path {raw!r} in {label} for t3code {rev}\n")
        sys.exit(1)
    if kind == "cli" and (raw == "." or raw.startswith("./")):
        sys.stderr.write(f"leading ./ path {raw!r} incompatible with tar --strip-components=1 in {label} for t3code {rev}\n")
        sys.exit(1)
    norm = posixpath.normpath(raw.rstrip("/") or ".")
    effective[norm] = m
    counts[norm] = counts.get(norm, 0) + 1

if kind == "cli":
    bin_matches = [name for name in effective if cli_bin_re.match(name)]
    index_matches = [name for name in effective if cli_index_re.match(name)]
    if len(bin_matches) != 1 or len(index_matches) != 1:
        sys.stderr.write(f"incomplete cli archive {label} for t3code {rev}\n")
        sys.exit(1)
    bin_name, idx_name = bin_matches[0], index_matches[0]
    top_dir = posixpath.dirname(bin_name)
    client_dir = posixpath.dirname(idx_name)
    if posixpath.dirname(client_dir) != top_dir:
        sys.stderr.write(f"mismatched top-level directory between {bin_name} and {idx_name} in {label} for t3code {rev}\n")
        sys.exit(1)
    if counts[bin_name] != 1 or counts[idx_name] != 1:
        sys.stderr.write(f"duplicate required member in cli archive {label} for t3code {rev}\n")
        sys.exit(1)
    bin_m, idx_m = effective[bin_name], effective[idx_name]
    if not (bin_m.isfile() and bin_m.size > 0 and (bin_m.mode & 0o005) == 0o005):
        sys.stderr.write(f"invalid or non-world-executable CLI binary in {label} for t3code {rev}\n")
        sys.exit(1)
    if not (idx_m.isfile() and idx_m.size > 0 and (idx_m.mode & 0o004) == 0o004):
        sys.stderr.write(f"invalid or unreadable client index in {label} for t3code {rev}\n")
        sys.exit(1)
    for parent in (top_dir, client_dir):
        pm = effective.get(parent)
        if pm is not None and not (pm.isdir() and (pm.mode & 0o005) == 0o005):
            sys.stderr.write(f"invalid or untraversable directory {parent} in {label} for t3code {rev}\n")
            sys.exit(1)
else:
    idx_m = effective.get("index.html")
    if idx_m is None or counts.get("index.html", 0) != 1:
        sys.stderr.write(f"missing or duplicate index.html in web archive {label} for t3code {rev}\n")
        sys.exit(1)
    if not (idx_m.isfile() and idx_m.size > 0 and (idx_m.mode & 0o004) == 0o004):
        sys.stderr.write(f"empty or unreadable index.html in web archive {label} for t3code {rev}\n")
        sys.exit(1)
    root_m = effective.get(".")
    if root_m is not None and not (root_m.isdir() and (root_m.mode & 0o005) == 0o005):
        sys.stderr.write(f"invalid or untraversable root directory in web archive {label} for t3code {rev}\n")
        sys.exit(1)
PY
}

# 校验归档目录 $1 中的全部三份 tar.gz（版本 $2，修订 $3）。
verify_t3_archive_contents() {
  local dir=$1 ver=$2 rev=$3
  verify_t3_archive_file "$dir/t3-${ver}-linux-x64.tar.gz" cli "$rev"
  verify_t3_archive_file "$dir/t3-${ver}-linux-arm64.tar.gz" cli "$rev"
  verify_t3_archive_file "$dir/t3-web-opengent-${ver}.tar.gz" web "$rev"
}

# 将已完整校验的暂存目录路径交给持 LOCK_EX 的父进程执行最终原子交换。
commit_t3_archive_stage() {
  local stage_path=$1
  [ -n "${_T3_STAGE_OUT_FILE:-}" ] || { echo "commit_t3_archive_stage must run under exec_t3_archive_writer" >&2; return 1; }
  printf '%s\n' "$stage_path" > "$_T3_STAGE_OUT_FILE"
}
