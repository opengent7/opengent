from enum import Enum


class TenantUpdateDefaultLocale(str, Enum):
    EN_US = "en-US"
    ZH_CN = "zh-CN"

    def __str__(self) -> str:
        return str(self.value)
