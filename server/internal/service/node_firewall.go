package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// The heartbeat update holds the node row lock until health and notifications commit together.
func (s *NodeService) recordNodeFirewall(
	ctx context.Context, q *sqlc.Queries, node sqlc.TargetNode, status *tunnelv1.HostFirewallStatus,
) error {
	if len(status.GetIncidentId()) > 64 || (!status.GetHealthy() && status.GetIncidentId() == "") || status.GetTransitionSequence() < 0 {
		return errors.New("invalid host firewall status")
	}
	incident := status.GetIncidentId()
	if status.GetHealthy() && incident == "" {
		// A fresh Node process starts its sequence at one and has no previous
		// incident in memory. Keep the database incident as the recovery event ID.
		incident = node.FirewallIncidentID
	}
	reportedStatus := "unhealthy"
	if status.GetHealthy() {
		reportedStatus = "healthy"
	}
	if status.GetTransitionSequence() == node.FirewallSequence && status.GetHealthy() == node.FirewallHealthy &&
		reportedStatus == node.FirewallStatus &&
		incident == node.FirewallIncidentID {
		return nil
	}
	// Sequenced reports cannot change meaning without advancing their sequence.
	// The only exception is restoring an explicit snapshot after a heartbeat
	// without HostFirewall temporarily moved the node to unknown.
	if status.GetTransitionSequence() == node.FirewallSequence && status.GetTransitionSequence() > 0 &&
		node.FirewallStatus != "unknown" {
		return nil
	}
	failedSeen, recoveredSeen := false, false
	var err error
	if incident != "" {
		failedSeen, err = nodeFirewallEventSeen(ctx, q, node, "nodeFirewallFailed", incident)
		if err != nil {
			return err
		}
		recoveredSeen, err = nodeFirewallEventSeen(ctx, q, node, "nodeFirewallRecovered", incident)
		if err != nil {
			return err
		}
	}

	sequence := status.GetTransitionSequence()
	newer := sequence > node.FirewallSequence
	currentSnapshot := sequence == node.FirewallSequence && (sequence == 0 || node.FirewallStatus == "unknown")
	closedFailureReplay := !status.GetHealthy() && failedSeen && recoveredSeen
	applyState := (newer || currentSnapshot) && !closedFailureReplay
	if applyState {
		if err := q.UpdateNodeFirewallHealth(ctx, sqlc.UpdateNodeFirewallHealthParams{
			TenantID: node.TenantID, ID: node.ID, FirewallHealthy: status.GetHealthy(),
			FirewallStatus: reportedStatus, FirewallIncidentID: incident, FirewallSequence: sequence,
		}); err != nil {
			return err
		}
	} else if newer {
		// Establish the connection's sequence baseline even when its current
		// episode was already closed, without replaying that historical state.
		if err := q.UpdateNodeFirewallHealth(ctx, sqlc.UpdateNodeFirewallHealthParams{
			TenantID: node.TenantID, ID: node.ID, FirewallHealthy: node.FirewallHealthy,
			FirewallStatus:     node.FirewallStatus,
			FirewallIncidentID: node.FirewallIncidentID, FirewallSequence: sequence,
		}); err != nil {
			return err
		}
	}

	if !status.GetHealthy() && !failedSeen {
		return s.recordNodeFirewallEvent(ctx, q, node, incident, false, true)
	}
	if status.GetHealthy() && failedSeen && !recoveredSeen {
		// A late recovery closes its historical episode for durable deduplication,
		// but only a transition accepted as the current recovery may tell admins
		// that the node is healthy now.
		return s.recordNodeFirewallEvent(ctx, q, node, incident, true, applyState && !node.FirewallHealthy)
	}
	return nil
}

func nodeFirewallEventSeen(ctx context.Context, q *sqlc.Queries, node sqlc.TargetNode, action, incident string) (bool, error) {
	return q.HasNodeFirewallAuditEvent(ctx, sqlc.HasNodeFirewallAuditEventParams{
		TenantID: node.TenantID, NodeID: node.ID, Action: action, IncidentID: incident,
	})
}

func (s *NodeService) recordNodeFirewallEvent(
	ctx context.Context, q *sqlc.Queries, node sqlc.TargetNode, incident string, recovered, notifyAdmins bool,
) error {
	key, action := "node_firewall_failed", "nodeFirewallFailed"
	if recovered {
		key, action = "node_firewall_recovered", "nodeFirewallRecovered"
	}
	if notifyAdmins {
		tenant, err := q.GetTenant(ctx, node.TenantID)
		if err != nil {
			return err
		}
		admins, err := q.ListActiveTenantAdmins(ctx, node.TenantID)
		if err != nil {
			return err
		}
		if node.TenantID == ids.PoolTenant {
			// 平台资源池的节点由超级管理员维护（M6 R）。
			supers, err := q.ListSuperAdmins(ctx)
			if err != nil {
				return err
			}
			for _, u := range supers {
				admins = append(admins, sqlc.ListActiveTenantAdminsRow{ID: u.ID, Email: u.Email, Locale: u.Locale.String})
			}
		}
		data := map[string]any{"Node": node.Hostname}
		ref, err := json.Marshal(map[string]string{"node_id": node.ID, "target_id": node.TargetID, "incident_id": incident})
		if err != nil {
			return err
		}
		for _, admin := range admins {
			title, ok := s.tr.T("notification."+key+".title", data, admin.Locale, tenant.DefaultLocale)
			if !ok {
				return fmt.Errorf("render %s title", key)
			}
			body, ok := s.tr.T("notification."+key+".body", data, admin.Locale, tenant.DefaultLocale)
			if !ok {
				return fmt.Errorf("render %s body", key)
			}
			if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
				ID: ids.New(ids.Notification), UserID: admin.ID, TenantID: text(node.TenantID),
				Type: "node.firewall", Title: title, Body: body, Data: ref, CreatedAt: ts(s.clock.Now()),
			}); err != nil {
				return err
			}
		}
	}
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID: node.TenantID, ActorType: audit.ActorSystem, ActorID: "node-agent",
		Action: action, ResourceType: "node", ResourceID: node.ID,
		Params: map[string]any{"incident_id": incident, "target_id": node.TargetID},
	})
}
