package docker

import (
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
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

type identityValidEntry struct {
	instanceID string
	tenantID   string
	image      string
	startedAt  string
	verifiedAt time.Time
}

func identityInstKey(instanceID string) string {
	return "\x00inst:" + instanceID
}

func parseDockerUpDuration(status string) (time.Duration, bool) {
	rest, ok := strings.CutPrefix(status, "Up ")
	if !ok || rest == "" {
		return 0, false
	}
	if base, hasHealthy := strings.CutSuffix(rest, " (healthy)"); hasHealthy {
		rest = base
	}
	if strings.ContainsAny(rest, "()") {
		return 0, false
	}
	switch rest {
	case "Less than a second", "About a minute":
		return 0, false
	case "About an hour":
		return 30 * time.Minute, true
	}
	numStr, unit, ok := strings.Cut(rest, " ")
	if !ok || numStr == "" || unit == "" || strings.Contains(unit, " ") {
		return 0, false
	}
	if numStr[0] < '1' || numStr[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(numStr); i++ {
		if numStr[i] < '0' || numStr[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	const hourRoundingSlack = 30 * time.Minute
	switch unit {
	case "second":
		if n != 1 {
			return 0, false
		}
		return time.Second, true
	case "seconds":
		if n < 2 || n > 59 {
			return 0, false
		}
		return time.Duration(n) * time.Second, true
	case "minutes":
		if n < 2 || n > 59 {
			return 0, false
		}
		return time.Duration(n) * time.Minute, true
	case "hours":
		if n < 2 || n > 47 {
			return 0, false
		}
		return time.Duration(n)*time.Hour - hourRoundingSlack, true
	case "days":
		if n < 2 || n > 13 {
			return 0, false
		}
		return time.Duration(n)*24*time.Hour - hourRoundingSlack, true
	case "weeks":
		if n < 2 || n > 8 {
			return 0, false
		}
		return time.Duration(n)*7*24*time.Hour - hourRoundingSlack, true
	case "months":
		if n < 2 || n > 24 {
			return 0, false
		}
		return time.Duration(n)*30*24*time.Hour - hourRoundingSlack, true
	case "years":
		if n < 2 || n > 292 {
			return 0, false
		}
		return time.Duration(n)*365*24*time.Hour - hourRoundingSlack, true
	default:
		return 0, false
	}
}

func (p *Provider) identityTTLFor(cid string) time.Duration {
	if p.identityValidTTL > 0 {
		return jitteredTTL(p.identityValidTTL, p.identityValidTTLJitter, cid)
	}
	return jitteredTTL(defaultIdentityValidTTL, defaultIdentityValidTTLJitter, cid)
}

func (p *Provider) currentIdentityEpoch() uint64 {
	p.identityValidMu.Lock()
	defer p.identityValidMu.Unlock()
	return p.identityEpoch
}

func (p *Provider) invalidateIdentity(cid, instanceID string) {
	if cid == "" && instanceID == "" {
		return
	}
	p.identityValidMu.Lock()
	p.invalidateIdentityLocked(cid, instanceID)
	p.identityValidMu.Unlock()
}

func (p *Provider) invalidateIdentityLocked(cid, instanceID string) {
	if cid == "" && instanceID == "" {
		return
	}
	p.identityEpoch++
	gen := p.identityEpoch
	if cid != "" {
		delete(p.identityValidCache, cid)
	}
	if instanceID != "" {
		for id, entry := range p.identityValidCache {
			if entry.instanceID == instanceID {
				delete(p.identityValidCache, id)
			}
		}
	}
	if p.identityInvalidated == nil {
		p.identityInvalidated = make(map[string]uint64)
	}
	incoming := 0
	var instKey string
	if cid != "" {
		if _, exists := p.identityInvalidated[cid]; !exists {
			incoming++
		}
	}
	if instanceID != "" {
		instKey = identityInstKey(instanceID)
		if _, exists := p.identityInvalidated[instKey]; !exists {
			incoming++
		}
	}
	if len(p.identityInvalidated)+incoming > maxIdentityValidCacheEntries {
		clear(p.identityInvalidated)
		p.identityFloorGen = gen
	}
	if cid != "" {
		p.identityInvalidated[cid] = gen
	}
	if instKey != "" {
		p.identityInvalidated[instKey] = gen
	}
}

func (p *Provider) recordIdentityNonValid(cid string) {
	if cid == "" {
		return
	}
	p.invalidateIdentity(cid, "")
}

func (p *Provider) isIdentityGenSupersededLocked(probeGen uint64, cid, instanceID string) bool {
	if probeGen < p.identityFloorGen {
		return true
	}
	if gen, ok := p.identityInvalidated[cid]; ok && probeGen < gen {
		return true
	}
	if instanceID != "" {
		if gen, ok := p.identityInvalidated[identityInstKey(instanceID)]; ok && probeGen < gen {
			return true
		}
	}
	return false
}

func (p *Provider) putIdentityValid(run identityRun, spec Spec, verifiedAt time.Time, probeGen uint64) {
	if run.id == "" || run.started == "" || spec.InstanceID == "" || spec.TenantID == "" {
		return
	}
	p.identityValidMu.Lock()
	defer p.identityValidMu.Unlock()
	if p.isIdentityGenSupersededLocked(probeGen, run.id, spec.InstanceID) {
		return
	}
	if p.identityValidCache == nil {
		p.identityValidCache = make(map[string]identityValidEntry)
	}
	if prev, exists := p.identityValidCache[run.id]; exists && prev.verifiedAt.After(verifiedAt) {
		return
	}
	if _, exists := p.identityValidCache[run.id]; !exists && len(p.identityValidCache) >= maxIdentityValidCacheEntries {
		now := p.clockNow()
		for cid, entry := range p.identityValidCache {
			if now.Before(entry.verifiedAt) || now.Sub(entry.verifiedAt) >= p.identityTTLFor(cid) {
				delete(p.identityValidCache, cid)
			}
		}
		if len(p.identityValidCache) >= maxIdentityValidCacheEntries {
			var oldestCID string
			var oldestTime time.Time
			for cid, entry := range p.identityValidCache {
				if oldestCID == "" || entry.verifiedAt.Before(oldestTime) {
					oldestCID = cid
					oldestTime = entry.verifiedAt
				}
			}
			if oldestCID != "" {
				delete(p.identityValidCache, oldestCID)
			}
		}
	}
	p.identityValidCache[run.id] = identityValidEntry{
		instanceID: spec.InstanceID,
		tenantID:   spec.TenantID,
		image:      run.image,
		startedAt:  run.started,
		verifiedAt: verifiedAt,
	}
}

func (p *Provider) isIdentityValidCachedForInspect(run identityRun, spec Spec, now time.Time, probeGen uint64) (bool, uint64) {
	p.identityValidMu.Lock()
	defer p.identityValidMu.Unlock()
	entry, ok := p.identityValidCache[run.id]
	if !ok {
		return false, probeGen
	}
	if entry.instanceID != spec.InstanceID || entry.tenantID != spec.TenantID || entry.image != run.image || entry.startedAt != run.started || now.Before(entry.verifiedAt) {
		superseded := p.isIdentityGenSupersededLocked(probeGen, run.id, spec.InstanceID)
		p.invalidateIdentityLocked(run.id, "")
		if !superseded {
			probeGen = p.identityEpoch
		}
		return false, probeGen
	}
	if now.Sub(entry.verifiedAt) >= p.identityTTLFor(run.id) {
		delete(p.identityValidCache, run.id)
		return false, probeGen
	}
	return true, probeGen
}

func (p *Provider) isIdentityValidCachedForListLocked(cid, instanceID, tenantID, imageID, status string, now time.Time) bool {
	entry, ok := p.identityValidCache[cid]
	if !ok {
		return false
	}
	if entry.instanceID != instanceID || entry.tenantID != tenantID {
		p.invalidateIdentityLocked(cid, "")
		return false
	}
	if imageID != "" && entry.image != "" && entry.image != imageID {
		p.invalidateIdentityLocked(cid, "")
		return false
	}
	if now.Before(entry.verifiedAt) {
		p.invalidateIdentityLocked(cid, "")
		return false
	}
	elapsed := now.Sub(entry.verifiedAt)
	if elapsed >= p.identityTTLFor(cid) {
		delete(p.identityValidCache, cid)
		return false
	}
	uptimeMin, ok := parseDockerUpDuration(status)
	if !ok || uptimeMin <= elapsed+identityUptimeSafetyMargin {
		p.invalidateIdentityLocked(cid, "")
		return false
	}
	return true
}

func (p *Provider) identityRunFromInspect(c container.InspectResponse, spec Spec, id string) (identityRun, error) {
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

func (p *Provider) identityRun(ctx context.Context, spec Spec, id string) (identityRun, error) {
	res, err := p.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return identityRun{}, errIdentityTransport
	}
	return p.identityRunFromInspect(res.Container, spec, id)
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

func (p *Provider) execIdentity(ctx context.Context, spec Spec, run identityRun, compat bool, token string, skipCheckRunOnValid bool) (string, error) {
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
	if !skipCheckRunOnValid || token != "" || out != "valid\n" {
		if err := p.checkRun(ctx, spec, run); err != nil {
			return "", err
		}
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
	state, err := p.execIdentity(ctx, spec, run, false, "", false)
	if !errors.Is(err, errIdentityUnavailable) {
		return state, false, err
	}
	state, err = p.execIdentity(ctx, spec, run, true, "", false)
	return state, true, err
}

func (p *Provider) probeIdentityReadOnly(ctx context.Context, spec Spec, run identityRun) (string, bool, error) {
	state, err := p.execIdentity(ctx, spec, run, false, "", true)
	if !errors.Is(err, errIdentityUnavailable) {
		return state, false, err
	}
	state, err = p.execIdentity(ctx, spec, run, true, "", true)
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
			state, err = p.execIdentity(ctx, spec, run, compat, token, false)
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
	verifiedAt := p.clockNow()
	probeGen := p.currentIdentityEpoch()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	spec := Spec{InstanceID: instance, TenantID: tenant}
	run, err := p.identityRun(ctx, spec, id)
	if err != nil {
		p.recordIdentityNonValid(id)
		return detail
	}
	state, _, err := p.probeIdentityReadOnly(ctx, spec, run)
	if err == nil && state == "valid" {
		p.putIdentityValid(run, spec, verifiedAt, probeGen)
		return detail
	}
	p.recordIdentityNonValid(id)
	if err == nil && state == "missing" {
		return DetailIdentityMissing
	}
	return detail
}

func (p *Provider) resolveRunningIdentityDetailFromInspect(ctx context.Context, c container.InspectResponse, instance, tenant, detail string, verifiedAt time.Time, probeGen uint64) string {
	if c.ID == "" || tenant == "" {
		return detail
	}
	spec := Spec{InstanceID: instance, TenantID: tenant}
	run, err := p.identityRunFromInspect(c, spec, c.ID)
	if err != nil {
		p.recordIdentityNonValid(c.ID)
		return detail
	}
	var cached bool
	cached, probeGen = p.isIdentityValidCachedForInspect(run, spec, verifiedAt, probeGen)
	if cached {
		return detail
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state, _, err := p.probeIdentityReadOnly(ctx, spec, run)
	if err == nil && state == "valid" {
		p.putIdentityValid(run, spec, verifiedAt, probeGen)
		return detail
	}
	p.recordIdentityNonValid(c.ID)
	if err == nil && state == "missing" {
		return DetailIdentityMissing
	}
	return detail
}
