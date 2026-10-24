from enum import Enum


class ModelGatewayUsageTotalPeriod(str, Enum):
    ALL_TIME = "all_time"
    RANGE = "range"
    SINCE_RESTART = "since_restart"
    TODAY = "today"

    def __str__(self) -> str:
        return str(self.value)
