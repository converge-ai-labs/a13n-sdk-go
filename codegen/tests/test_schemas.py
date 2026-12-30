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


def read_run_contract(*, http: bool) -> dict:
    if http:
        return read_contract()
    schema = json.loads(
        (ROOT / "contract/session-stream.schema.json").read_text().replace("#/$defs/", schemas.SCHEMA_REF)
    )
    return {"components": {"schemas": schema["$defs"]}}


@pytest.mark.parametrize("http", [True, False], ids=["openapi", "session-stream"])
def test_split_run_models_keep_nullable_input_and_share_names(http: bool) -> None:
    document = read_run_contract(http=http)
    graph = document["components"]["schemas"]
    input_name = "RunConfigurationInput-Input" if http else "RunConfigurationInput"
    access = copy.deepcopy(graph[input_name]["properties"]["private_network_access"])
    schemas.normalize_split_run_models(document, http=http)

    assert "RunOptionsInput" not in graph and "RunConfigurationInput" not in graph
    assert graph["RunConfiguration"]["properties"]["private_network_access"] == access
    assert graph["RunOptions"]["properties"]["configuration"]["anyOf"][0] == {
        "$ref": schemas.SCHEMA_REF + "RunConfiguration"
    }
    for name in ("EntryView", "RunView", *(("NewThread", "Message", "Fork", "ScheduleInvocation") if http else ())):
        assert graph[name]["properties"]["options"]["$ref"] == schemas.SCHEMA_REF + "RunOptions"


@pytest.mark.parametrize("member", ["configuration", "options", "policy"])
def test_split_run_models_reject_unreviewed_drift(member: str) -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    if member == "configuration":
        graph["RunConfiguration"]["required"] = ["extensions"]
        reason = "RunConfiguration: unexpected submitted/accepted schema drift"
    elif member == "options":
        graph["RunOptions"]["properties"]["labels"]["maxProperties"] += 1
        reason = "RunOptions: unexpected submitted/accepted schema drift"
    else:
        for direction in ("Input", "Output"):
            graph[f"RunConfigurationInput-{direction}"]["properties"]["private_network_access"]["anyOf"].pop()
        reason = "RunConfiguration: unexpected private network access input schema"
    with pytest.raises(ValueError, match=reason):
        schemas.normalize_split_run_models(document, http=True)


@pytest.mark.parametrize(
    ("http", "name", "field", "target"),
    [
        (True, "NewThread", "options", "RunOptions"),
        (True, "EntryView", "options", "RunOptionsInput-Input"),
        (False, "RunOptionsInput", "configuration", "RunConfiguration"),
    ],
    ids=["http-submitted-uses-accepted", "http-echoed-uses-submitted", "session-submitted-uses-accepted"],
)
def test_split_run_models_reject_misdirected_references(http: bool, name: str, field: str, target: str) -> None:
    document = read_run_contract(http=http)
    property_schema = document["components"]["schemas"][name]["properties"][field]
    ref = property_schema["anyOf"][0] if field == "configuration" else property_schema
    ref["$ref"] = schemas.SCHEMA_REF + target

    with pytest.raises(
        ValueError, match=f"unexpected split Run model reference at /components/schemas/{name}/properties/{field}"
    ):
        schemas.normalize_split_run_models(document, http=http)


def test_property_choices_drop_only_presence_constraints() -> None:
    document = read_contract()
    graph = document["components"]["schemas"]
    credentials = ("CredentialCreate", "CredentialRotation")
    expected = {}
    for name in credentials:
        expected[name] = copy.deepcopy(graph[name])
        assert expected[name].pop("oneOf") == [{"required": ["value"]}, {"required": ["secret_ref"]}]
    typed_union = copy.deepcopy(graph["RunEnvironment-Input"])
    variation = copy.deepcopy(graph["CredentialCreate"])
    variation["oneOf"][0]["properties"] = {"value": {"type": "string"}}
    graph["TypedChoice"] = copy.deepcopy(variation)

    schemas.normalize_property_choices(document)

    for name in credentials:
        assert graph[name] == expected[name]
    assert graph["RunEnvironment-Input"] == typed_union
    assert graph["TypedChoice"] == variation
