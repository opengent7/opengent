from enum import Enum


class UpdateModelGatewayProviderRequestModelSync(str, Enum):
    OFF = "off"
    ON = "on"

    def __str__(self) -> str:
        return str(self.value)
