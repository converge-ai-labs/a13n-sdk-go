"""Build the Go model graph and HTTP bindings from the local Service snapshot."""

import copy
import json
import re
import shutil
import subprocess
import tempfile
from pathlib import Path

from projection import load_operations, project
from schemas import (
    normalize_property_choices,
    normalize_split_run_models,
    objects,
    rewrite_refs,
    validate_discriminators,
)

ROOT = Path(__file__).resolve().parents[1]
CONFIG = ROOT / "codegen"
MODULE = "github.com/converge-ai-labs/a13n-sdk-go"


def run(*args: str) -> None:
    subprocess.run(args, cwd=ROOT, check=True)


def reference(name: str) -> dict:
    return {"$ref": f"#/components/schemas/{name}"}


def name_skill_sync(schemas: dict) -> None:
    """Factor the shared inline union so oapi-codegen emits its JSON methods."""
    if "AgentOverride" not in schemas:
        return
    choices = schemas["AgentOverride"]["properties"]["skill_sync"]["anyOf"]
    policy = choices[0]
    schemas["SkillSync"] = policy
    choices[0] = reference("SkillSync")
    if "AgentConfig" not in schemas:
        return
    skill_sync = schemas["AgentConfig"]["properties"]["skill_sync"]
    assert {k: v for k, v in skill_sync.items() if k != "title"} == policy
    schemas["AgentConfig"]["properties"]["skill_sync"] = reference("SkillSync")


def normalize_schema(value: object) -> None:
    if isinstance(value, list):
        for child in value:
            normalize_schema(child)
    if not isinstance(value, dict):
        return
    if value.get("format") == "email":
        value["x-go-type"] = "string"
    for child in value.values():
        normalize_schema(child)


def scalar_type(name: str) -> dict:
    return {
        "x-go-type": f"jsonunion.{name}",
        "x-go-type-import": {"path": f"{MODULE}/internal/jsonunion", "name": "jsonunion"},
    }


def project_tool_prefixes(graph: dict) -> None:
    graph["ToolPrefix"] = scalar_type("StringOrBool")
    for model, field in (
        ("McpConfig", "tool_prefix"),
        ("ConnectorConfig", "tool_prefix"),
        ("ConnectionSelection", "tool_prefix"),
        ("DiscoverySource", "default_tool_prefix"),
    ):
        if model not in graph:
            continue
        prop = graph[model]["properties"][field]
        choices = prop.pop("anyOf")
        assert [choice.get("type") for choice in choices] in (["string", "boolean"], ["string", "boolean", "null"])
        scalar = "ToolPrefix"
        if model == "DiscoverySource":
            assert choices[1]["const"] is False
            scalar = "DefaultToolPrefix"
            graph[scalar] = scalar_type("StringOrFalse")
            fallback = graph[model]["properties"]["fallback_group_name"]
            assert fallback.pop("anyOf") == [{"type": "string"}, {"type": "null"}]
            fallback["type"] = "string"  # Read-only; nil represents both omission and null.
        if len(choices) == 3:
            prop["anyOf"] = [reference(scalar), choices[2]]
        else:
            prop.update(reference(scalar))


def project_platform_groups(graph: dict) -> None:
    prop = graph["ToolSearchGroup"]["properties"]["platform_groups"]
    assert prop["type"] == "array" and prop["items"] == reference("PlatformGroup")
    prop.update({"x-go-type-skip-optional-pointer": True, "x-omitzero": True, "x-omitempty": False})


def project_budget_limits(graph: dict) -> None:
    progress = graph["Budget"]["properties"]["progress_percent"]
    assert progress["type"] == "number"
    progress["format"] = "double"  # Preserve Service's float64 percentage.
    graph["BudgetLimitAmount"] = scalar_type("NumberOrString")
    for model in ("BudgetCreate", "BudgetUpdate"):
        prop = graph[model]["properties"]["limit_amount"]
        assert [choice.get("type") for choice in prop["anyOf"]] == ["number", "string"]
        prop.clear()
        prop.update(reference("BudgetLimitAmount"))
    # The optional PATCH union omits its zero value; even an explicitly constructed
    # zero union cannot silently put a null on the wire.
    graph["BudgetUpdate"]["properties"]["limit_amount"].update(
        {"x-go-type-skip-optional-pointer": True, "x-omitzero": True, "x-omitempty": False}
    )


