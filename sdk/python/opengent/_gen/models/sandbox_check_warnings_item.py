from enum import Enum


class SandboxCheckWarningsItem(str, Enum):
    DAYTONA_API_KEY_EXPIRING = "daytona_api_key_expiring"
    DAYTONA_NETWORK_TIER_UNKNOWN = "daytona_network_tier_unknown"
    DAYTONA_REGISTRY_PERMISSION = "daytona_registry_permission"
    PLATFORM_ENTRY_PRIVATE = "platform_entry_private"
    VERCEL_PLAN_UNKNOWN = "vercel_plan_unknown"
    VERCEL_PLATFORM_IP = "vercel_platform_ip"
    VERCEL_TOKEN_NO_EXPIRY = "vercel_token_no_expiry"

    def __str__(self) -> str:
        return str(self.value)
