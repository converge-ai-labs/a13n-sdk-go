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
        if schema.get(key) == value:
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
    elif name == "RunConfiguration":
        field = properties["allowed_hosts"]
        for branch in field["anyOf"]:
            if branch.get("type") == "array":
                drop_known(branch, uniqueItems=True)
    return schema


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
