from enum import Enum


class ModelGatewayRateMultiplierKind(str, Enum):
    APPLIED_PEAK = "applied_peak"
    EFFECTIVE = "effective"
    GROUP = "group"
    PEAK = "peak"
    RESOLVED = "resolved"
    USER = "user"

    def __str__(self) -> str:
        return str(self.value)
