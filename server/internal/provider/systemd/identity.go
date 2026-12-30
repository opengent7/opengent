package systemd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
)

func (p *Provider) SupportsInPlaceIdentityRepair() bool { return runtime.GOOS == "linux" }

type invocation struct {
	pid string
	id  string
}

const defaultIdentityVerifyTimeout = 2 * time.Second

func (p *Provider) verifyTimeout() time.Duration {
	if p.identityVerifyTimeout > 0 {
		return p.identityVerifyTimeout
	}
	return defaultIdentityVerifyTimeout
}

func parseInvocation(activeState, mainPID, invocationID string) (invocation, bool) {
	pid, err := strconv.ParseUint(mainPID, 10, 31)
	if activeState != "active" || err != nil || pid == 0 || invocationID == "" {
		return invocation{}, false
	}
	return invocation{pid: strconv.FormatUint(pid, 10), id: invocationID}, true
}

func (p *Provider) runningInvocation(ctx context.Context, instance string) (invocation, error) {
	out, err := p.o.Run(ctx, "systemctl", "show", "--property=ActiveState,MainPID,InvocationID", UnitName(instance))
	if err != nil {
		return invocation{}, errors.New("cannot inspect SSH unit for identity delivery")
	}
	props := map[string]string{}
	for line := range strings.Lines(string(out)) {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			props[k] = v
		}
	}
	inv, ok := parseInvocation(props["ActiveState"], props["MainPID"], props["InvocationID"])
	if !ok {
		return invocation{}, errors.New("identity delivery requires an active SSH unit with a verifiable invocation")
	}
	return inv, nil
}

func (p *Provider) deliverIdentity(ctx context.Context, instance string, r record, token, pin string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	run, err := p.runningInvocation(ctx, instance)
	if err != nil {
		return err
	}
	uid := p.identity(r).RuntimeUID
	for delay := 25 * time.Millisecond; ; delay = min(2*delay, 500*time.Millisecond) {
		dir, err := p.openIdentity(run.pid, p.instanceDir(instance), r, uid)
		if err == nil {
			defer func() { _ = dir.Close() }()
			check := func() error {
				cur, err := p.runningInvocation(ctx, instance)
				if err != nil || cur != run {
					return errors.New("SSH unit changed during identity delivery")
				}
				if r.Data != nil {
					return verifyData(p.instanceDir(instance), *r.Data)
				}
				return ctx.Err()
			}
			if err := check(); err != nil {
				return err
			}
			if err := publishToken(dir, instance, token, pin, check); err != nil {
				return err
			}
			return check()
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("cannot verify SSH runtime identity tmpfs: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for SSH identity directory failed; verify Runtime file delivery support: %w", ctx.Err())
		case <-time.After(delay):
		}
	}
}

func identityFile(dir *os.Root, name string, owner *syscall.Stat_t) ([]byte, error) {
	f, info, err := openPrivateFile(dir, name, os.O_RDONLY, 64<<10, int(owner.Uid))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("unsafe SSH runtime identity file")
	}
	defer func() { _ = f.Close() }()
	st := info.Sys().(*syscall.Stat_t)
	if st.Gid != owner.Gid || st.Dev != owner.Dev {
		return nil, errors.New("invalid SSH identity file ownership")
	}
	b, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || (len(b) == 0 && name != runtimeagent.NeedsTokenFile) || len(b) > 64<<10 {
		return nil, errors.New("invalid SSH identity file size")
	}
	return b, nil
}

func validCertificate(dir *os.Root, instance, pin string, owner *syscall.Stat_t) (bool, error) {
	cert, err := identityFile(dir, "instance.pem", owner)
	if err != nil || cert == nil {
		return false, err
	}
	key, err := identityFile(dir, "instance-key.pem", owner)
	if err != nil || key == nil {
		return false, err
	}
	ca, err := identityFile(dir, "ca.pem", owner)
	if err != nil {
		return false, err
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil || pair.Leaf == nil {
		return false, nil
	}
	block, _ := pem.Decode(ca)
	if block == nil || block.Type != "CERTIFICATE" {
		return false, nil
	}
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil || pair.Leaf.CheckSignatureFrom(root) != nil {
		return false, nil
	}
	sum := sha256.Sum256(root.Raw)
	if pin != "" && !strings.EqualFold(hex.EncodeToString(sum[:]), strings.ReplaceAll(pin, ":", "")) {
		return false, nil
	}
	now := time.Now()
	id, err := pki.InstanceIDFromCertificate(pair.Leaf)
	return err == nil && id == instance && !now.Before(pair.Leaf.NotBefore) && now.Before(pair.Leaf.NotAfter), nil
}

func reservedToken(dir *os.Root, owner *syscall.Stat_t) ([]byte, error) {
	for _, suffix := range []string{"", ".claimed", ".pending"} {
		b, err := identityFile(dir, runtimeagent.BootstrapTokenFile+suffix, owner)
		if err != nil || b != nil {
			return b, err
		}
	}
	return nil, nil
}

func (p *Provider) identityCandidateMissing(instance string, r record, run invocation) bool {
	if r.Data == nil {
		return false
	}
	dir, err := p.openIdentity(run.pid, p.instanceDir(instance), r, p.identity(r).RuntimeUID)
	if err != nil {
		return false
	}
	defer func() { _ = dir.Close() }()
	info, err := dir.Stat(".")
	if err != nil {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	needs, err := identityFile(dir, runtimeagent.NeedsTokenFile, owner)
	if err != nil || needs == nil {
		return false
	}
	if b, err := reservedToken(dir, owner); err != nil || b != nil {
		return false
	}
	if err := verifyData(p.instanceDir(instance), *r.Data); err != nil {
		return false
	}
	return true
}

func (p *Provider) identityMissing(ctx context.Context, instance string, r record) bool {
	ctx, cancel := context.WithTimeout(ctx, p.verifyTimeout())
	defer cancel()
	run, err := p.runningInvocation(ctx, instance)
	if err != nil {
		return false
	}
	if !p.identityCandidateMissing(instance, r, run) {
		return false
	}
	current, err := p.runningInvocation(ctx, instance)
	return err == nil && current == run
}

func publishToken(dir *os.Root, instance, token, pin string, check func() error) error {
	info, err := dir.Stat(".")
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	needs, err := identityFile(dir, runtimeagent.NeedsTokenFile, owner)
	if err != nil {
		return err
	}
	if needs == nil {
		if valid, err := validCertificate(dir, instance, pin, owner); err != nil || valid {
			return err
		}
	}
	const name = runtimeagent.BootstrapTokenFile
	b, err := reservedToken(dir, owner)
	if err != nil {
		return err
	}
	if b != nil {
		if bytes.Equal(b, []byte(token)) {
			return nil
		}
		return errors.New("conflicting SSH bootstrap token is awaiting runtime consumption")
	}
	tmp := ".bootstrap-" + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Remove(tmp) }()
	if err := f.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
		_ = f.Close()
		return err
	}
	_, writeErr := f.WriteString(token)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	if err := dir.Link(tmp, name); err != nil {
		return fmt.Errorf("publish SSH bootstrap token without replacement: %w", err)
	}
	return nil
}
