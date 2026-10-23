from enum import Enum


class ModelGatewayPluginManifestConnectionMode(str, Enum):
    BUNDLED = "bundled"
    EXTERNAL_SERVICE = "external_service"

    def __str__(self) -> str:
        return str(self.value)
