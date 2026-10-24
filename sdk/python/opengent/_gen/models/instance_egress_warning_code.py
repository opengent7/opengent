from enum import Enum


class InstanceEgressWarningCode(str, Enum):
    EGRESS_POLICY_FALLBACK = "egress_policy_fallback"
    EGRESS_POLICY_UNENFORCED = "egress_policy_unenforced"

    def __str__(self) -> str:
        return str(self.value)
