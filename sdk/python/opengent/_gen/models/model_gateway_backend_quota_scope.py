from enum import Enum


class ModelGatewayBackendQuotaScope(str, Enum):
    ACCOUNTS = "accounts"
    BALANCE = "balance"
    KEY = "key"
    SUBSCRIPTION = "subscription"
    TOKEN = "token"

    def __str__(self) -> str:
        return str(self.value)
