from enum import Enum


class TenantSecurityPolicyContinuationModelMismatch(str, Enum):
    IGNORE = "ignore"
    REJECT = "reject"

    def __str__(self) -> str:
        return str(self.value)
