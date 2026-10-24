from enum import Enum


class UpdateModelGatewayProviderRequestManagementScope(str, Enum):
    DEDICATED = "dedicated"
    NONE = "none"
    SELF = "self"

    def __str__(self) -> str:
        return str(self.value)
