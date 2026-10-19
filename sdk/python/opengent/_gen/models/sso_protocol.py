from enum import Enum


class SSOProtocol(str, Enum):
    DINGTALK = "dingtalk"
    FEISHU = "feishu"
    OIDC = "oidc"
    WECOM = "wecom"

    def __str__(self) -> str:
        return str(self.value)
