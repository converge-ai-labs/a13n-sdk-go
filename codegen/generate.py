"""Build the Go model graph and HTTP bindings from the local Service snapshot."""

import copy
import json
import re
import shutil
import subprocess
import tempfile
from pathlib import Path

from projection import load_operations, project
from schemas import normalize_directions, validate_discriminators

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
    choices = value.get("anyOf", [])
    numbers = [x for x in choices if x.get("type") == "number"]
    decimals = [x for x in choices if x.get("type") == "string" and x.get("pattern", "").startswith("^(?!^[-+.]")]
    if numbers and decimals:
        # Decimal-valued fields accept strings on write and return strings on read.
        choices = [x for x in choices if x not in numbers]
        if len(choices) == 1:
            del value["anyOf"]
            value.update(choices[0])
        else:
            value["anyOf"] = choices
    for child in value.values():
        normalize_schema(child)


def normalize_http(document: dict) -> None:
    schemas = document["components"]["schemas"]
    validate_discriminators(document, schemas, "#/components/schemas/")
    normalize_directions(document)
    normalize_schema(document)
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
        generated = generated.replace("import (", f'import (\n"{MODULE}/internal/jsonunion"', 1)
        if "runtime." not in generated:
            generated = generated.replace('\n\t"github.com/oapi-codegen/runtime"', "")
    generated = re.sub(r"(?m)^([^\n]*\bopt\.Opt\[[^\n]+`json:\"[^\"]+),omitempty(\")", r"\1,omitzero\2", generated)
    output.write_text(generated)
    run("gofmt", "-w", str(output))


def generate_session(schema: dict, http_schemas: dict, output: Path) -> None:
    schema = copy.deepcopy(schema)
    graph = schema["$defs"]
    validate_discriminators(schema, graph, "#/$defs/")
    graph["JsonValue"]["x-go-type"] = "json.RawMessage"
    graph["Delta"]["properties"]["event"]["x-go-type"] = "map[string]json.RawMessage"
    # REST readback and stream snapshots/patches share one display item model.
    for name in ("Item", "ContentRef", "ItemKind", "ItemState"):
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
