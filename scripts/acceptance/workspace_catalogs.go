package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func verifyWorkspaceCatalogs(ctx context.Context, key, cookie, scoped *a13n.Client) {
	var raw a13n.RawResponse
	capture := a13n.WithResponseInto(&raw)
	// Bound catalog listing size independently of Service's provider set.
	limit := 1
	params := &a13n.GetModelCatalogParams{Limit: &limit}
	_, err := cookie.Providers.Types.Handle("model").List(ctx, capture)
	check(errors.Is(err, a13n.ErrBadRequest) && raw.StatusCode == 400, "provider types accepted a cookie without workspace scope")
	_, err = cookie.Models.Catalog.List(ctx, params, capture)
	check(errors.Is(err, a13n.ErrBadRequest) && raw.StatusCode == 400, "model catalog accepted a cookie without workspace scope")
	for _, client := range []*a13n.Client{scoped, key} {
		types := must(client.Providers.Types.Handle("model").List(ctx, capture))
		check(raw.StatusCode == 200 && len(types.Items) > 0, "workspace provider types did not return model types")
		must(client.Models.Catalog.List(ctx, params, capture))
		check(raw.StatusCode == 200, "workspace model catalog did not succeed")
	}
	fmt.Println("workspace provider types and model catalog passed for cookie and API-key clients")
}

func verifyAppProviders(ctx context.Context, client *a13n.Client, workspaceID string, offline bool) {
	workspace := must(client.Workspaces.Handle(workspaceID).Get(ctx))
	check(workspace.OrganizationID != "", "workspace omitted organization ID")
	var raw a13n.RawResponse
	apps := must(client.Organizations.Handle(workspace.OrganizationID).AppPlugins.List(ctx, a13n.WithResponseInto(&raw)))
	check(apps.Items != nil && raw.ETag() == apps.ETag(), "App Plugin response omitted Items or ETag")
	for _, app := range apps.Items {
		check(app.ProviderTypes != nil, "App omitted provider_types")
		for _, ref := range app.ProviderTypes {
			check(ref.Kind != "" && ref.Type != "", "App provider reference omitted kind or type")
		}
	}
	if offline {
		check(len(apps.Items) == 1 && len(apps.Items[0].ProviderTypes) == 1, "fixture App did not carry one provider reference")
		ref := apps.Items[0].ProviderTypes[0]
		check(ref.Kind == "model" && ref.Type == "fixture-provider", "App provider_types did not decode")
	}
	fmt.Println("App Plugin provider types and ETag readback passed")
}

const availableSkill = "sdk-available"
const accessedSkill = "sdk-accessed"

func verifyTraceFilters(ctx context.Context, client *a13n.Client) {
	available, accessed := availableSkill, accessedSkill
	end := time.Now().UTC()
	start := end.Add(-time.Minute)
	list := a13n.ListTracesParams{SkillAvailable: &available, SkillAccessed: &accessed}
	search := a13n.SearchTracesParams{StartedAfter: start, StartedBefore: end, SkillAvailable: &available, SkillAccessed: &accessed}
	backend := must(client.Traces.Backend.Get(ctx))
	_, configured := backend.Type.Get()
	for _, call := range []func() error{
		func() error { _, err := client.Traces.List(ctx, &list); return err },
		func() error { _, err := client.Traces.Search.List(ctx, &search); return err },
	} {
		err := call()
		if configured {
			check(err == nil, fmt.Sprintf("valid Skill filters failed: %v", err))
		} else {
			var status *a13n.APIStatusError
			check(errors.As(err, &status) && status.StatusCode == http.StatusServiceUnavailable && status.Code == "unavailable" && string(status.Details["dependency"]) == `"trace"`, "unexpected response without a trace backend")
		}
		// Service's query validator runs before backend discovery. Each
		// malformed filter must name its own field, proving transport even
		// when the disposable profile has no trace backend configured.
		for _, invalid := range []struct {
			name  string
			value *string
		}{
			{"skill_available", &available}, {"skill_accessed", &accessed},
		} {
			previous := *invalid.value
			*invalid.value = strings.Repeat("x", 257)
			err := call()
			*invalid.value = previous
			var status *a13n.APIStatusError
			check(errors.As(err, &status) && status.StatusCode == 400, "Service did not validate "+invalid.name)
			found := false
			for _, issue := range status.FieldIssues() {
				found = found || issue.Field == invalid.name || strings.HasSuffix(issue.Field, "."+invalid.name)
			}
			check(found, "Service did not identify invalid filter "+invalid.name)
		}
	}
	fmt.Println("list and search trace Skill filters passed")
}

