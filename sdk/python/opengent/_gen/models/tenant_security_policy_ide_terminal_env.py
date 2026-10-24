from enum import Enum


class TenantSecurityPolicyIdeTerminalEnv(str, Enum):
    INHERIT_T3 = "inherit_t3"
    PROXY_ONLY = "proxy_only"

    def __str__(self) -> str:
        return str(self.value)
