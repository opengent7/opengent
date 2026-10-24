from enum import Enum


class ModelGatewayBackendUsageUnit(str, Enum):
    QUOTA_POINTS = "quota_points"
    USD = "usd"

    def __str__(self) -> str:
        return str(self.value)
