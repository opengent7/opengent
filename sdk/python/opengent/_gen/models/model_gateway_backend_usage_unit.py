from enum import Enum


class ModelGatewayBackendUsageUnit(str, Enum):
    QUOTA_POINTS = "quota_points"
    REQUESTS = "requests"
    USD = "usd"

    def __str__(self) -> str:
        return str(self.value)
