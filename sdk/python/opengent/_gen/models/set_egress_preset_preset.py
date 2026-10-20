from enum import Enum


class SetEgressPresetPreset(str, Enum):
    AGENT_ENDPOINTS = "agent_endpoints"
    AGENT_PACKAGES = "agent_packages"
    GIT_HOSTING = "git_hosting"
    MODEL_PROVIDERS = "model_providers"
    PACKAGE_MANAGERS = "package_managers"
    SYSTEM_SOURCES = "system_sources"

    def __str__(self) -> str:
        return str(self.value)
