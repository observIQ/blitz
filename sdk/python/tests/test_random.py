import pytest

from blitz_plugin import Random


def test_uint64_matches_the_published_splitmix64() -> None:
    # The outputs that https://rosettacode.org/wiki/Pseudo-random_numbers/Splitmix64 asks for.
    random = Random(1234567)
    assert [random.uint64() for _ in range(5)] == [
        6457827717110365317,
        3203168211198807973,
        9817491932198370423,
        4593380528125082431,
        16408922859458223821,
    ]


def test_derive_is_defined_by_uint64() -> None:
    first = Random(-5).uint64()
    second = Random(first ^ 9).uint64()
    assert Random.derive(-5).uint64() == Random(first).uint64()
    assert Random.derive(-5, 9).uint64() == Random(second).uint64()


def test_derived_generators_differ() -> None:
    draws = {Random.derive(seed, index).uint64() for seed in range(-20, 20) for index in range(40)}
    assert len(draws) == 1600


def test_below_rejects_what_would_be_uneven(monkeypatch: pytest.MonkeyPatch) -> None:
    draws = iter([2**64 - 1, 2**64 - 2, 3])
    monkeypatch.setattr(Random, "uint64", lambda self: next(draws))
    # 2**64 is 1 more than a multiple of 3, so the highest value is not usable.
    assert Random(0).below(3) == (2**64 - 2) % 3
    assert next(draws) == 3


def test_below_limits() -> None:
    assert Random(0).below(1) == 0
    assert Random(0).below(1 << 64) == Random(0).uint64()
    for limit in (0, -1, (1 << 64) + 1):
        with pytest.raises(ValueError, match="limit"):
            Random(0).below(limit)


def test_random_uses_the_high_53_bits(monkeypatch: pytest.MonkeyPatch) -> None:
    assert Random(3).random() == (Random(3).uint64() >> 11) / 2**53
    monkeypatch.setattr(Random, "uint64", lambda self: 2**64 - 1)
    assert Random(0).random() == 1 - 2**-53


def test_choice() -> None:
    options = ["a", "b", "c"]
    assert Random(8).choice(options) == options[Random(8).below(3)]
    with pytest.raises(IndexError):
        Random(8).choice([])


def test_bytes_are_big_endian_words() -> None:
    random = Random(1234567)
    want = (6457827717110365317).to_bytes(8, "big") + (3203168211198807973).to_bytes(8, "big")
    assert random.bytes(16) == want
    assert Random(1234567).bytes(11) == want[:11]
    assert Random(0).bytes(0) == b""
