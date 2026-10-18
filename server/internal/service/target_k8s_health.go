package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// SetNotifier 启用凭据失效 / 恢复的站内信与邮件（应用组装时注入）。
func (s *TargetService) SetNotifier(n *notify.Notifier, logger *slog.Logger) {
	s.notifier, s.logger = n, logger
}

// RecheckK8sCredential 定期重新校验模式 B 的凭据（M2 B3），返回凭据是否健康。健康状态翻转时写审计并通知租户管理员；
// 多个控制面副本同时校验时只有翻转的那一次通知。校验期间凭据被更换时沿用记录中的状态。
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
		if err != nil || was == healthy {
			return err
		}
		reason := k8sCheckReason(res)
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: row.TenantID, ActorType: audit.ActorSystem, ActorID: "k8s-api", Action: "k8sCredentialHealthChanged",
			ResourceType: "target", ResourceID: row.ID, Params: map[string]any{"healthy": healthy, "reason": reason},
		}); err != nil {
			return err
		}
		mails, err = s.notifyK8sCredential(ctx, q, row, healthy, reason)
		return err
	})
	if err != nil {
		return row.Healthy, fmt.Errorf("record kubernetes credential check of %s: %w", row.ID, err)
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil {
			s.logger.DebugContext(ctx, "kubernetes credential mail not sent", "template", m.key, "error", err)
		}
	}
	return healthy, nil
}

// k8sCheckReason 是给管理员看的失败原因（错误或缺少的权限，不含凭据）。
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

// notifyK8sCredential 为每位租户管理员写站内信（同一事务），返回提交后要发送的邮件。
func (s *TargetService) notifyK8sCredential(ctx context.Context, q *sqlc.Queries, row sqlc.ListK8sAPITargetsRow, healthy bool, reason string) ([]pendingMail, error) {
	if s.notifier == nil {
		return nil, nil
	}
	admins, err := q.ListActiveTenantAdmins(ctx, row.TenantID)
	if err != nil {
		return nil, err
	}
	key := "k8s_credential_failed"
	if healthy {
		key = "k8s_credential_recovered"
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
