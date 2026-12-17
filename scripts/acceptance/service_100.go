package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func verifyScheduleArchive(ctx context.Context, client *a13n.Client, run *a13n.Run) {
	var rule a13n.ScheduleRule
	if err := rule.FromOnceSchedule(a13n.OnceSchedule{
		Type: a13n.OnceScheduleTypeOnce, RunAt: time.Now().Add(time.Hour),
	}); err != nil {
		panic(err)
	}
	part := must(a13n.TextPart("Schedule must remain paused until archived").AsInputPart())
	paused := a13n.ScheduleCreateStatePaused
	// Paused Schedules persist the typed Run options without allocating an
	// environment or requiring a container provider in this acceptance fixture.
	const templateID = "tpl_0123456789abcdef0123"
	const environmentID = "env_0123456789abcdef0123"
	fresh := must(a13n.NewFreshRunEnvironment(templateID))
	existing := must(a13n.NewExistingRunEnvironment(environmentID))
	none := must(a13n.NewNoPrimaryEnvironment())
	for _, selection := range []struct {
		mode string
		env  a13n.RunEnvironment
	}{
		{"fresh", fresh}, {"existing", existing}, {"none", none},
	} {
		created := must(client.Schedules.Create(ctx, a13n.ScheduleCreate{
			Name:     fmt.Sprintf("go-sdk-archive-%d", time.Now().UnixNano()),
			State:    &paused,
			Schedule: rule,
			Target:   &a13n.ScheduleTarget{SessionID: a13n.Some(run.SessionID)},
			Invocation: a13n.ScheduleInvocation{
				AgentID: required("A13N_AGENT"), Payload: a13n.MessagePayload{Content: []a13n.Part{part}},
				Options: &a13n.RunOptions{Environment: a13n.Some(selection.env)},
			},
		}))
		check(created.State == a13n.ScheduleStatePaused, "Schedule was not created paused")
		var raw a13n.RawResponse
		handle := client.Schedules.Handle(created.ID)
		archived := must(handle.Archive(ctx, created.ETag(), a13n.WithResponseInto(&raw)))
		check(archived.ID == created.ID && archived.State == a13n.ScheduleStateArchived && archived.ETag() != created.ETag() && raw.StatusCode == 200 && raw.ETag() == archived.ETag(), "schedule archival did not return the archived Schedule and its new ETag")
		readback := must(handle.Get(ctx, a13n.WithResponseInto(&raw)))
		check(readback.State == a13n.ScheduleStateArchived && raw.ETag() == readback.ETag(), "schedule archival did not persist")
		check(readback.Invocation.Options != nil, "readback omitted Run options")
		environment, ok := readback.Invocation.Options.Environment.Get()
		check(ok && must(environment.Discriminator()) == selection.mode, "readback changed Run environment mode")
		switch branch := must(environment.ValueByDiscriminator()).(type) {
		case a13n.FreshRunEnvironment:
			check(branch.TemplateID == templateID, "fresh environment lost template ID")
		case a13n.ExistingRunEnvironment:
			check(branch.EnvironmentID == environmentID, "existing environment lost environment ID")
		case a13n.NoPrimaryEnvironment:
			check(selection.mode == "none", "wrong concrete Run environment")
		default:
			panic("unknown concrete Run environment")
		}
	}
	fmt.Println("Run environment variants, Schedule archival, and ETag readback passed")
}

// The Service validates the URL without connecting to it. This journey only
// creates, archives, and lists connection metadata.
const archiveConnectionURL = "https://acceptance.example/mcp"

func verifyConnectionArchive(ctx context.Context, client *a13n.Client) {
	var config a13n.ConnectionConfig
	prefix := a13n.ToolPrefixEnabled(false)
	if err := config.FromMCPConfig(a13n.MCPConfig{URL: archiveConnectionURL, ToolPrefix: &prefix}); err != nil {
		panic(err)
	}
	var raw a13n.RawResponse
	capture := a13n.WithResponseInto(&raw)
	auth := a13n.ConnectionAuthNone
	created := must(client.Connections.Create(ctx, a13n.ConnectionCreate{
		Type: "mcp", Name: fmt.Sprintf("go-sdk-archive-%d", time.Now().UnixNano()), Auth: &auth, Config: config,
	}, capture))
	check(created.ID != "" && !created.Archived && raw.ETag() == created.ETag(), "expected a new unarchived Connection and ETag")

	verifyDiscoverySource(ctx, client, created.ID)

	archive := true
	updated := must(client.Connections.Handle(created.ID).Update(ctx, created.ETag(), a13n.ConnectionUpdate{Archived: &archive}, capture))
	check(updated.ID == created.ID && updated.Archived && updated.ETag() != created.ETag() && raw.ETag() == updated.ETag(), "Connection archival did not advance the ETag")

	archiveView := a13n.ListConnectionsParamsArchiveViewArchived
	found := false
	for item, err := range client.Connections.All(ctx, &a13n.ListConnectionsParams{ArchiveView: &archiveView}) {
		if err != nil {
			panic(err)
		}
		check(item.Archived, "archived Connection list included an active Connection")
		found = found || item.ID == created.ID
	}
	check(found, "archive_view=archived omitted the archived Connection")
	for item, err := range client.Connections.All(ctx, nil) {
		if err != nil {
			panic(err)
		}
		check(item.ID != created.ID, "default Connection list included the archived Connection")
	}
	fmt.Println("Connection archival and archive view passed")
}

