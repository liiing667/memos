package filter

import (
	"fmt"
)

// MaxFilterConditions is the largest number of boolean predicate nodes a
// compiled filter may contain. Repeated imported conditions can otherwise form
// a very large SQL expression and push expensive predicates into the database.
//
// Tune this single constant for a deployment's database and hardware. The web
// editor mirrors it in web/src/lib/filter-limits.ts so the limit is explained
// before a request is sent; the engine remains the authoritative check.
const MaxFilterConditions = 100

// ConditionLimitError reports that a parsed filter contains more predicate
// conditions than the configured engine limit.
type ConditionLimitError struct {
	Count int
	Limit int
}

func (e *ConditionLimitError) Error() string {
	return fmt.Sprintf(
		"filter contains %d conditions, which exceeds the maximum of %d; remove repeated conditions or combine compatible values into one list",
		e.Count,
		e.Limit,
	)
}

// CountConditions counts the terminal predicate nodes in a condition tree.
// Logical and NOT nodes only compose predicates and do not add conditions.
// List IN values are one CEL condition; their SQL expansion is bounded by the
// existing expression-size limit and renderer behavior.
func CountConditions(condition Condition) int {
	switch condition := condition.(type) {
	case *LogicalCondition:
		return CountConditions(condition.Left) + CountConditions(condition.Right)
	case *NotCondition:
		return CountConditions(condition.Expr)
	case nil:
		return 0
	default:
		return 1
	}
}

func validateConditionLimit(condition Condition, limit int) error {
	count := CountConditions(condition)
	if count <= limit {
		return nil
	}
	return &ConditionLimitError{Count: count, Limit: limit}
}
