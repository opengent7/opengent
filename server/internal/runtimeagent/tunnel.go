package runtimeagent

import (
	"context"
	"fmt"
	"log/slog"
	"net"

	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const TunnelKickFile = "tunnel.kick"

type TunnelConfig struct {
	InstanceID            string
	HubAddr               string
	ServerName            string
	Identity              *Identity
	Version               string
	Targets               map[uint32]string
	Egress                *EgressEntryConfig
	Reconnect             <-chan struct{}
	Logger                *slog.Logger
	IsPlacementCert       bool
	IsCertV1              bool
	BindingClaim          string
	PrePlacementV1Allowed bool
}

func (cfg TunnelConfig) ValidateMigrationDial(open *tunnelv1.OpenStream) error {
	if open == nil || open.GetMigrationId() == "" {
		return nil
	}
	if open.GetInstanceId() != cfg.InstanceID ||
		open.GetPort() != tunnel.MigrationManagementPort ||
		open.GetMigrationLeaseRole() != tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED ||
		open.GetLeaseId() != "" ||
		open.GetPlacementId() == "" {
		return fmt.Errorf("invalid sandbox migration stream parameters")
	}
	if cfg.IsPlacementCert {
		if cfg.BindingClaim == "" || open.GetPlacementId() != cfg.BindingClaim {
			return fmt.Errorf("placement certificate claim mismatch")
		}
		return nil
	}
	if cfg.IsCertV1 {
		if cfg.BindingClaim == "" || cfg.BindingClaim != "plm:"+open.GetPlacementId() {
			return fmt.Errorf("v1 sandbox certificate binding claim mismatch")
		}
		return nil
	}
	if cfg.PrePlacementV1Allowed {
		return nil
	}
	return fmt.Errorf("pre-placement-v1 certificate not authorized by HelloAck")
}

func RunInstanceTunnel(ctx context.Context, cfg TunnelConfig) error {
	self := &tunnelv1.InstanceStatus{InstanceId: cfg.InstanceID, State: "running"}
	agent := tunnel.NewAgent(tunnel.AgentConfig{
		Address: cfg.HubAddr, ServerName: cfg.ServerName, CA: cfg.Identity.CA, Certs: cfg.Identity,
		Node: func() *tunnelv1.NodeInfo {
			return &tunnelv1.NodeInfo{Hostname: cfg.InstanceID, AgentVersion: cfg.Version, Os: "linux", FormFactor: "instance"}
		},
		Reconcile: func(context.Context) *tunnelv1.ReconcileReport {
			return &tunnelv1.ReconcileReport{Instances: []*tunnelv1.InstanceStatus{self}}
		},
		Handler: ignoreControl{cfg.Logger},
		Dial: func(ctx context.Context, instanceID string, port uint32) (net.Conn, error) {
			addr, ok := cfg.Targets[port]
			if instanceID != cfg.InstanceID || !ok {
				return nil, fmt.Errorf("stream to %s:%d is not allowed", instanceID, port)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		Logger:          cfg.Logger,
		DetectClockJump: true,
	})
	if cfg.Reconnect != nil {
		go func() {
			for {
				select {
				case <-cfg.Reconnect:
					agent.Reconnect()
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	if cfg.Egress != nil {
		ec := *cfg.Egress
		ec.Open, ec.Logger = agent.OpenEgress, cfg.Logger.With("component", "egress-entry")
		go func() {
			if err := RunEgressEntry(ctx, ec); err != nil {
				ec.Logger.ErrorContext(ctx, "egress entry unavailable", "error", err)
			}
		}()
	}
	return agent.Run(ctx)
}

type ignoreControl struct{ logger *slog.Logger }

func (h ignoreControl) HandleControl(ctx context.Context, msg *tunnelv1.ControlMessage) {
	h.logger.DebugContext(ctx, "ignoring control message on the instance tunnel", "type", fmt.Sprintf("%T", msg.GetPayload()))
}