const fixtureWorkspace = "fixture-workspace"

func serveWorkspaceFixture(w http.ResponseWriter, r *http.Request, write func(int, any)) bool {
	fail := func(status int, code string) {
		write(status, map[string]any{"error": map[string]string{"code": code}})
	}
	cookie, err := r.Cookie("a13n_session")
	session := err == nil && cookie.Value == "fixture-cookie" && r.Header.Get("Authorization") == ""
	if r.URL.Path == "/api/v1/auth/login" && r.Method == "POST" {
		var login a13n.LoginInput
		if json.NewDecoder(r.Body).Decode(&login) != nil || login.Email != "fixture@example.invalid" || login.Password == nil || *login.Password != "placeholder" {
			fail(400, "invalid_argument")
			return true
		}
		http.SetCookie(w, &http.Cookie{Name: "a13n_session", Value: "fixture-cookie", Path: "/"})
		write(200, a13n.LoginOutput{CSRFToken: "fixture-csrf"})
		return true
	}
	workspace := r.Header.Get("X-Workspace-ID")
	switch r.URL.Path {
	case "/api/v1/provider-types/model", "/api/v1/model-catalog":
		switch {
		case session && workspace == "":
			fail(400, "invalid_argument")
		case session && workspace == fixtureWorkspace, r.Header.Get("Authorization") == "Bearer fixture-key" && workspace == "" && cookie == nil:
			if strings.Contains(r.URL.Path, "provider-types") {
				write(200, map[string]any{"items": []any{map[string]string{"type": "fixture-provider"}}})
			} else {
				write(200, map[string]any{"items": []any{}, "next_cursor": nil})
			}
		default:
			fail(401, "unauthenticated")
		}
	case "/api/v1/agents/agent":
		if !session || workspace != fixtureWorkspace {
			return false
		}
		write(200, map[string]string{"id": "agent"})
	case "/api/v1/auth/session":
		if !session || workspace != "" {
			fail(401, "unauthenticated")
		} else {
			write(200, a13n.SessionProfile{CSRFToken: "fixture-csrf"})
		}
	case "/api/v1/auth/logout":
		if !session || workspace != "" || r.Header.Get("X-CSRF-Token") != "fixture-csrf" {
			fail(401, "unauthenticated")
		} else {
			write(200, map[string]any{})
		}
	case "/api/v1/workspaces/" + fixtureWorkspace:
		if !session {
			fail(401, "unauthenticated")
		} else {
			write(200, map[string]string{"id": fixtureWorkspace, "organization_id": "fixture-org"})
		}
	case "/api/v1/organizations/fixture-org/app-plugins":
		if !session || workspace != "" {
			fail(401, "unauthenticated")
		} else {
			w.Header().Set("ETag", `"fixture-org:7"`)
			write(200, map[string]any{"id": "fixture-org", "version": 7, "items": []any{map[string]any{
				"app_id": "fixture-app", "provider_types": []any{map[string]string{"kind": "model", "type": "fixture-provider"}},
			}}})
		}
	default:
		return false
	}
	return true
}

func serveTraceFixture(r *http.Request, write func(int, any)) bool {
	switch r.URL.Path {
	case "/api/v1/trace-backend":
		write(200, map[string]any{"type": nil, "queryable_since": nil})
	case "/api/v1/traces", "/api/v1/traces/search":
		query := r.URL.Query()
		var fields []map[string]string
		for key, want := range map[string]string{"skill_available": availableSkill, "skill_accessed": accessedSkill} {
			if actual := query.Get(key); len(actual) > 256 {
				fields = append(fields, map[string]string{"field": "query." + key, "reason": "string_too_long"})
			} else if actual != want {
				// A missing or wrong filter must not accidentally pass the
				// Service request-validation branch of the acceptance test.
				write(404, map[string]any{"error": map[string]string{"code": "not_found"}})
				return true
			}
		}
		if len(fields) != 0 {
			write(400, map[string]any{"error": map[string]any{"code": "invalid_argument", "details": map[string]any{"fields": fields}}})
		} else {
			write(http.StatusServiceUnavailable, map[string]any{"error": map[string]any{"code": "unavailable", "details": map[string]string{"dependency": "trace"}}})
		}
	default:
		return false
	}
	return true
}
