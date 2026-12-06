from enum import Enum


class CreateModelGatewayProviderRequestPluginKey(str, Enum):
    CLIPROXYAPI = "cliproxyapi"
    LITELLM = "litellm"
    NEW_API = "new-api"
    OPENGENT = "opengent"
    SUB2API = "sub2api"

    def __str__(self) -> str:
        return str(self.value)
