# Executed with /usr/bin/python3 -ISc on pre-helper runtime images. The script
# and action are fixed. No credential is interpolated into the command line.
import fcntl
import hashlib
import os
import secrets
import ssl
import stat
import subprocess
import sys

BASE = "/var/lib/opengent-runtime"
LIMIT = 65536


def require(condition):
    if not condition:
        raise ValueError()


def check_owner(info, mode):
    require(info.st_uid == info.st_gid == 10002 and info.st_mode == mode)


def open_identity():
    require(os.geteuid() == os.getegid() == 10002)
    with open("/proc/self/mountinfo", encoding="ascii", errors="replace") as mounts:
        entries = [line.split() for line in mounts]
    mount = [fields for fields in entries if fields[4] == BASE]
    require(len(mount) == 1 and mount[0][mount[0].index("-") + 1] == "tmpfs")
    require({"noexec", "nosuid", "nodev"} <= set(mount[0][5].split(",")))
    require(not any(f[4].startswith(BASE + "/identity") for f in entries))
    flags = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY
    fd = os.open("/", flags)
    for part in BASE.strip("/").split("/"):
        child = os.open(part, flags, dir_fd=fd)
        os.close(fd)
        fd = child
    base = os.fstat(fd)
    check_owner(base, stat.S_IFDIR | 0o700)
    fs = os.fstatvfs(fd)
    require(0 < fs.f_frsize * fs.f_blocks <= 16 << 20)
    try:
        child = os.open("identity", flags, dir_fd=fd)
    except FileNotFoundError:
        return None
    info = os.fstat(child)
    check_owner(info, stat.S_IFDIR | 0o700)
    require(info.st_dev == base.st_dev)
    os.fchdir(child)
    fcntl.flock(child, fcntl.LOCK_EX | fcntl.LOCK_NB)
    return child


def read_file(name):
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None
    with os.fdopen(fd, "rb") as f:
        info = os.fstat(fd)
        check_owner(info, stat.S_IFREG | 0o600)
        require(info.st_nlink == 1 and info.st_dev == os.stat(".").st_dev)
        content = f.read(LIMIT + 1)
        require(len(content) <= LIMIT and (content or name == ".needs-token"))
        return content


def valid_certificate():
    if read_file("instance.pem") is None:
        return False
    if read_file("instance-key.pem") is None:
        return False
    ca = read_file("ca.pem")
    if not ca:
        return False
    try:
        pin = os.environ.get("OPENGENT_TUNNEL_CA_FINGERPRINT", "").replace(":", "").lower()
        if pin and hashlib.sha256(ssl.PEM_cert_to_DER_cert(ca.decode("ascii"))).hexdigest() != pin:
            return False
        instance = os.environ.get("OPENGENT_INSTANCE_ID", "")
        cert = ssl._ssl._test_decode_cert("instance.pem")
        names = [v for rdn in cert["subject"] for k, v in rdn if k == "commonName"]
        uris = [v for k, v in cert.get("subjectAltName", ()) if k == "URI"]
        if not instance or names != [instance] or uris != ["opengent://instance/" + instance]:
            return False
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
        ctx.load_cert_chain("instance.pem", "instance-key.pem", password=b"")
        return subprocess.run(
            ["/usr/bin/openssl", "verify", "-trusted", "ca.pem", "instance.pem"],
            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            timeout=1, check=False,
        ).returncode == 0
    except (ValueError, ssl.SSLError):
        return False


def run():
    token = None
    if sys.argv[1] == "write":
        header = sys.stdin.buffer.read(4)
        size = int.from_bytes(header, "big")
        require(len(header) == 4 and 0 < size <= LIMIT)
        token = sys.stdin.buffer.read(size)
        require(len(token) == size and not any(c in token for c in b"\x00\r\n\t "))
    else:
        require(sys.argv[1] == "status")
    if open_identity() is None:
        require(token is None)
        return "unready"
    marker = read_file(".needs-token")
    if marker is None and valid_certificate():
        return "valid"
    for suffix in ("", ".claimed", ".pending"):
        current = read_file("bootstrap-token" + suffix)
        if current is not None:
            if token is None:
                return "pending"
            return "reserved" if secrets.compare_digest(current, token) else "conflict"
    if token is None:
        return "missing" if marker is not None else "ready"
    name = ".bootstrap-" + secrets.token_hex(16)
    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        with os.fdopen(fd, "wb") as f:
            os.fchmod(fd, 0o600)
            f.write(token)
            f.flush()
            os.fsync(fd)
        os.link(name, "bootstrap-token", follow_symlinks=False)
    finally:
        os.unlink(name)
    return "written"


try:
    print(run())
except BlockingIOError:
    print("busy")
except Exception:
    sys.exit(1)
