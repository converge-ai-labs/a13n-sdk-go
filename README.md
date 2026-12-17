# a13n Service Go SDK

The Go SDK runs Agents, follows conversations, and manages resources on a13n Service. It requires Go 1.25+. Integration tests run against Service 0.23.0, and the [contract snapshot](contract/source.json) records the source of the SDK bindings. The contract contains **468 operations**: the SDK exposes **464 callable operations** on 25 resource groups and two health methods. Four inbound webhook and OIDC protocol routes belong to Service.

## Quickstart

Set `A13N_SDK_VERSION` to the SDK release tag for your Service deployment. Then install the module and set the Service origin, workspace API key, and an existing Agent ID:

```sh
go get github.com/converge-ai-labs/a13n-sdk-go@"$A13N_SDK_VERSION"
export A13N_SERVICE_URL=https://service.example.com
export A13N_API_KEY=your-workspace-api-key
export A13N_AGENT=your-agent-id
```

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"

    a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func main() {
    client, err := a13n.NewClient()
    if err != nil { log.Fatal(err) }
    run, err := client.Agents.Handle(os.Getenv("A13N_AGENT")).Run(context.Background(), a13n.Text("Say hello"))
    if err != nil { log.Fatal(err) }
    text, _ := run.Text()
    fmt.Println(run.Status, text)
}
```

A sealed Run is data: check `run.Status` for `completed`, `waiting`, `failed`, or `cancelled`. Use `DecodeOutput[T](run)` for structured output.

## Choose a workflow

| Goal                                     | API                                                                                               |
| ---------------------------------------- | ------------------------------------------------------------------------------------------------- |
| Send input and read the result           | `agent.Run(ctx, input)`                                                                           |
| Show live text or AG-UI events           | `agent.Stream(ctx, input)`; consume `TextStream()` or `Events()`, then call `Result(ctx)`         |
| Queue input and recover across processes | `agent.Submit(ctx, input)`; save `ThreadID()` and `ID()`, then use the entry handle’s `Wait(ctx)` |
| Continue a Thread                        | `chat := agent.Chat(threadID)`; then `chat.Run(ctx, input)`                                       |
| Execute registered local tools           | `agent.RunTools(ctx, input, options)`                                                             |
| Follow the state of an entire Session    | `client.Sessions.Handle(id).Stream(ctx)`                                                          |
| Send or receive realtime PCM             | `client.Realtime.CreateSession(ctx, body)` then `Connect(ctx, ticket)`                            |
| List resources                           | `client.Agents.List(ctx, params)` for one page; `client.Agents.All(ctx, params)` for iteration    |
| Inspect HTTP evidence                    | Pass `a13n.WithResponseInto(&raw)` and use `raw.ETag()` for a returned entity tag                 |

For live display, apply `ApplyItemPatch` to items from the Session snapshot and subsequent deltas. Use `Handle(id)` to bind an ID without I/O. Every operation and wait accepts a caller context. The root package contains resource types, request models, and helpers; the `webhooks` package verifies Standard Webhooks signatures independently.

Service 0.23.0 adds [periodic budgets](docs/budgets.md), changes [default MCP and Connection tool prefixes](docs/desktop-and-tool-discovery.md#tool-prefixes-in-service-0230), and delivers [desktop overlays in realtime](docs/realtime-and-webhooks.md).

Read the [application guide](docs/README.md) for authentication, streaming, concurrency, and recovery. See [Contributing](CONTRIBUTING.md) for generation and isolated-module validation.
