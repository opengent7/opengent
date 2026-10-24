from enum import Enum


class ModelGatewayBackendReportSource(str, Enum):
    BACKEND_REPORTED = "backend_reported"

    def __str__(self) -> str:
        return str(self.value)
