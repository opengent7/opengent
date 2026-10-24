from enum import Enum


class ModelGatewayProviderCapabilityReason(str, Enum):
    CONNECTION_DISABLED = "connection_disabled"
    CREDENTIAL_SCOPE_MISSING = "credential_scope_missing"
    DIGEST_MISMATCH = "digest_mismatch"
    NOT_OFFERED = "not_offered"
    NOT_VERIFIED = "not_verified"
    PLATFORM_DENIED = "platform_denied"
    TENANT_DISABLED = "tenant_disabled"
    TIER_UNAVAILABLE = "tier_unavailable"

    def __str__(self) -> str:
        return str(self.value)
