package docker

import (
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/client"
)

//go:embed identity_compat.py
var identityCompat string

var (
	errIdentityUnavailable = errors.New("upgrade the Docker runtime image: no supported identity helper")
	errIdentityTransport   = errors.New("incomplete Docker identity transfer")
	errIdentityRefused     = errors.New("cannot verify Docker runtime identity, check private tmpfs and upgrade the runtime image")
	errIdentityChanged     = errors.New("target Docker container stopped or changed during identity delivery")
)

type identityRun struct {
	id, image, started string
}

func (p *Provider) identityRun(ctx context.Context, spec Spec, id string) (identityRun, error) {
	res, err := p.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return identityRun{}, errIdentityTransport
	}
	c := res.Container
	if id == "" || c.ID != id || c.Name != "/"+containerName(spec.InstanceID) || c.Config == nil || spec.TenantID == "" || !p.managed(c.Config.Labels, spec) {
		return identityRun{}, errIdentityChanged
	}
	if c.Image == "" || c.Config.Image == "" || (spec.Image != "" && c.Config.Image != spec.Image) {
		return identityRun{}, errIdentityChanged
	}
	if c.State == nil || !c.State.Running || c.State.Paused || c.State.Restarting || c.State.StartedAt == "" {
		return identityRun{}, errIdentityChanged
	}
	if c.HostConfig == nil || c.HostConfig.Tmpfs["/var/lib/opengent-runtime"] == "" {
		return identityRun{}, errIdentityRefused
	}
	for _, m := range c.Mounts {
		if m.Destination == runtimeIdentityDir || strings.HasPrefix(m.Destination, runtimeIdentityDir+"/") || strings.HasPrefix(runtimeIdentityHelper, m.Destination+"/") || m.Destination == runtimeIdentityHelper {
			return identityRun{}, errIdentityRefused
		}
	}

	if !identityEnvironmentMatches(c.Config.Env, spec.InstanceID) {
		return identityRun{}, errIdentityRefused
	}
	return identityRun{id, c.Image, c.State.StartedAt}, nil
}

func identityEnvironmentMatches(env []string, instanceID string) bool {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "OPENGENT_INSTANCE_ID":
			if v != instanceID {
				return false
			}
		case "OPENGENT_IDENTITY_DIR":
			if v != runtimeIdentityDir {
				return false
			}
		case "OPENGENT_RUNTIME_UID", "OPENGENT_RUNTIME_GID":
			if v != "10002" {
				return false
			}
		case envTunnelToken:
			if v != "" {
				return false
			}
		case envTunnelTokenDelivery:
			if v != tunnelTokenDeliveryFile {
				return false
			}
		}
	}
	return true
}

func (p *Provider) checkRun(ctx context.Context, spec Spec, run identityRun) error {
	now, err := p.identityRun(ctx, spec, run.id)
	if err != nil {
		return err
	}
	if run != now {
		return errIdentityChanged
	}
	return nil
}

func readIdentityOutput(r io.Reader) (string, error) {
	var output strings.Builder
	var header [8]byte
	for total := 0; total < 4096; {
		_, err := io.ReadFull(r, header[:])
		if err == io.EOF {
			return output.String(), nil
		}
		if err != nil || (header[0] != 1 && header[0] != 2) {
			return "", errIdentityTransport
		}
		n := binary.BigEndian.Uint32(header[4:])
		if n > 4096 {
			return "", errIdentityTransport
		}
		total += 8 + int(n)
		dest := io.Discard
		if header[0] == 1 {
			dest = &output
		}
		if _, err := io.CopyN(dest, r, int64(n)); err != nil {
			return "", errIdentityTransport
		}
	}
	return "", errIdentityTransport
}