def add_realtime_overlay(schema: dict, http_graph: dict) -> None:
    graph = schema["$defs"]
    pending = {"DesktopOverlayFrame"}
    overlay = {}
    while pending:
        name = min(pending)
        pending.remove(name)
        overlay[name] = copy.deepcopy(graph[name])
        pending.update(node["$ref"].removeprefix("#/$defs/") for _, node in objects(overlay[name]) if "$ref" in node)
        pending.difference_update(overlay)
    names = {name: name.lstrip("_") for name in overlay}
    names["_OverlayLabel"] = "OverlayLabelText"
    rewrite_refs(overlay, {f"#/$defs/{old}": reference(new)["$ref"] for old, new in names.items()})
    overlay["DesktopOverlayFrame"]["required"].append("type")  # Every received frame carries its tag.
    # Name the item union so it has a public Go type and methods.
    snapshot = overlay["DesktopOverlaySnapshot"]["properties"]
    items = snapshot["items"]
    http_graph["OverlayItem"] = items["items"]
    items["items"] = reference("OverlayItem")
    # These required, nullable fields always marshal, with nil representing null.
    for field, type_name in (("target", "OverlayTarget"), ("virtual_cursor", "OverlayCursor"), ("ttl_ms", "int")):
        branches = snapshot[field]["anyOf"]
        value = {"type": "integer", "minimum": 0} if type_name == "int" else reference(type_name)
        assert branches == [value, {"type": "null"}]
        snapshot[field] = {"x-go-type": f"*{type_name}"}
    for name, model in overlay.items():
        assert names[name] not in http_graph
        http_graph[names[name]] = model


def project_wide_integers(document: dict) -> None:
    """Use fixed-width Go types where the wire range exceeds a 32-bit int."""
    for _, schema in objects(document):
        if schema.get("type") != "integer" or "x-go-type" in schema:
            continue
        minimum = schema.get("minimum", -(2**31))
        maximum = schema.get("maximum", 2**31 - 1)
        if minimum < -(2**31) or maximum >= 2**31:
            if minimum >= 0 and maximum < 2**32:
                schema["x-go-type"] = "uint32"
            elif minimum >= 0 and maximum >= 2**63:
                schema["x-go-type"] = "uint64"
            else:
                schema["x-go-type"] = "int64"


def normalize_http(document: dict) -> None:
    schemas = document["components"]["schemas"]
    validate_discriminators(document, schemas, "#/components/schemas/")
    normalize_split_run_models(document, http=True)
    normalize_property_choices(document)
    normalize_schema(document)
    project_wide_integers(document)
    # The directory readback cursor is used as the next browse offset.
    next_offset, null = schemas["Directory"]["properties"]["next_offset"]["anyOf"]
    assert next_offset["type"] == "integer" and null["type"] == "null"
    next_offset["x-go-type"] = schemas["Browse"]["properties"]["offset"]["x-go-type"]
    # Keep pre-existing pricing/usage fields string-valued for SDK compatibility.
    for name, field in (("PriceComponent", "price"), ("PriceTier", "price"), ("UsageLimits", "cost_limit")):
        prop = schemas[name]["properties"][field]
        choices = prop.pop("anyOf")
        assert choices[0]["type"] == "number" and choices[1]["type"] == "string"
        if len(choices) == 2:
            prop.update(choices[1])
        else:
            prop["anyOf"] = choices[1:]
    project_budget_limits(schemas)
    project_tool_prefixes(schemas)
    project_platform_groups(schemas)
    name_skill_sync(schemas)
    validate_discriminators(document, schemas, "#/components/schemas/")
    schemas["JsonValue"]["x-go-type"] = "json.RawMessage"
    schemas["MessageHistory"]["items"]["x-go-type"] = "json.RawMessage"
    # Entry is a filesystem listing row; EntryKind names the inbox event enum.
    schemas["FilesystemEntryKind"] = schemas["Entry"]["properties"]["kind"]
    schemas["Entry"]["properties"]["kind"] = reference("FilesystemEntryKind")
    # The request and readback use the same enum, named once to avoid competing inline names.
    target = schemas["DeploymentUpgrade"]["properties"]["target"]
    deployment = schemas["Deployment"]["properties"]["upgrade_target"]["anyOf"]
    assert {k: v for k, v in target.items() if k != "title"} == deployment[0]
    schemas["DeploymentUpgradeTarget"] = deployment[0]
    deployment[0] = reference("DeploymentUpgradeTarget")
    schemas["DeploymentUpgrade"]["properties"]["target"] = reference("DeploymentUpgradeTarget")
    for parameter in document["paths"]["/api/v1/traces/search"]["get"]["parameters"]:
        if parameter["name"] in {"min_duration_seconds", "max_duration_seconds", "min_cost_usd", "max_cost_usd"}:
            parameter["schema"] = {"type": "string"}


def enforce_overlay_writer_tags(generated: str, overlay: dict) -> str:
    # oapi-codegen skips all writer stamping in a union with a many-to-one map.
    # Stamp unambiguous tags on each local copy and require an explicit valid
    # discriminator for the shared shape. Read-side union behavior stays open.
    mapping = overlay["discriminator"]["mapping"]
    for branch in overlay["oneOf"]:
        ref = branch["$ref"]
        variant = ref.rsplit("/", 1)[1]
        tags = [tag for tag, target in mapping.items() if target == ref]
        assert tags
        guard = (
            f"v.Kind = {json.dumps(tags[0])}"
            if len(tags) == 1
            else f'if !v.Kind.Valid() {{ return errors.New("invalid {variant} kind") }}'
        )
        for method in ("From", "Merge"):
            signature = f"func (t *OverlayItem) {method}{variant}(v {variant}) error {{\n"
            if generated.count(signature) != 1:
                raise ValueError(f"missing unique generated OverlayItem.{method}{variant}")
            generated = generated.replace(signature, signature + "\t" + guard + "\n", 1)
    return generated


