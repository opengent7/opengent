from enum import Enum


class UpdateMeRequestLocale(str, Enum):
    EN_US = "en-US"
    VALUE_0 = ""
    ZH_CN = "zh-CN"

    def __str__(self) -> str:
        return str(self.value)
