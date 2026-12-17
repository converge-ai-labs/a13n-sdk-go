package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"time"

	a13n "github.com/converge-ai-labs/a13n-sdk-go"
)

func checkDecimal(got, want string, message string) {
	a, ok := new(big.Rat).SetString(got)
	b, valid := new(big.Rat).SetString(want)
	check(ok && valid && a.Cmp(b) == 0, message)
}

func verifyBudgets(ctx context.Context, client *a13n.Client) {
	var raw a13n.RawResponse
	capture := a13n.WithResponseInto(&raw)
	created := must(client.Budgets.Create(ctx, a13n.BudgetCreate{
		Scope: a13n.BudgetScopeWorkspace, Period: a13n.BudgetPeriodMonth, Metric: a13n.BudgetMetricUsd,
		LimitAmount: a13n.BudgetLimitString("25.50"), Mode: a13n.BudgetModeNotify,
	}, capture))
	check(created.ID != "", "created Budget has no ID")
	handle := client.Budgets.Handle(created.ID)
	deleted := false
	defer func() {
		if deleted {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		current, err := handle.Get(cleanup)
		if err == nil {
			err = handle.Delete(cleanup, current.ETag())
		}
		if err != nil && !errors.Is(err, a13n.ErrNotFound) {
			fmt.Fprintln(os.Stderr, "Budget acceptance cleanup:", err)
		}
	}()
	check(raw.StatusCode == http.StatusCreated && raw.ETag() == created.ETag(), "Budget create did not return 201 and its ETag")
	checkDecimal(created.LimitAmount, "25.50", "Budget create did not preserve the decimal limit")
	warning, ok := created.WarningPercent.Get()
	check(ok && warning == 80, "Budget create did not apply the default warning threshold")

	scope := a13n.ListBudgetsParamsScopeWorkspace
	found := false
	for budget, err := range client.Budgets.All(ctx, &a13n.ListBudgetsParams{Scope: &scope}) {
		if err != nil {
			panic(err)
		}
		check(budget.Scope == a13n.BudgetScopeWorkspace, "Budget list did not apply the scope filter")
		found = found || budget.ID == created.ID
	}
	check(found, "created Budget missing from the workspace list")
	read := must(handle.Get(ctx, capture))
	check(read.ID == created.ID && raw.StatusCode == http.StatusOK && raw.ETag() == read.ETag() && read.ETag() == created.ETag(), "Budget GET did not return the created Budget and ETag")
	updated := must(handle.Update(ctx, read.ETag(), a13n.BudgetUpdate{
		LimitAmount: a13n.BudgetLimitNumber(50), WarningPercent: a13n.Null[int](),
	}, capture))
	check(raw.StatusCode == http.StatusOK && raw.ETag() == updated.ETag() && updated.ETag() != read.ETag(), "Budget PATCH did not advance its ETag")
	checkDecimal(updated.LimitAmount, "50", "Budget PATCH did not apply the numeric limit")
	check(updated.WarningPercent.IsNull(), "Budget PATCH did not clear the warning threshold")
	reset := must(handle.Reset(ctx, updated.ETag(), capture))
	lastReset, ok := reset.LastResetAt.Get()
	check(raw.StatusCode == http.StatusOK && raw.ETag() == reset.ETag() && reset.ETag() != updated.ETag() && ok && lastReset.Equal(reset.EffectiveStart), "Budget reset did not return its reset time and new ETag")
	checkDecimal(reset.SpentAmount, "0", "Budget reset did not clear current usage")
	checkStaleETag(handle.Delete(ctx, updated.ETag()), reset.ETag())
	err := handle.Delete(ctx, reset.ETag(), capture)
	mustDelete(err, raw.StatusCode)
	deleted = true
	_, err = handle.Get(ctx)
	check(errors.Is(err, a13n.ErrNotFound), "deleted Budget is still readable")
	fmt.Println("Budget CRUD, decimal and numeric limits, null warning, reset, and stale CAS passed")
}