def bindings(document: dict, output: Path, config: str) -> None:
    source = output.with_suffix(".json")
    source.write_text(json.dumps(document, ensure_ascii=False))
    run(
        "go",
        "run",
        "github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.0",
        "--config",
        str(CONFIG / config),
        "-o",
        str(output),
        str(source),
    )
    source.unlink()
    generated = output.read_text().replace('"github.com/oapi-codegen/nullable"', f'"{MODULE}/internal/opt"')
    generated = generated.replace("nullable.Nullable[", "opt.Opt[")
    if "runtime.JSONMerge(" in generated:
        generated = generated.replace("runtime.JSONMerge(", "jsonunion.Merge(")
        if f'"{MODULE}/internal/jsonunion"' not in generated:
            generated = generated.replace("import (", f'import (\n"{MODULE}/internal/jsonunion"', 1)
        if "runtime." not in generated:
            generated = generated.replace('\n\t"github.com/oapi-codegen/runtime"', "")
    generated = re.sub(r"(?m)^([^\n]*\bopt\.Opt\[[^\n]+`json:\"[^\"]+),omitempty(\")", r"\1,omitzero\2", generated)
    if overlay := document["components"]["schemas"].get("OverlayItem"):
        generated = enforce_overlay_writer_tags(generated, overlay)
    output.write_text(generated)
    run("gofmt", "-w", str(output))


def generate_session(schema: dict, http_schemas: dict, output: Path) -> None:
    schema = copy.deepcopy(schema)
    graph = schema["$defs"]
    validate_discriminators(schema, graph, "#/$defs/")
    graph["JsonValue"]["x-go-type"] = "json.RawMessage"
    graph["Delta"]["properties"]["event"]["x-go-type"] = "map[string]json.RawMessage"
    # Stream callers use the same display item types and network policy enum as REST callers.
    for name in ("Item", "ContentRef", "ItemKind", "ItemState", "PrivateNetworkAccess"):
        schema_type = json.loads(json.dumps(graph[name]).replace("#/$defs/", "#/components/schemas/"))
        if name == "Item":
            schema_type["properties"]["ended_at"].pop("default", None)
        assert schema_type == http_schemas[name], f"display schema differs from REST: {name}"
        graph[name] = {
            "x-go-type": f"wire.{name}",
            "x-go-type-import": {"path": f"{MODULE}/internal/wire", "name": "wire"},
        }
    name_skill_sync(graph)
    document = {
        "openapi": "3.1.0",
        "info": {"title": schema["title"], "version": "1"},
        "paths": {},
        "components": {"schemas": graph},
    }
    document = json.loads(json.dumps(document).replace("#/$defs/", "#/components/schemas/"))
    validate_discriminators(document, document["components"]["schemas"], "#/components/schemas/")
    graph = document["components"]["schemas"]
    normalize_split_run_models(document, http=False)
    project_wide_integers(document)
    project_tool_prefixes(graph)
    project_platform_groups(graph)
    output.mkdir()
    bindings(document, output / "models.gen.go", "session.yaml")


def install(output: Path, target: Path) -> None:
    # Both target directories contain generator-owned files only.
    if target.exists():
        shutil.rmtree(target)
    shutil.copytree(output, target)


def main() -> None:
    document = json.loads((ROOT / "contract/openapi.json").read_text())
    overlay = json.loads((ROOT / "contract/sdk-overlay.json").read_text())
    operations = load_operations(document, overlay)
    normalize_http(document)
    for protocol in ("thread", "realtime"):
        schema = json.loads((ROOT / f"contract/{protocol}-stream.schema.json").read_text())
        validate_discriminators(schema, schema["$defs"], "#/$defs/")
        if protocol == "realtime":
            add_realtime_overlay(schema, document["components"]["schemas"])
    with tempfile.TemporaryDirectory(prefix="sdk-codegen-", dir=ROOT) as temp:
        work = Path(temp)
        wire = work / "wire"
        wire.mkdir()
        projected = project(document, operations)
        bindings(document, wire / "client.gen.go", "config.yaml")
        models, resources = projected.emit(wire / "client.gen.go", wire / "model_methods.gen.go")
        (work / "models.gen.go").write_text(models)
        (work / "resources.gen.go").write_text(resources)
        run(
            "gofmt",
            "-w",
            str(work / "models.gen.go"),
            str(work / "resources.gen.go"),
            str(wire / "model_methods.gen.go"),
        )
        generate_session(
            json.loads((ROOT / "contract/session-stream.schema.json").read_text()),
            document["components"]["schemas"],
            wire / "sessionstream",
        )
        install(wire, ROOT / "internal/wire")
        for file in ("models.gen.go", "resources.gen.go"):
            shutil.copyfile(work / file, ROOT / file)


if __name__ == "__main__":
    main()
