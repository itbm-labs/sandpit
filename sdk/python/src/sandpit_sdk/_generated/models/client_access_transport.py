from enum import StrEnum


class ClientAccessTransport(StrEnum):
    CLIENT_ACCESS_TRANSPORT_HTTP = "http"
    CLIENT_ACCESS_TRANSPORT_LOCAL = "local"
    CLIENT_ACCESS_TRANSPORT_SSH = "ssh"
    CLIENT_ACCESS_TRANSPORT_TLS = "tls"

    def __str__(self) -> str:
        return str(self.value)
