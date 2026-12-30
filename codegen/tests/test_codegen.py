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
    assert len(operations) == 476
    callable_ops = {key for key, (entry, _) in operations.items() if not entry["excluded"]}
    assert len(callable_ops) == 472
    assert set(operations) - callable_ops == {
        "finish_oidc_sign_in",
        "oidc_backchannel_logout",
        "receive_connector_webhook",
        "start_oidc_sign_in",
    }
    assert overlay["schema_merges"] == {}
    assert len(overlay["top_level_resources"]) == 26
    assert Counter(entry.get("pagination") for entry, _ in operations.values()) == {
        "none": 387,
        "cursor": 83,
        "hybrid": 1,
        "ordinal": 1,
        None: 4,
    }
    assert sum(entry.get("retry") == "idempotent_keyed_post" for entry, _ in operations.values()) == 10
    assert sum(entry.get("retry") == "safe_repeat_post" for entry, _ in operations.values()) == 13
    declarations = (ROOT / "resources.gen.go").read_text()
    actual = re.findall(r'operation\{name: "([^"]+)", statuses: \[\]int\{([^}]*)\}, retry: (\w+),', declarations)
    assert len(actual) == len(callable_ops)
    assert {key: (statuses, retry) for key, statuses, retry in actual} == {
        key: (", ".join(map(str, operations[key][0]["success_statuses"])), operations[key][0]["retry"])
        for key in callable_ops
    }
    assert len(re.findall(r"\) All\(ctx context.Context,", declarations)) == 84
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
    assert all(operations[name][0]["workspace_scoped"] for name in ("list_provider_types", "get_model_catalog"))
    assert {key for key, (entry, _) in operations.items() if entry["device_credential"]} == {
        "claim_client_pairing",
        "recognize_client_pairing",
    }

    _, cancel = operations["cancel_run"]
    del cancel["x-a13n-safe-repeat"]
    with pytest.raises(ValueError, match="wrong retry policy for cancel_run"):
        projection.load_operations(document, overlay)


def test_frozen_operation_changes() -> None:
    document, overlay = inputs()
    operations = projection.load_operations(document, overlay)
    assert not operations.keys() & {"bind_browser", "get_binding", "transition_connector_trigger"}

    for name in ("complete_authorization", "session_stream", "thread_stream"):
        entry, action = operations[name]
        assert entry["retry"] == action["x-a13n-retry"] == "none"
    for name in ("cancel_tool_execution", "create_finding", "respond_to_tool_execution"):
        assert operations[name][0]["retry"] == "safe_repeat_post"
    for name, statuses in {
        "create_agent_revision": [200, 201],
        "create_skill_revision": [200, 201],
        "create_upload": [200, 201],
        "create_client_pairing": [201],
        "redeliver": [202],
        "sync_egress_credential": [200],
        "refresh_egress_credential": [202],
    }.items():
        assert operations[name][0]["success_statuses"] == statuses
    for name, resource, command in (
        ("archive_schedule", "schedules/{schedule_id}", "archive"),
        ("retire_asset", "assets/{asset_id}", "retire"),
    ):
        entry, _ = operations[name]
        assert (entry["method"], entry["path"], entry["sdk_method"]) == (
            "POST",
            f"/api/v1/{resource}/{command}",
            command,
        )
        assert entry["if_match"] == "required" and entry["success_statuses"] == [200]
    for name in ("remove_environment_mount", "update_environment_mount"):
        assert operations[name][0]["path"].endswith("/environments/{mount_name}")
    for name in ("take_over_desktop", "return_desktop_control"):
        assert operations[name][1]["x-a13n-if-match"] == {"owner": "desktop_control", "required": True}
    deployments, action = operations["list_cloudflare_deployments"]
    assert deployments["pagination"] == "cursor"
    assert {p["name"] for p in action["parameters"] if p["in"] == "query"} >= {"limit", "cursor"}

    # The dispatch policy is checked against OpenAPI, not accepted from the overlay alone.
    del operations["complete_authorization"][1]["x-a13n-retry"]
    with pytest.raises(ValueError, match="wrong retry policy for complete_authorization"):
        projection.load_operations(document, overlay)


def test_patch_wire_fields_follow_requiredness_and_nullability() -> None:
    document, _ = inputs()
    schemas = document["components"]["schemas"]
    wire = (ROOT / "internal/wire/client.gen.go").read_text()
    wire_structs = dict(re.findall(r"(?ms)^type (\w+) struct \{\n(.*?)^\}", wire))
    fields = re.compile(r'(?m)^\s*\w+\s+([^`]+?)\s+`json:"([^,"]+)(?:,([^"]+))?"`')
    counts: Counter[str] = Counter()
    patch_count = 0
    for path in document["paths"].values():
        if "patch" not in path:
            continue
        patch_count += 1
        schema_name = projection.ref_name(path["patch"]["requestBody"]["content"]["application/json"]["schema"])
        assert schema_name is not None
        schema = schemas[schema_name]
        generated_fields = {key: (typ, tag) for typ, key, tag in fields.findall(wire_structs[schema_name])}
        for key, prop in schema["properties"].items():
            typ, tag = generated_fields[key]
            context = (schema_name, key, typ, tag)
            if key in schema.get("required", []):
                counts["required"] += 1
                assert tag == "", context
            elif any(choice.get("type") == "null" for choice in prop.get("anyOf", [])):
                counts["nullable"] += 1
                assert typ.startswith("opt.Opt[") and tag == "omitzero", context
            else:
                counts["optional_non_null"] += 1
                if (schema_name, key) == ("BudgetUpdate", "limit_amount"):
                    assert (typ, tag) == ("BudgetLimitAmount", "omitzero"), context
                else:
                    assert typ.startswith("*") and tag == "omitempty", context
    assert patch_count == 38
    assert counts == {"required": 5, "nullable": 33, "optional_non_null": 110}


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


def test_budget_operations_match_http_contract() -> None:
    document, overlay = inputs()
    operations = projection.load_operations(document, overlay)
    expected = {
        "list_budgets": (200, "safe_read", "none", "cursor"),
        "create_budget": (201, "none", "none", "none"),
        "get_budget": (200, "safe_read", "none", "none"),
        "update_budget": (200, "none", "required", "none"),
        "delete_budget": (204, "none", "required", "none"),
        "reset_budget": (200, "none", "required", "none"),
    }
    for name, (status, retry, match, pagination) in expected.items():
        entry, action = operations[name]
        assert entry["workspace_scoped"]
        assert entry["success_statuses"] == [status]
        assert (entry["retry"], entry["if_match"], entry["pagination"]) == (retry, match, pagination)
        if name not in {"delete_budget", "list_budgets"}:
            assert "ETag" in action["responses"][str(status)]["headers"]
    _, action = operations["list_budgets"]
    assert {p["name"] for p in action["parameters"] if p["in"] == "query"} == {
        "scope",
        "agent_id",
        "principal_id",
        "limit",
        "cursor",
    }
