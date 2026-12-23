"""What a plugin declares, checked when it starts."""

import re
from collections.abc import Iterable

from blitz_plugin._plugin import Claim, Mode, Plugin
from blitz_plugin._records import TYPE_URL_PREFIX
from blitz_plugin.proto.blitz.plugin.v1 import plugin_pb2 as pb

INTERFACE_VERSIONS = (1,)

_NAME = re.compile(r"[a-z0-9-]+")
_FULL_NAME = re.compile(r"[A-Za-z_]\w*(\.[A-Za-z_]\w*)*", re.ASCII)
_FAMILIES = ("seed", "value", "naming", "environment", "identity")
_CAPABILITIES = ("producer", "output", "translator", "effector", "datagen_provider")
_ONLY_OVERRIDE = ("seed", "naming")


def describe(plugin: Plugin) -> pb.DescribeResponse:
    """Return the declaration of a plugin, or raise ValueError if it is wrong."""
    if not _NAME.fullmatch(plugin.name):
        raise ValueError(f"name has to be lowercase letters, digits and hyphens, not {plugin.name!r}")
    response = pb.DescribeResponse(
        interface_versions=INTERFACE_VERSIONS, name=plugin.name, version=plugin.version
    )
    if _declared(plugin, "produce", "produces"):
        response.producer.type_urls.extend(_type_urls(plugin.produces))
    if _declared(plugin, "deliver", "delivers"):
        response.output.type_urls.extend(_type_urls(plugin.delivers))
    if _declared(plugin, "translate", "translates"):
        for from_url, to_url in plugin.translates:
            _type_urls((from_url, to_url))
            if from_url == to_url:
                raise ValueError(f"translates has {from_url!r} on both sides")
            response.translator.translations.add(from_type_url=from_url, to_type_url=to_url)
    if _overrides(plugin, "start") != _overrides(plugin, "stop"):
        raise ValueError("an Effector needs both start and stop")
    if _overrides(plugin, "start"):
        response.effector.SetInParent()
    if _declared(plugin, "contribute", "contributes"):
        for claim in plugin.contributes:
            _check(claim)
            response.datagen_provider.claims.add(surface=claim.surface, mode=claim.mode)
    if not any(response.HasField(capability) for capability in _CAPABILITIES):
        raise ValueError(
            "the plugin has no capability: override produce, deliver, translate, start or contribute"
        )
    return response


def _overrides(plugin: Plugin, method: str) -> bool:
    return getattr(type(plugin), method) is not getattr(Plugin, method)


def _declared(plugin: Plugin, method: str, attribute: str) -> bool:
    has_method, has_types = _overrides(plugin, method), bool(getattr(plugin, attribute))
    if has_method != has_types:
        raise ValueError(f"{method}() and {attribute} belong together, but the plugin has only one of them")
    return has_method


def _type_urls(urls: Iterable[str]) -> list[str]:
    if isinstance(urls, str):
        raise ValueError(f"{urls!r} has to be in a list or a tuple")
    checked = list(urls)
    for url in checked:
        if not url.startswith(TYPE_URL_PREFIX) or not _FULL_NAME.fullmatch(url.removeprefix(TYPE_URL_PREFIX)):
            raise ValueError(f"{url!r} is not a type URL. type_url() returns the one of a message class")
    return checked


def _check(claim: Claim) -> None:
    family, _, member = claim.surface.partition(".")
    if family not in _FAMILIES or not member:
        raise ValueError(
            f"{claim.surface!r} is not a surface: it has to be one of {', '.join(_FAMILIES)}, "
            "a dot and a member"
        )
    if claim.mode == Mode.ADD and (family in _ONLY_OVERRIDE or claim.surface == "environment.domain"):
        raise ValueError(f"{claim.surface!r} holds one answer, so it can only be overridden")
    if claim.mode == Mode.OVERRIDE and family == "identity":
        raise ValueError(f"{claim.surface!r} has nothing built in, so it can only be added to")
