from enum import Enum


class TenantSecurityPolicyRebuildSnapshotFallback(str, Enum):
    AUTO_RESTORE_LATEST = "auto_restore_latest"
    REQUIRE_CONFIRMATION = "require_confirmation"

    def __str__(self) -> str:
        return str(self.value)
