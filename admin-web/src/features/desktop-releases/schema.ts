import { compareSemver, DESKTOP_SEMVER_RE, parseSemver } from "~/features/desktop-releases/semver";
import { i18n } from "~/i18n";

export { compareSemver, DESKTOP_SEMVER_RE, parseSemver };

export type DesktopPolicyErrors = {
  recommended_version?: string;
  minimum_version?: string;
};

export function validateDesktopPolicy(values: {
  recommended_version: string;
  minimum_version: string;
}):
  | { ok: true; value: { recommended_version: string; minimum_version: string } }
  | { ok: false; errors: DesktopPolicyErrors } {
  const recommended_version = values.recommended_version.trim();
  const minimum_version = values.minimum_version.trim();
  const recValid = recommended_version === "" || parseSemver(recommended_version) !== null;
  const minValid = minimum_version === "" || parseSemver(minimum_version) !== null;
  const errors: DesktopPolicyErrors = {};
  if (!recValid) {
    errors.recommended_version = i18n.t("platform:desktop.validation.version");
  }
  if (!minValid) {
    errors.minimum_version = i18n.t("platform:desktop.validation.version");
  }
  if (
    recValid &&
    minValid &&
    recommended_version !== "" &&
    minimum_version !== "" &&
    compareSemver(minimum_version, recommended_version) > 0
  ) {
    errors.minimum_version = i18n.t("platform:desktop.validation.policyMinExceedsRec");
  }
  if (errors.recommended_version || errors.minimum_version) {
    return { ok: false, errors };
  }
  return { ok: true, value: { recommended_version, minimum_version } };
}
