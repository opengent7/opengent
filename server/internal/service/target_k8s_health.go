package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (s *TargetService) SetNotifier(n *notify.Notifier, logger *slog.Logger) {
	s.notifier, s.logger = n, logger
}

func (s *TargetService) SetCustomImagesEnabled(enabled bool) { s.customImages = enabled }

// 多副本并发校验仅在健康状态发生翻转的那一次写审计并通知；校验期间若凭据被并发更换则放弃覆写并沿用库中状态。
func (s *TargetService) RecheckK8sCredential(ctx context.Context, row sqlc.ListK8sAPITargetsRow, p *k8s.Parsed) (bool, error) {
	res := s.checkK8s(ctx, p)
	check, err := json.Marshal(res)
	if err != nil {
		return row.Healthy, err
	}
	healthy := res.OK()
	var mails []pendingMail
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		was, err := q.RecordTargetK8sCredentialCheck(ctx, sqlc.RecordTargetK8sCredentialCheckParams{
			CheckResult: check, CheckedAt: ts(res.CheckedAt), Healthy: healthy, TenantID: row.TenantID, TargetID: row.ID,
			CredentialEnc: row.CredentialEnc,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			healthy = row.Healthy
			return nil
		}
		if err != nil {
			return err
		}
		if was.WasHealthy != healthy {
			reason := k8sCheckReason(res)
			if err := s.audit.Record(ctx, q, audit.Entry{
				TenantID: row.TenantID, ActorType: audit.ActorSystem, ActorID: "k8s-api", Action: "k8sCredentialHealthChanged",
				ResourceType: "target", ResourceID: row.ID, Params: map[string]any{"healthy": healthy, "reason": reason},
			}); err != nil {
				return err
			}
			key := "k8s_credential_failed"
			if healthy {
				key = "k8s_credential_recovered"
			}
			m, err := s.notifyK8sCredential(ctx, q, row, key, reason)
			if err != nil {
				return err
			}
			mails = append(mails, m...)
		}
		m, err := s.recordK8sWarnings(ctx, q, row, was.WasCheckResult, res)
		mails = append(mails, m...)
		return err
	})
	if err != nil {
		return row.Healthy, fmt.Errorf("record kubernetes credential check of %s: %w", row.ID, err)
	}
	s.sendPendingMails(ctx, mails)
	return healthy, nil
}

func (s *TargetService) sendPendingMails(ctx context.Context, mails []pendingMail) {
	if s.notifier == nil {
		return
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
			s.log().DebugContext(ctx, "kubernetes credential mail not sent", "template", m.key, "error", err)
		}
	}
}

func k8sCheckReason(res k8s.CheckResult) string {
	switch {
	case res.OK():
		return ""
	case res.Error != "":
		return truncate(res.Error, 300)
	case len(res.Missing) > 0:
		return truncate(strings.Join(res.Missing, ", "), 300)
	}
	return "unreachable"
}

func (s *TargetService) recordK8sWarnings(ctx context.Context, q *sqlc.Queries, row sqlc.ListK8sAPITargetsRow, prev []byte, res k8s.CheckResult,
) ([]pendingMail, error) {
	var before k8s.CheckResult
	if len(prev) > 0 {
		if err := json.Unmarshal(prev, &before); err != nil {
			return nil, fmt.Errorf("decode previous check result of %s: %w", row.ID, err)
		}
	}
	oldCodes, newCodes := before.WarningCodes(), res.WarningCodes()
	if !slices.Equal(oldCodes, newCodes) {
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: row.TenantID, ActorType: audit.ActorSystem, ActorID: "k8s-api", Action: "k8sCredentialWarningsChanged",
			ResourceType: "target", ResourceID: row.ID, Params: map[string]any{"warnings": newCodes, "previous": oldCodes},
		}); err != nil {
			return nil, err
		}
	}
	var mails []pendingMail
	for _, w := range newK8sWarnings(before, res) {
		if w.Code != k8s.WarningCustomImagePullSecret || !s.customImages {
			continue
		}
		m, err := s.notifyK8sCredential(ctx, q, row, "k8s_custom_image_permission_missing", truncate(w.Message, 300))
		if err != nil {
			return nil, err
		}
		mails = append(mails, m...)
	}
	return mails, nil
}

func (s *TargetService) notifyK8sCredential(ctx context.Context, q *sqlc.Queries, row sqlc.ListK8sAPITargetsRow, key, reason string) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	admins, err := q.ListActiveTenantAdmins(ctx, row.TenantID)
	if err != nil {
		return nil, err
	}
	data := map[string]any{"Target": row.Name, "Reason": reason, "URL": s.notifier.Link("/admin/")}
	ref, err := json.Marshal(map[string]string{"target_id": row.ID})
	if err != nil {
		return nil, err
	}
	var mails []pendingMail
	for _, a := range admins {
		locale := i18n.Resolve(a.Locale)
		title, body, err := s.notifier.Render(key, locale, data)
		if err != nil {
			return nil, err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: a.ID, TenantID: text(row.TenantID), Type: strings.ReplaceAll(key, "_", "."),
			Title: title, Body: body, Data: ref, CreatedAt: ts(s.clock.Now()),
		}); err != nil {
			return nil, err
		}
		mails = append(mails, pendingMail{to: a.Email, locale: locale, key: key, data: data})
	}
	return mails, nil
}

func newK8sWarnings(before, res k8s.CheckResult) []k8s.CheckWarning {
	if !res.OK() {
		return nil
	}
	var notified []string
	if before.OK() {
		notified = before.WarningCodes()
	}
	var out []k8s.CheckWarning
	for _, w := range res.Warnings {
		if !slices.Contains(notified, w.Code) {
			out = append(out, w)
		}
	}
	return out
}
