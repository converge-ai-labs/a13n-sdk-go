package a13n

import "github.com/converge-ai-labs/a13n-sdk-go/internal/jsonunion"

// BudgetLimitNumber sets the budget limit as a JSON number. Use
// BudgetLimitString to preserve an exact decimal without float64 conversion.
func BudgetLimitNumber(value float64) BudgetLimitAmount { return jsonunion.Number(value) }

// BudgetLimitString sets the budget limit as a JSON decimal string.
func BudgetLimitString(value string) BudgetLimitAmount { return jsonunion.DecimalString(value) }

// ToolPrefixName supplies a custom tool prefix.
func ToolPrefixName(value string) ToolPrefix { return jsonunion.PrefixName(value) }

// ToolPrefixEnabled controls whether Service derives its default tool prefix.
func ToolPrefixEnabled(value bool) ToolPrefix { return jsonunion.PrefixEnabled(value) }
