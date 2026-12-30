"""Keep shared Go types lossless across Service read and write schemas."""

import copy
from collections.abc import Iterator

SCHEMA_REF = "#/components/schemas/"


def objects(value: object, path: str = "") -> Iterator[tuple[str, dict]]:
    if isinstance(value, dict):
        yield path, value
        for key, child in value.items():
            yield from objects(child, f"{path}/{key}")
    elif isinstance(value, list):
        for index, child in enumerate(value):
            yield from objects(child, f"{path}/{index}")


def validate_discriminators(document: dict, schemas: dict, prefix: str) -> None:
    for path, schema in objects(document):
        if "discriminator" not in schema:
            continue
        discriminator = schema["discriminator"]
        mapping = discriminator.get("mapping", {})
        refs = [branch.get("$ref") for branch in schema.get("oneOf", [])]
        if not mapping or len(set(refs)) != len(refs) or set(refs) != set(mapping.values()):
            raise ValueError(f"{path}: discriminator mapping must cover exactly the oneOf branches")
        field = discriminator["propertyName"]
        for ref in sorted(set(mapping.values())):
            if not ref.startswith(prefix) or (target := schemas.get(ref.removeprefix(prefix))) is None:
                raise ValueError(f"{path}: missing discriminator target {ref}")
            prop = target.get("properties", {}).get(field, {})
            declared = set(prop.get("enum", [prop.get("const")]))
            mapped = {key for key, target_ref in mapping.items() if target_ref == ref}
            if declared != mapped:
                raise ValueError(f"{path}: discriminator {field}={sorted(mapped)!r} disagrees with {ref}")


def rewrite_refs(document: dict, renames: dict[str, str]) -> None:
    for _, schema in objects(document):
        if "$ref" in schema:
            schema["$ref"] = renames.get(schema["$ref"], schema["$ref"])
        mapping = schema.get("discriminator", {}).get("mapping", {})
        for key, ref in mapping.items():
            mapping[key] = renames.get(ref, ref)


def drop_known(schema: dict, **keywords: object) -> None:
    for key, value in keywords.items():
        if key in schema and schema[key] == value:
            del schema[key]


def permitted_read_schema(name: str, write_schema: dict, read_schema: dict) -> dict:
    """Explicit allowlist of projection differences. The input shape remains the Go shape.

    Read values fit the wider input union, open string enum, or optional field;
    input-only validation constraints remain enforced by Service. Decimals use the
    lossless string branch in both directions (never binary floating point).
    """
    schema = copy.deepcopy(write_schema)
    properties = schema.get("properties", {})
    if name == "BrowserBindingInput":
        choices = schema.get("anyOf", [])
        if choices == [
            {"maxLength": 41, "pattern": "^[a-z][a-z0-9]{1,7}_[0-9a-f]{20,32}$", "type": "string"},
            {"$ref": SCHEMA_REF + "BrowserBinding"},
        ]:
            schema.pop("anyOf")
            schema.update(choices[1])
    elif name == "DynamicSubagents":
        field = properties["allowed_models"]
        drop_known(field, default=[], maxItems=128, uniqueItems=True)
        drop_known(field["items"], pattern="^[a-z0-9][a-z0-9.-]{0,127}$")
    elif name == "EnvironmentPermissionSet":
        drop_known(properties["operations"], default=[], uniqueItems=True)
    elif name in {"HarnessModelCharacteristics", "UrlInputSupport"}:
        field_name, enum = {
            "HarnessModelCharacteristics": ("capabilities", "ModelCapability"),
            "UrlInputSupport": ("video", "VideoUrlType"),
        }[name]
        field = properties[field_name]
        if field.get("items") == {"$ref": SCHEMA_REF + enum}:
            field["items"] = {"type": "string"}
            drop_known(field, uniqueItems=True)
    elif name == "MediaProfileOverride":
        array = {"type": "array", "items": {"type": "string"}}
        unique_array = array | {"uniqueItems": True}
        null = {"type": "null"}
        read_properties = read_schema.get("properties", {})
        for kind in ("audio", "document", "image", "video"):
            field_name = f"supported_{kind}_media_types"
            field = properties[field_name]
            if field.get("anyOf") in ([unique_array, null], [null, unique_array]):
                read_choices = read_properties.get(field_name, {}).get("anyOf")
                if read_choices in ([array, null], [null, array]):
                    field["anyOf"] = read_choices
                else:
                    # Older exports described readback as a non-null array.
                    field.pop("anyOf")
                    field.update(array)
    elif name in {"PriceComponent", "PriceTier", "UsageLimits"}:
        is_limit = name == "UsageLimits"
        field = properties["cost_limit" if is_limit else "price"]
        choices = field.get("anyOf", [])
        number = {"type": "number"} if is_limit else {"type": "number", "minimum": 0}
        tail = [{"type": "null"}] if is_limit else []
        if len(choices) == 2 + len(tail) and choices[0] == number and choices[2:] == tail:
            text = choices[1]
            if (
                text.get("type") == "string"
                and text.keys() <= {"type", "pattern"}
                and isinstance(text.get("pattern", ""), str)
            ):
                if is_limit:
                    field["anyOf"] = [text, *tail]
                else:
                    field.pop("anyOf")
                    field.update(text)
    elif name == "RunConfigurationInput":
        allow_duplicate_hosts(schema)
    return schema


