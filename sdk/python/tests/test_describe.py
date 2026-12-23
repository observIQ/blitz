from typing import Any

import pytest

import blitz_plugin as blitz
from blitz_plugin import Claim
from blitz_plugin import plugin_pb2 as pb
from blitz_plugin._describe import describe

PUMP = "type.googleapis.com/acme.medical.v1.InfusionPump"


def method(self: Any, *arguments: Any) -> Any:
    """Stands in for any method of a plugin."""


def declare(**members: Any) -> pb.DescribeResponse:
    members = {"name": "test", **members}
    return describe(type("Test", (blitz.Plugin,), members)())


def test_a_capability_alone_is_the_only_one_declared() -> None:
    cases: dict[str, dict[str, Any]] = {
        "producer": {"produce": method, "produces": (blitz.LOGS, PUMP)},
        "output": {"deliver": method, "delivers": (PUMP,)},
        "translator": {"translate": method, "translates": ((PUMP, blitz.LOGS),)},
        "effector": {"start": method, "stop": method},
        "datagen_provider": {"contribute": method, "contributes": (Claim.override("naming.hostname"),)},
    }
    for capability, members in cases.items():
        got = declare(version="1.4.0", **members)
        assert [field.name for field, _ in got.ListFields()] == [
            "interface_versions",
            "name",
            "version",
            capability,
        ]
        assert (list(got.interface_versions), got.name, got.version) == ([1], "test", "1.4.0")
    assert list(declare(**cases["producer"]).producer.type_urls) == [blitz.LOGS, PUMP]
    assert list(declare(**cases["output"]).output.type_urls) == [PUMP]
    assert declare(**cases["translator"]).translator.translations[0] == pb.Translation(
        from_type_url=PUMP, to_type_url=blitz.LOGS
    )
    assert declare(**cases["datagen_provider"]).datagen_provider.claims[0] == pb.SurfaceClaim(
        surface="naming.hostname", mode=pb.CONTRIBUTION_MODE_OVERRIDE
    )


@pytest.mark.parametrize("surface", ["value.department", "environment.users", "identity.acme.v1.Pump"])
def test_surfaces_that_can_be_added_to(surface: str) -> None:
    got = declare(contribute=method, contributes=[Claim.add(surface)])
    assert got.datagen_provider.claims[0].mode == pb.CONTRIBUTION_MODE_ADD


PRODUCER = {"produce": method, "produces": (blitz.LOGS,)}


@pytest.mark.parametrize(
    ("members", "error"),
    [
        ({}, "no capability"),
        ({**PRODUCER, "name": ""}, "name has to be"),
        ({**PRODUCER, "name": "My Plugin"}, "name has to be"),
        ({"produce": method}, r"produce\(\) and produces belong together"),
        ({"delivers": (blitz.LOGS,)}, r"deliver\(\) and delivers belong together"),
        ({"produce": method, "produces": blitz.LOGS}, "in a list"),
        ({"produce": method, "produces": ("acme.v1.Pump",)}, "not a type URL"),
        ({"produce": method, "produces": ("type.googleapis.com/acme..Pump",)}, "not a type URL"),
        ({"translate": method, "translates": ((PUMP, "logs"),)}, "not a type URL"),
        ({"translate": method, "translates": ((PUMP, PUMP),)}, "both sides"),
        ({"start": method}, "both start and stop"),
        ({"contribute": method, "contributes": (Claim.add("users"),)}, "not a surface"),
        ({"contribute": method, "contributes": (Claim.add("color.red"),)}, "not a surface"),
        ({"contribute": method, "contributes": (Claim.add("profile.load"),)}, "not a surface"),
        ({"contribute": method, "contributes": (Claim.add("seed.users"),)}, "only be overridden"),
        ({"contribute": method, "contributes": (Claim.add("environment.domain"),)}, "only be overridden"),
        ({"contribute": method, "contributes": (Claim.override("identity.a.B"),)}, "only be added"),
    ],
)
def test_wrong_declarations(members: dict[str, Any], error: str) -> None:
    with pytest.raises(ValueError, match=error):
        declare(**members)
