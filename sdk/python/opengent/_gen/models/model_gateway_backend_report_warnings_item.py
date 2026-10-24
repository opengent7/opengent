from enum import Enum


class ModelGatewayBackendReportWarningsItem(str, Enum):
    VERSION_MISMATCH = "version_mismatch"

    def __str__(self) -> str:
        return str(self.value)
