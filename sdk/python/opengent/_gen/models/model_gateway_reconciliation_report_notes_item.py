from enum import Enum


class ModelGatewayReconciliationReportNotesItem(str, Enum):
    QUOTA_PER_UNIT_UNAVAILABLE = "quota_per_unit_unavailable"
    ROTATED_TOKENS_MISSING = "rotated_tokens_missing"

    def __str__(self) -> str:
        return str(self.value)
