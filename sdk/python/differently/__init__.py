"""Official Python SDK for Differently, the self-hosted sandbox and microVM platform."""

from ._client import DEFAULT_BASE_URL, Differently
from ._errors import DifferentlyError
from ._sandbox import Sandbox, Sandboxes, SandboxFiles
from ._version import __version__
from .types import ExecEvent, ExecResult, Page

__all__ = [
    "DEFAULT_BASE_URL",
    "Differently",
    "DifferentlyError",
    "ExecEvent",
    "ExecResult",
    "Page",
    "Sandbox",
    "SandboxFiles",
    "Sandboxes",
    "__version__",
]