func verifyReadContracts(ctx context.Context, client *a13n.Client, run *a13n.Run) {
	agentID := required("A13N_AGENT")
	sessions := []string{run.SessionID}
	summary := must(client.Runs.Summarize(ctx, &a13n.SummarizeRunsParams{
		SealedAfter: time.Now().Add(-5 * time.Minute), AgentID: &agentID, SessionIds: &sessions,
	}))
	check(summary.Completed != nil && *summary.Completed > 0, "Run summary omitted completed runs in the active Session")

	var raw a13n.RawResponse
	bindings := must(client.Threads.Handle(run.ThreadID).Browsers.Get(ctx, a13n.WithResponseInto(&raw)))
	check(bindings.Items != nil && raw.ETag() != "", "Thread browser bindings omitted items or Thread ETag")

	includePricing := true
	models := must(client.Models.List(ctx, &a13n.ListModelsParams{IncludePricingStatus: &includePricing}))
	check(len(models.Items) > 0, "seeded workspace has no Models")
	key := models.Items[0].Key
	statusByKey, ok := models.PricingStatusByKey.Get()
	check(ok, "Model list omitted requested pricing status")
	pricing := must(client.Models.Handle(key).Pricing(ctx))
	check(pricing.Status != "" && pricing.Status == statusByKey[key], "Model pricing disagrees with collection status")
	if pricing.Status == a13n.PricingStatusPriced {
		check(pricing.EffectivePricing.IsSet() && !pricing.EffectivePricing.IsNull() && !pricing.Source.IsNull(), "priced Model omitted its pricing or source")
	} else {
		check(pricing.EffectivePricing.IsNull() && pricing.Source.IsNull(), "unpriced Model returned a rate or source")
	}
	fmt.Println("Run summary, Thread browsers, and Model pricing passed")
}

func verifyDiscoverySource(ctx context.Context, client *a13n.Client, id string) {
	ids := []string{id}
	catalog := must(client.Agents.Toolsets.List(ctx, &a13n.ListToolsetsParams{ConnectionIds: &ids}))
	for _, source := range catalog.DiscoverySources {
		if source.ID != id {
			continue
		}
		prefix, present := source.DefaultToolPrefix.Get()
		enabled, isBool := prefix.AsBool()
		group, hasGroup := source.GroupName.Get()
		check(present && isBool && !enabled, "discovery source did not preserve tool_prefix=false")
		check(hasGroup && source.FallbackGroupName != nil && *source.FallbackGroupName == group && strings.HasPrefix(group, "conn-"), "discovery source omitted the raw-name fallback group")
		fmt.Println("Toolset discovery, explicit false prefix, and fallback group passed")
		return
	}
	panic("Toolset catalog omitted requested Connection discovery source")
}

func verifyModelCatalog(ctx context.Context, client *a13n.Client, offline bool) {
	limit := 1
	catalog := must(client.Models.Catalog.List(ctx, &a13n.GetModelCatalogParams{Limit: &limit}))
	// Service can report an unavailable public catalog when external data is
	// offline. Validate the envelope regardless and decode any returned item.
	check(catalog.Status != nil && *catalog.Status != "" && catalog.Items != nil && len(catalog.Items) <= limit, "invalid Model catalog envelope")
	if offline {
		check(len(catalog.Items) == 1, "fixture Model catalog row missing")
	}
	for _, item := range catalog.Items {
		model := must(item.AsCatalogModel())
		check(model.Ref.Model != "" && model.Ref.Provider != "", "invalid detailed Model catalog row")
		policy := model.Characteristics.AudioInput
		if offline {
			check(policy != nil && policy.MaxAudioBytes != nil && *policy.MaxAudioBytes == 4096, "fixture audio input policy did not decode")
		} else if policy != nil && policy.MaxAudioBytes != nil {
			check(*policy.MaxAudioBytes > 0, "invalid audio input limit in Model catalog")
		}
	}
	fmt.Println("Model catalog listing and audio policy decoding passed")
}