def allow_duplicate_hosts(schema: dict) -> None:
    for branch in schema["properties"]["allowed_hosts"]["anyOf"]:
        if branch.get("type") == "array":
            drop_known(branch, uniqueItems=True)


def normalize_directions(document: dict) -> None:
    schemas = document["components"]["schemas"]
    pairs: set[str] = set()
    for name in schemas:
        if not name.endswith(("-Input", "-Output")):
            continue
        bare = name.rsplit("-", 1)[0]
        if bare in schemas or not {f"{bare}-Input", f"{bare}-Output"} <= schemas.keys():
            raise ValueError(f"{bare}: expected a complete, unambiguous directional schema pair")
        pairs.add(bare)
    renames = {
        SCHEMA_REF + f"{bare}-{direction}": SCHEMA_REF + bare for bare in pairs for direction in ("Input", "Output")
    }
    rewrite_refs(document, renames)
    for bare in sorted(pairs):
        write_schema, read_schema = schemas.pop(f"{bare}-Input"), schemas.pop(f"{bare}-Output")
        if write_schema != read_schema and permitted_read_schema(bare, write_schema, read_schema) != read_schema:
            raise ValueError(f"{bare}: unexpected Input/Output schema drift")
        schemas[bare] = write_schema


def validate_split_run_refs(document: dict, *, http: bool) -> None:
    """Check submitted, echoed and accepted references before erasing their distinctions."""
    options = {"RunView": "RunOptions"}
    configurations = {"RunOptions": "RunConfiguration"}
    if http:
        for name in (
            "EntryUpdate",
            "Fork",
            "Message",
            "NewThread",
            "RealtimeSessionCreate",
            "ScheduleInvocation-Input",
        ):
            options[name] = "RunOptionsInput-Input"
        for name in ("EntryView", "ScheduleInvocation-Output"):
            options[name] = "RunOptionsInput-Output"
        for direction in ("Input", "Output"):
            configurations[f"RunOptionsInput-{direction}"] = f"RunConfigurationInput-{direction}"
    else:
        options["EntryView"] = "RunOptionsInput"
        configurations["RunOptionsInput"] = "RunConfigurationInput"

    prefix = SCHEMA_REF.removeprefix("#")
    expected = {f"{prefix}{name}/properties/options": SCHEMA_REF + target for name, target in options.items()}
    expected.update(
        {
            f"{prefix}{name}/properties/configuration/anyOf/0": SCHEMA_REF + target
            for name, target in configurations.items()
        }
    )
    targets = set(expected.values())
    actual = {path: ref for path, schema in objects(document) if (ref := schema.get("$ref")) in targets}
    for path in sorted(expected.keys() | actual.keys()):
        want, got = expected.get(path), actual.get(path)
        if want != got:
            raise ValueError(f"unexpected split Run model reference at {path}: expected {want!r}, got {got!r}")


def normalize_split_run_models(document: dict, *, http: bool) -> None:
    """Project submitted options and accepted snapshots to the existing Go types."""
    validate_split_run_refs(document, http=http)
    if http:
        normalize_directions(document)
    graph = document["components"]["schemas"]
    names = ("RunConfiguration", "RunOptions")
    rewrite_refs(document, {SCHEMA_REF + name + "Input": SCHEMA_REF + name for name in names})
    for name in names:
        read = graph[name]
        write = graph.pop(name + "Input")
        expected_read = copy.deepcopy(write)
        expected_read["title"] = write["title"] = name
        expected_read["description"] = read["description"]
        if name == "RunConfiguration":
            allow_duplicate_hosts(expected_read)
            fields = expected_read["properties"]
            access = fields["private_network_access"]
            access_type = {"$ref": SCHEMA_REF + "PrivateNetworkAccess"}
            # The Session schema describes defaults explicitly; OpenAPI omits null defaults.
            drop_known(access, default=None)
            if access != {"anyOf": [access_type, {"type": "null"}]}:
                raise ValueError("RunConfiguration: unexpected private network access input schema")
            fields["private_network_access"] = access_type | {"default": "deny"}
        if expected_read != read:
            raise ValueError(f"{name}: unexpected submitted/accepted schema drift")
        graph[name] = write


def normalize_property_choices(document: dict) -> None:
    """Keep object fields flat when oneOf only constrains their presence.

    The upstream contract remains unchanged; Service validates these constraints.
    """
    for _, schema in objects(document):
        if schema.get("type") != "object" or "discriminator" in schema:
            continue
        properties = schema.get("properties", {})
        choices = schema.get("oneOf", [])
        if choices and all(
            isinstance(branch, dict)
            and branch.keys() == {"required"}
            and branch["required"]
            and set(branch["required"]) <= properties.keys()
            for branch in choices
        ):
            del schema["oneOf"]
