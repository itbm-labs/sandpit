from enum import StrEnum


class PathType(StrEnum):
    DNS = "dns"
    FORWARD = "forward"
    HOST_PORT = "host-port"
    ICMP = "icmp"
    INTERCEPTED = "intercepted"
    MCP = "mcp"
    MIRROR = "mirror"
    TCP = "tcp"
    TRANSPARENT = "transparent"
    UDP = "udp"

    def __str__(self) -> str:
        return str(self.value)
