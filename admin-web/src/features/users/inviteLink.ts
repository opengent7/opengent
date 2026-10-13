/** 邀请接受页在用户前端（与 server/internal/notify 生成的邮件链接一致）：令牌放在 fragment 中，不进入服务器日志。 */
export function inviteLink(token: string, origin = window.location.origin): string {
  return `${origin}/invite#token=${encodeURIComponent(token)}`;
}
