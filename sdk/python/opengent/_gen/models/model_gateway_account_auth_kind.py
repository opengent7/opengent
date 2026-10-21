from enum import Enum


class ModelGatewayAccountAuthKind(str, Enum):
    API_KEY = "api_key"
    DEVICE_CODE = "device_code"
    OAUTH_SUBSCRIPTION = "oauth_subscription"
    SERVICE_TOKEN = "service_token"

    def __str__(self) -> str:
        return str(self.value)
