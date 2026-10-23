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

// SetNotifier 启用凭据失效 / 恢复的站内信与邮件（应用组装时注入）。
func (s *TargetService) SetNotifier(n *notify.Notifier, logger *slog.Logger) {
	s.notifier, s.logger = n, logger
}

// SetCustomImagesEnabled 设置平台是否开启了自定义镜像构建服务（image_build.enabled 且启用平台仓库）。关闭时凭据告警
// custom_image_pull_secret 不通知租户管理员（只影响自定义镜像，第 86 项），仍写审计并在凭据接口中返回。
func (s *TargetService) SetCustomImagesEnabled(enabled bool) { s.customImages = enabled }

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

// recordK8sWarnings 在告警（不影响健康的问题，例如隧道组件缺少 og-registry Secret 的权限）变化时写审计；凭据健康而出现
// 新的告警时通知租户管理员（每次出现一次，消除后再出现会再通知；custom_image_pull_secret 只在开启构建服务时通知）。凭据不健康时已有失效通知，不再叠加告警通知；恢复健康时
// 仍存在的告警视为新出现。prev 是写入前的校验结果。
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

// notifyK8sCredential 为每位租户管理员写站内信（同一事务），返回提交后要发送的邮件。key 是通知模板。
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

// newK8sWarnings 返回需要通知的告警：凭据健康时，上一次（健康的）校验没有的告警。凭据不健康时已有失效通知，不叠加；
// 上一次不健康（或没有记录）时，恢复健康后仍存在的告警都需要通知。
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
