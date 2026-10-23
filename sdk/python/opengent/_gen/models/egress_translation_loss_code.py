from enum import Enum


class EgressTranslationLossCode(str, Enum):
    CIDR_PORTS = "cidr_ports"
    DENY_NOT_EXPRESSIBLE = "deny_not_expressible"
    DNS_RESOLVER_OPEN = "dns_resolver_open"
    DOMAIN_UNSUPPORTED = "domain_unsupported"
    IPV6_UNSUPPORTED = "ipv6_unsupported"
    METADATA_HOST = "metadata_host"
    PLAIN_HTTP_UNSUPPORTED = "plain_http_unsupported"
    PORT_NOT_ENFORCED = "port_not_enforced"
    PORT_UNREACHABLE = "port_unreachable"
    PRIVATE_NOT_SUPPORTED = "private_not_supported"
    RULE_INVALID = "rule_invalid"
    WILDCARD_INCLUDES_APEX = "wildcard_includes_apex"
    WILDCARD_UNSUPPORTED = "wildcard_unsupported"

    def __str__(self) -> str:
        return str(self.value)
