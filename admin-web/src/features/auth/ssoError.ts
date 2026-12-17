/** sso_error 来自地址栏，只识别服务端定义的原因，其余显示通用文案。 */
export function ssoErrorMessageKey(reason: string) {
  switch (reason) {
    case "verification_required":
      return "login.sso_verification_required";
    case "verification_unavailable":
      return "login.sso_verification_unavailable";
    case "wecom_open_in_app":
      return "login.sso_wecom_open_in_app";
    case "email_missing":
      return "login.sso_email_missing";
    case "email_not_verified":
      return "login.sso_email_not_verified";
    case "rate_limited":
      return "login.sso_rate_limited";
    case "account_disabled":
      return "login.sso_account_disabled";
    case "membership_disabled":
      return "login.sso_membership_disabled";
    case "no_role":
      return "login.sso_no_role";
    case "idp_denied":
      return "login.sso_idp_denied";
    case "idp_unavailable":
      return "login.sso_idp_unavailable";
    default:
      return "login.sso_failed";
  }
}