func (p *Provider) execIdentity(ctx context.Context, spec Spec, run identityRun, compat bool, token string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	action := "status"
	if token != "" {
		action = "write"
	}
	cmd := []string{runtimeIdentityHelper, action}
	if compat {
		cmd = []string{"/usr/bin/python3", "-ISc", identityCompat, action}
	}
	created, err := p.cli.ExecCreate(ctx, run.id, client.ExecCreateOptions{
		User: "10002:10002", WorkingDir: "/", Cmd: cmd,
		AttachStdin: token != "", AttachStdout: true, AttachStderr: true,
	})
	if err != nil || created.ID == "" {
		return "", errIdentityTransport
	}
	stream, err := p.cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return "", errIdentityTransport
	}
	defer stream.Close()
	stop := context.AfterFunc(ctx, func() { _ = stream.Conn.Close() })
	defer stop()
	if token != "" {
		if err := p.checkRun(ctx, spec, run); err != nil {
			return "", err
		}
		size := uint32(len(token)) //nolint:gosec // bounded to 64 KiB by caller
		if err := binary.Write(stream.Conn, binary.BigEndian, size); err != nil {
			return "", errIdentityTransport
		}
		if _, err := io.WriteString(stream.Conn, token); err != nil {
			return "", errIdentityTransport
		}
		if err := stream.CloseWrite(); err != nil {
			return "", errIdentityTransport
		}
	}
	out, streamErr := readIdentityOutput(stream.Reader)
	for {
		result, err := p.cli.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
		if err != nil {
			return "", errIdentityTransport
		}
		if result.ID != created.ID || result.ContainerID != run.id {
			return "", errIdentityChanged
		}
		if !result.Running {
			if result.ExitCode == 126 || result.ExitCode == 127 {
				return "", errIdentityUnavailable
			}
			if result.ExitCode != 0 {
				return "", errIdentityRefused
			}
			break
		}
		select {
		case <-ctx.Done():
			return "", errIdentityTransport
		case <-time.After(10 * time.Millisecond):
		}
	}
	if streamErr != nil {
		return "", streamErr
	}
	if err := p.checkRun(ctx, spec, run); err != nil {
		return "", err
	}
	switch out {
	case "busy\n":
		return "", errIdentityTransport
	case "valid\n":
		return "valid", nil
	case "ready\n", "unready\n", "missing\n", "pending\n":
		if token == "" {
			return strings.TrimSuffix(out, "\n"), nil
		}
	case "written\n", "reserved\n", "conflict\n":
		if token != "" {
			return strings.TrimSuffix(out, "\n"), nil
		}
	}
	return "", errIdentityTransport
}

func (p *Provider) probeIdentity(ctx context.Context, spec Spec, run identityRun) (string, bool, error) {
	state, err := p.execIdentity(ctx, spec, run, false, "")
	if !errors.Is(err, errIdentityUnavailable) {
		return state, false, err
	}
	state, err = p.execIdentity(ctx, spec, run, true, "")
	return state, true, err
}

func (p *Provider) deliverBootstrapTokenIfNeeded(ctx context.Context, spec Spec, id, token string) error {
	if len(token) == 0 || len(token) > 64<<10 || strings.ContainsAny(token, "\x00\r\n\t ") {
		return errors.New("invalid bootstrap token")
	}
	timeout, backoff, limit := p.identityWaitTimeout, p.identityWaitInitial, p.identityWaitMax
	if timeout <= 0 {
		timeout = defaultIdentityWaitTimeout
	}
	if backoff <= 0 {
		backoff = defaultIdentityWaitInitial
	}
	if limit <= 0 {
		limit = defaultIdentityWaitMax
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	run, err := p.identityRun(ctx, spec, id)
	if err != nil {
		return err
	}
	for {
		state, compat, err := p.probeIdentity(ctx, spec, run)
		if err == nil && state == "valid" {
			return nil
		}
		if err == nil && state != "unready" {
			if err := p.verifyData(ctx, spec, id); err != nil {
				return err
			}
			state, err = p.execIdentity(ctx, spec, run, compat, token)
			if err == nil && state != "conflict" {
				return nil
			}
		}
		if err != nil && !errors.Is(err, errIdentityTransport) {
			return err
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return errors.New("timed out waiting for Docker identity delivery or pending enrollment")
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, limit)
	}
}

func (p *Provider) resolveRunningIdentityDetail(ctx context.Context, id, instance, tenant, detail string) string {
	if id == "" || tenant == "" {
		return detail
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	spec := Spec{InstanceID: instance, TenantID: tenant}
	run, err := p.identityRun(ctx, spec, id)
	if err != nil {
		return detail
	}
	state, _, err := p.probeIdentity(ctx, spec, run)
	if err == nil && state == "missing" {
		return DetailIdentityMissing
	}
	return detail
}
