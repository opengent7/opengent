from enum import Enum


class LlmBackendCostUnit(str, Enum):
    QUOTA_POINTS = "quota_points"
    USD = "usd"

    def __str__(self) -> str:
        return str(self.value)
