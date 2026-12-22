"""Fail generation on unresolved tags or unreviewed directional schema drift."""

import copy
import importlib.util
import json
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location("schemas", ROOT / "codegen/schemas.py")
assert SPEC and SPEC.loader
schemas = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(schemas)


def read_contract() -> dict:
    return json.loads((ROOT / "contract/openapi.json").read_text())


def test_directional_discriminator_refs_and_tags_survive_normalization() -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    schemas.validate_discriminators(document, graph, schemas.SCHEMA_REF)
    schemas.normalize_directions(document)
    environment = graph["RunEnvironment"]
    assert environment["discriminator"]["mapping"] == {
        "fresh": schemas.SCHEMA_REF + "FreshRunEnvironment",
        "existing": schemas.SCHEMA_REF + "ExistingRunEnvironment",
        "none": schemas.SCHEMA_REF + "NoPrimaryEnvironment",
    }
    assert {branch["$ref"] for branch in environment["oneOf"]} == set(environment["discriminator"]["mapping"].values())
    schemas.validate_discriminators(document, graph, schemas.SCHEMA_REF)


@pytest.mark.parametrize("problem", ["mapping", "missing", "const"])
def test_discriminators_require_complete_existing_const_targets(problem: str) -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    environment = graph["RunEnvironment-Input"]
    if problem == "mapping":
        del environment["discriminator"]["mapping"]["fresh"]
        reason = "cover exactly the oneOf branches"
    elif problem == "missing":
        del graph["FreshRunEnvironment-Input"]
        reason = "missing discriminator target"
    else:
        graph["FreshRunEnvironment-Input"]["properties"]["mode"]["const"] = "new"
        reason = "disagrees with"
    with pytest.raises(ValueError, match=reason):
        schemas.validate_discriminators(document, graph, schemas.SCHEMA_REF)


def test_directional_drift_is_rejected_in_identical_and_allowlisted_pairs() -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    graph["ExistingRunEnvironment-Output"]["required"].append("working_directory")
    with pytest.raises(ValueError, match="ExistingRunEnvironment: unexpected Input/Output schema drift"):
        schemas.normalize_directions(document)

    document = read_contract()
    graph = document["components"]["schemas"]
    graph["DynamicSubagents-Input"]["properties"]["allowed_models"]["maxItems"] += 1
    with pytest.raises(ValueError, match="DynamicSubagents: unexpected Input/Output schema drift"):
        schemas.normalize_directions(document)


@pytest.mark.parametrize("pattern", [None, r"^\d+\.\d+$"])
def test_decimal_directions_preserve_string_and_write_union(pattern: str | None) -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    expected = {}
    for name, field in (("PriceComponent", "price"), ("PriceTier", "price"), ("UsageLimits", "cost_limit")):
        write = graph[f"{name}-Input"]["properties"][field]
        read = graph[f"{name}-Output"]["properties"][field]
        if pattern is not None:
            write["anyOf"][1]["pattern"] = pattern
            read_text = read["anyOf"][0] if name == "UsageLimits" else read
            read_text["pattern"] = pattern
        expected[name, field] = copy.deepcopy(write)

    schemas.normalize_directions(document)

    for (name, field), expected_field in expected.items():
        assert graph[name]["properties"][field] == expected_field


def test_decimal_directions_reject_string_constraint_drift() -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    graph["PriceComponent-Output"]["properties"]["price"]["minLength"] = 1

    with pytest.raises(ValueError, match="PriceComponent: unexpected Input/Output schema drift"):
        schemas.normalize_directions(document)


def test_decimal_directions_reject_number_constraint_drift() -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    graph["UsageLimits-Input"]["properties"]["cost_limit"]["anyOf"][0]["minimum"] = 0

    with pytest.raises(ValueError, match="UsageLimits: unexpected Input/Output schema drift"):
        schemas.normalize_directions(document)


@pytest.mark.parametrize("constraint", [{"enum": ["0.00"]}, {"format": "decimal"}])
def test_decimal_directions_reject_shared_string_constraints(constraint: dict) -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    graph["PriceComponent-Input"]["properties"]["price"]["anyOf"][1].update(constraint)
    graph["PriceComponent-Output"]["properties"]["price"].update(constraint)

    with pytest.raises(ValueError, match="PriceComponent: unexpected Input/Output schema drift"):
        schemas.normalize_directions(document)


@pytest.mark.parametrize("reverse_input", [False, True])
@pytest.mark.parametrize("reverse_output", [False, True])
def test_media_type_directions_preserve_write_shape_in_either_branch_order(
    reverse_input: bool, reverse_output: bool
) -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    write = graph["MediaProfileOverride-Input"]
    read = graph["MediaProfileOverride-Output"]
    for kind in ("audio", "document", "image", "video"):
        name = f"supported_{kind}_media_types"
        if reverse_input:
            write["properties"][name]["anyOf"].reverse()
        if reverse_output:
            read["properties"][name]["anyOf"].reverse()

    expected = copy.deepcopy(write)
    schemas.normalize_directions(document)

    assert graph["MediaProfileOverride"] == expected


def test_media_type_directions_reject_item_type_drift() -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    audio_choices = graph["MediaProfileOverride-Output"]["properties"]["supported_audio_media_types"]["anyOf"]
    next(choice for choice in audio_choices if choice["type"] == "array")["items"]["type"] = "integer"

    with pytest.raises(ValueError, match="MediaProfileOverride: unexpected Input/Output schema drift"):
        schemas.normalize_directions(document)


def test_discriminators_require_all_tags_for_shared_variant() -> None:
    schema = json.loads((ROOT / "contract/realtime-stream.schema.json").read_text())
    graph = schema["$defs"]
    items = graph["DesktopOverlaySnapshot"]["properties"]["items"]["items"]
    mapping = items["discriminator"]["mapping"]
    assert mapping["box"] == mapping["ellipse"] == "#/$defs/OverlayShape"
    schemas.validate_discriminators(schema, graph, "#/$defs/")
    del mapping["ellipse"]
    with pytest.raises(ValueError, match="disagrees with"):
        schemas.validate_discriminators(schema, graph, "#/$defs/")
