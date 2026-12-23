"""Random numbers that every language can repeat."""

from collections.abc import Sequence
from typing import Self, TypeVar

_T = TypeVar("_T")
_MASK = (1 << 64) - 1


class Random:
    """The SplitMix64 generator. docs/plugin-interface.md defines every method exactly."""

    def __init__(self, state: int) -> None:
        """Start from a state, of which the low 64 bits count."""
        self._state = state & _MASK

    @classmethod
    def derive(cls, seed: int, *numbers: int) -> Self:
        """Return a generator for one purpose, such as a tick, named by numbers.

        Generators with other numbers are unrelated, so the order in which they
        are used does not matter.
        """
        state = cls(seed).uint64()
        for number in numbers:
            state = cls(state ^ (number & _MASK)).uint64()
        return cls(state)

    def uint64(self) -> int:
        """Return an integer from 0 to 2**64 - 1."""
        self._state = (self._state + 0x9E3779B97F4A7C15) & _MASK
        z = self._state
        z = ((z ^ (z >> 30)) * 0xBF58476D1CE4E5B9) & _MASK
        z = ((z ^ (z >> 27)) * 0x94D049BB133111EB) & _MASK
        return z ^ (z >> 31)

    def below(self, limit: int) -> int:
        """Return an integer from 0 to limit - 1, all equally likely."""
        if not 1 <= limit <= 1 << 64:
            raise ValueError(f"limit has to be from 1 to 2**64, not {limit}")
        usable = (1 << 64) - (1 << 64) % limit
        while (drawn := self.uint64()) >= usable:
            pass
        return drawn % limit

    def random(self) -> float:
        """Return a float from 0 up to but not including 1."""
        return (self.uint64() >> 11) * 2.0**-53

    def choice(self, options: Sequence[_T]) -> _T:
        """Return one of the options, all equally likely."""
        if not options:
            raise IndexError("there is nothing to choose from")
        return options[self.below(len(options))]

    def bytes(self, length: int) -> bytes:
        """Return random bytes, such as 16 for a trace ID."""
        words = (self.uint64().to_bytes(8, "big") for _ in range((length + 7) // 8))
        return b"".join(words)[:length]
