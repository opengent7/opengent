from enum import Enum


class TenantSecurityPolicyModelGatewayUnroutedKeys(str, Enum):
    ALLOW_MEMBER_KEYS = "allow_member_keys"
    BLOCK_ALL = "block_all"

    def __str__(self) -> str:
        return str(self.value)
