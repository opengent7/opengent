from enum import Enum


class TenantImagePolicyViewSecretScanScope(str, Enum):
    FILES_ENV_RUN = "files_env_run"
    FILES_ONLY = "files_only"

    def __str__(self) -> str:
        return str(self.value)
