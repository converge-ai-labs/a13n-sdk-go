# Desktop control and tool discovery

Resources for desktop control are scoped to an Environment. Attach `client.Environments.Handle(environmentID)` to work with its `DesktopViewer(ctx, body)` method and `DesktopControl` resource. Read `DesktopControl.Get(ctx)` first, and pass the returned control state's `ETag()` to `DesktopControl.Takeover` or `DesktopControl.Handback`. The Environment and Thread versions are separate. A Run continues under the Service execution lifecycle.

Discover toolsets through `client.Agents.Toolsets` and Connection tools through `client.Connections.Handle(connectionID)`. Discovery and definitions follow the same typed list and detail patterns as other resources. Tool declarations come from your Service configuration.

## Tool prefixes in Service 0.23.0

Service 0.23.0 derives a default prefix for MCP configurations and Service Connections when `tool_prefix` is omitted or `true`. If your integration depends on the original unprefixed tool names, opt out explicitly before upgrading:

```go
rawNames := a13n.ToolPrefixEnabled(false)
config := a13n.MCPConfig{URL: serverURL, ToolPrefix: &rawNames}
```

`ConnectorConfig.ToolPrefix` uses the same convention. Use `a13n.ToolPrefixName("github")` for an explicit prefix. `ConnectionSelection.ToolPrefix` accepts `Some(ToolPrefixName("github"))`, `Some(ToolPrefixEnabled(false))`, or `Some(ToolPrefixEnabled(true))` to resolve the Connection default. Omission and explicit `Null[ToolPrefix]()` also let Service resolve the default. On readback, `ToolPrefixExplicit` identifies an explicit string override when present; preserve it when copying a stored selection.

Pass `ListToolsetsParams.ConnectionIds` to `client.Agents.Toolsets.List` to read metadata for those Connections. `DiscoverySource.DefaultToolPrefix` carries a resolved string or explicit `false` when prefixing is disabled. `FallbackGroupName` is the stable group for raw tool names. For automatic discovery, use `ToolSearchGroup.PlatformGroups` to select specific Service-owned groups such as `a13n.PlatformGroupModels` or `a13n.PlatformGroupSchedules`. The same group names appear in Session Stream configuration.
