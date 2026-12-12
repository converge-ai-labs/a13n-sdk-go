# Desktop control and tool discovery

Resources for desktop control are scoped to an Environment. Attach `client.Environments.Handle(environmentID)` to work with its `DesktopViewer(ctx, body)` method and `DesktopControl` resource. Read `DesktopControl.Get(ctx)` first, and pass the returned control state's `ETag()` to `DesktopControl.Takeover` or `DesktopControl.Handback`. The Environment and Thread versions are separate. A Run continues under the Service execution lifecycle.

Discover toolsets through `client.Agents.Toolsets` and Connection tools through `client.Connections.Handle(connectionID)`. Discovery and definitions follow the same typed list and detail patterns as other resources. Tool declarations come from your Service configuration.
