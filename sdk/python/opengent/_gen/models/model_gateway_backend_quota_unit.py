from enum import Enum


class ModelGatewayBackendQuotaUnit(str, Enum):
    QUOTA_POINTS = "quota_points"
    SIGNALS = "signals"
    USD = "usd"

    def __str__(self) -> str:
        return str(self.value)
