from enum import Enum


class SandboxCheckWarningsItem(str, Enum):
    DAYTONA_API_KEY_EXPIRING = "daytona_api_key_expiring"
    DAYTONA_NETWORK_TIER_UNKNOWN = "daytona_network_tier_unknown"
    PLATFORM_ENTRY_PRIVATE = "platform_entry_private"

    def __str__(self) -> str:
        return str(self.value)
