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
    default:
      return "login.sso_failed";
  }
}
