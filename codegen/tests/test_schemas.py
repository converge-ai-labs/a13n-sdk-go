"""Fail generation on unresolved tags or unreviewed directional schema drift."""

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
