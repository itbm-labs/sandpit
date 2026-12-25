"""The result of an async call that opens a stream or a session."""

from __future__ import annotations

import functools
from collections.abc import Callable, Coroutine, Generator
from types import TracebackType
from typing import Any, Generic, ParamSpec, Protocol, Self, TypeVar

__all__ = ["Opening", "opening"]


class _AsyncCloser(Protocol):
    async def __aenter__(self) -> Self: ...

    async def __aexit__(self, *args: Any) -> bool | None: ...


P = ParamSpec("P")
T = TypeVar("T", bound=_AsyncCloser)


class Opening(Coroutine[Any, Any, T], Generic[T]):
    """A coroutine that also works in async with.

    Await it to get the open object, and close the object at the end. Or use
    the call in async with, which opens the object and closes it::

        async with client.attach(exec_id) as session:
            ...
    """

    def __init__(self, coro: Coroutine[Any, Any, T]) -> None:
        self._coro = coro
        self._opened: T | None = None

    def __await__(self) -> Generator[Any, None, T]:
        return self._coro.__await__()

    def send(self, value: Any) -> Any:
        return self._coro.send(value)

    def throw(self, *args: Any) -> Any:
        return self._coro.throw(*args)

    def close(self) -> None:
        self._coro.close()

    async def __aenter__(self) -> T:
        self._opened = await self._coro
        return await self._opened.__aenter__()

    async def __aexit__(
        self, kind: type[BaseException] | None, value: BaseException | None, trace: TracebackType | None
    ) -> bool | None:
        assert self._opened is not None
        return await self._opened.__aexit__(kind, value, trace)


def opening(call: Callable[P, Coroutine[Any, Any, T]]) -> Callable[P, Opening[T]]:
    """Let the result of an async method work in async with, and still with await."""

    @functools.wraps(call)
    def wrapped(*args: P.args, **kwargs: P.kwargs) -> Opening[T]:
        return Opening(call(*args, **kwargs))

    return wrapped
