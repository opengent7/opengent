package oginit

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/opengent7/opengent/server/internal/pki"
)

const (
	DockerIdentityDir      = RuntimeStateDir + "/identity"
	dockerToken            = "bootstrap-token"
	maxDockerIdentityBytes = 64 << 10
)

var errDockerIdentity = errors.New("unsafe or unavailable Docker runtime identity")

func RunDockerIdentity(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 1 || (args[0] != "status" && args[0] != "write") || stdout == nil || os.Geteuid() != 10002 || os.Getegid() != 10002 {
		return errDockerIdentity
	}
	var token []byte
	if args[0] == "write" {
		var err error
		token, err = readDockerToken(stdin)
		if err != nil {
			return errDockerIdentity
		}
		defer clear(token)
	}
	root, err := openDockerIdentity()
	if errors.Is(err, os.ErrNotExist) && token == nil {
		_, err = io.WriteString(stdout, "unready\n")
		return err
	}
	if err != nil {
		return errDockerIdentity
	}
	defer func() { _ = root.Close() }()
	instance := os.Getenv("OPENGENT_INSTANCE_ID")              //nolint:forbidigo // inherited runtime identity binding
	fingerprint := os.Getenv("OPENGENT_TUNNEL_CA_FINGERPRINT") //nolint:forbidigo // inherited public CA pin
	state, err := dockerIdentity(root, instance, fingerprint, token)
	if err != nil {
		return errDockerIdentity
	}
	_, err = io.WriteString(stdout, state+"\n")
	return err
}

func readDockerToken(r io.Reader) ([]byte, error) {
	var size uint32
	if r == nil || binary.Read(r, binary.BigEndian, &size) != nil || size == 0 || size > maxDockerIdentityBytes {
		return nil, errDockerIdentity
	}
	token := make([]byte, size)
	if _, err := io.ReadFull(r, token); err != nil || bytes.ContainsAny(token, "\x00\n\r\t ") {
		return nil, errDockerIdentity
	}
	return token, nil
}

func openDockerIdentity() (*os.Root, error) {
	if err := VerifyEphemeralTmpfs(RuntimeStateDir, 10002, 10002); err != nil {
		return nil, errDockerIdentity
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, errDockerIdentity
	}
	mi := parseMountInfo(string(mounts), DockerIdentityDir)
	if mi.mountPoint != RuntimeStateDir || mi.fsType != "tmpfs" || mi.flags != stNoExec|stNoSuid|stNoDev {
		return nil, errDockerIdentity
	}
	parent, err := os.OpenRoot(RuntimeStateDir)
	if err != nil {
		return nil, errDockerIdentity
	}
	defer func() { _ = parent.Close() }()
	info, err := parent.Lstat("identity")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode() != os.ModeDir|0o700 {
		return nil, errDockerIdentity
	}
	owner := info.Sys().(*syscall.Stat_t)
	base, err := parent.Stat(".")
	if err != nil || owner.Uid != 10002 || owner.Gid != 10002 || owner.Dev != base.Sys().(*syscall.Stat_t).Dev {
		return nil, errDockerIdentity
	}
	root, err := parent.OpenRoot("identity")
	if err != nil {
		return nil, errDockerIdentity
	}
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(info, pinned) {
		_ = root.Close()
		return nil, errDockerIdentity
	}
	return root, nil
}

func dockerIdentity(root *os.Root, instance, pin string, token []byte) (string, error) {
	dir, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return "busy", nil
	} else if err != nil {
		return "", err
	}
	info, err := dir.Stat()
	if err != nil || info.Mode() != os.ModeDir|0o700 {
		return "", errDockerIdentity
	}
	owner := info.Sys().(*syscall.Stat_t)
	read := func(name string) ([]byte, error) {
		fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, errDockerIdentity
		}
		f := os.NewFile(uintptr(fd), name) //nolint:gosec // successful openat returns a nonnegative descriptor
		defer func() { _ = f.Close() }()
		fi, err := f.Stat()
		if err != nil || fi.Mode() != 0o600 {
			return nil, errDockerIdentity
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Nlink != 1 || st.Uid != owner.Uid || st.Gid != owner.Gid || st.Dev != owner.Dev {
			return nil, errDockerIdentity
		}
		data, err := io.ReadAll(io.LimitReader(f, maxDockerIdentityBytes+1))
		if err != nil || len(data) > maxDockerIdentityBytes || (len(data) == 0 && name != ".needs-token") {
			return nil, errDockerIdentity
		}
		return data, nil
	}
	marker, err := read(".needs-token")
	if err != nil {
		return "", err
	}
	cert, err := read("instance.pem")
	if err != nil {
		return "", err
	}
	if marker == nil && cert != nil {
		key, err := read("instance-key.pem")
		if err != nil {
			return "", err
		}
		ca, err := read("ca.pem")
		if err != nil {
			return "", err
		}
		if dockerCertificateValid(cert, key, ca, instance, pin) {
			return "valid", nil
		}
	}
	for _, name := range []string{dockerToken, dockerToken + ".claimed", dockerToken + ".pending"} {
		pending, err := read(name)
		if err != nil {
			return "", err
		}
		if pending == nil {
			continue
		}
		if token == nil {
			return "pending", nil
		}
		if !bytes.Equal(pending, token) {
			return "conflict", nil
		}
		return "reserved", nil
	}
	if token == nil {
		if marker != nil {
			return "missing", nil
		}
		return "ready", nil
	}
	tmp := ".bootstrap-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", err
	}
	_, writeErr := f.Write(token)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return "", err
	}
	if err := root.Link(tmp, dockerToken); err != nil {
		return "", err
	}
	return "written", nil
}

func dockerCertificateValid(cert, key, ca []byte, instance, pin string) bool {
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil || pair.Leaf == nil {
		return false
	}
	block, _ := pem.Decode(ca)
	if block == nil {
		return false
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil || pair.Leaf.CheckSignatureFrom(root) != nil {
		return false
	}
	hash := sha256.Sum256(root.Raw)
	if pin != "" && !strings.EqualFold(hex.EncodeToString(hash[:]), strings.ReplaceAll(pin, ":", "")) {
		return false
	}
	now := time.Now()
	id, err := pki.InstanceIDFromCertificate(pair.Leaf)
	return err == nil && id == instance && !now.Before(pair.Leaf.NotBefore) && now.Before(pair.Leaf.NotAfter)
}
