# Periodic budgets

Use `client.Budgets` to set spending or token limits for a Workspace, Agent, or Service Account. Notify mode stages alerts; block mode refuses new Runs once the enabled policy reaches its limit. Budget mutations require workspace admin access.

```go
var raw a13n.RawResponse
created, err := client.Budgets.Create(ctx, a13n.BudgetCreate{
    Scope:       a13n.BudgetScopeWorkspace,
    Period:      a13n.BudgetPeriodMonth,
    Metric:      a13n.BudgetMetricUsd,
    Mode:        a13n.BudgetModeNotify,
    LimitAmount: a13n.BudgetLimitString("25.50"),
}, a13n.WithResponseInto(&raw))
if err != nil { return err }

budget := client.Budgets.Handle(created.ID)
updated, err := budget.Update(ctx, raw.ETag(), a13n.BudgetUpdate{
    LimitAmount:    a13n.BudgetLimitNumber(50),
    WarningPercent: a13n.Null[int](),
})
if err != nil { return err }
fmt.Println(updated.LimitAmount)
```

Use `BudgetLimitString` for exact decimal input and `BudgetLimitNumber` for a Go numeric value. Both create and update accept either form. Readback amounts are decimal strings.

In `BudgetUpdate`, leave `LimitAmount` at the Go zero value `BudgetLimitAmount{}` to omit it. `BudgetLimitNumber(0)` sends `0`; Service requires a positive limit. Use `Null[int]()` to clear `WarningPercent`, and leave it unset to retain it. To send `false` for `Enabled` or `0` for `ResetHour`, pass a pointer to that value.

Monthly budgets require a reset day. `ResetDay: a13n.Null[int]()` returns HTTP 400 if the period stays monthly. When switching to daily, send `Null[int]()` to clear the reset day or omit the field to apply the daily default (no reset day). When switching to monthly, omit `ResetDay` to use day 1 or supply a specific day.

Use `List` or `All` with `ListBudgetsParams` to filter by scope, agent, or principal. `Get`, `Create`, `Update`, and `Reset` return ETags. Pass the current ETag to `Update`, `Reset`, and `Delete`. `Reset` starts counting usage again without changing the policy schedule. On `ErrPreconditionFailed`, read the current budget before deciding whether to repeat the write.

When a block-mode budget stops admission, `APIStatusError` preserves the `409 conflict` details `kind`, `reason`, and `resets_at`. Subscribe to `budget.warning` or `budget.exceeded` for threshold notifications; see [Realtime and webhooks](realtime-and-webhooks.md).
