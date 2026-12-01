"""Validate the SDK operation projection independently of Go compilation."""

import importlib.util
import json
import re
from collections import Counter
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location("projection", ROOT / "codegen/projection.py")
assert SPEC and SPEC.loader
projection = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(projection)


def inputs() -> tuple[dict, dict]:
    return tuple(json.loads((ROOT / "contract" / file).read_text()) for file in ("openapi.json", "sdk-overlay.json"))


def test_overlay_matches_every_operation_and_generated_dispatch() -> None:
    document, overlay = inputs()
    operations = projection.load_operations(document, overlay)
    assert len(operations) == 433
    callable_ops = {key for key, (entry, _) in operations.items() if not entry["excluded"]}
    assert len(callable_ops) == 429
    assert len(overlay["top_level_resources"]) == 24
    assert Counter(entry.get("pagination") for entry, _ in operations.values()) == {
        "none": 351,
        "cursor": 76,
        "hybrid": 1,
        "ordinal": 1,
        None: 4,
    }
    assert sum(entry.get("retry") == "idempotent_keyed_post" for entry, _ in operations.values()) == 9
    assert sum(entry.get("retry") == "safe_repeat_post" for entry, _ in operations.values()) == 10
    declarations = (ROOT / "resources.gen.go").read_text()
    actual = re.findall(r'operation\{name: "([^"]+)"', declarations)
    assert len(actual) == len(set(actual)) == len(callable_ops)
    assert set(actual) == callable_ops
    assert len(re.findall(r"\) All\(ctx context.Context,", declarations)) == 77
    assert not re.search(r"\) \w+\([^\n]*\bXWorkspaceID\b", declarations)


def test_rejects_missing_operation_and_method_collision() -> None:
    document, overlay = inputs()
    overlay["operations"].pop("update_agent")
    with pytest.raises(ValueError, match="missing or duplicate"):
        projection.load_operations(document, overlay)
    document, overlay = inputs()
    overlay["operations"]["update_agent"]["sdk_method"] = "get"
    with pytest.raises(ValueError, match="method collision"):
        projection.load_operations(document, overlay)
    overlay["operations"]["update_agent"]["sdk_method"] = "revisions"
    with pytest.raises(ValueError, match="field/method collision"):
        projection.load_operations(document, overlay)


def test_dispatch_policy_comes_from_openapi() -> None:
    document, overlay = inputs()
    operations = projection.load_operations(document, overlay)
    submit, _ = operations["submit_message"]
    assert submit["rate_limited"] and submit["success_statuses"] == [200, 201]
    assert operations["cancel_run"][0]["retry"] == "safe_repeat_post"
    for operation in ("start_environment", "upgrade_cloudflare_deployment", "cancel_cloudflare_deployment_upgrade"):
        assert operations[operation][0]["if_match"] == "required"
    assert operations["restore_memory_revision"][0]["if_match"] == "conditional"

    _, cancel = operations["cancel_run"]
    del cancel["x-a13n-safe-repeat"]
    with pytest.raises(ValueError, match="wrong retry policy for cancel_run"):
        projection.load_operations(document, overlay)


def test_wire_uses_unified_models_and_managed_headers() -> None:
    wire = (ROOT / "internal/wire/client.gen.go").read_text()
    public = (ROOT / "models.gen.go").read_text()
    assert "ClientWithResponses" not in wire
    assert "nullable.Nullable" not in wire
    assert "type MessageHistory = []json.RawMessage" in wire
    assert "type AgentConfig = wire.AgentConfig" in public
    assert "type SubmissionReceipt" not in public
    for name in re.findall(r'^    "([\w]+)-Input":', (ROOT / "contract/openapi.json").read_text(), re.M):
        assert f"type {name}Input " not in public
        assert f"type {name}Output " not in public
