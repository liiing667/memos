package filter

import (
	"context"
	stderrors "errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func repeatedConditionExpression(predicate string, count int) string {
	conditions := make([]string, count)
	for i := range conditions {
		conditions[i] = predicate
	}
	return strings.Join(conditions, " || ")
}

func TestCompileEnforcesConditionCountLimit(t *testing.T) {
	t.Parallel()

	engine, err := NewEngine(NewSchema())
	require.NoError(t, err)

	atLimit := repeatedConditionExpression("pinned", MaxFilterConditions)
	program, err := engine.Compile(context.Background(), atLimit)
	require.NoError(t, err)
	require.Equal(t, MaxFilterConditions, CountConditions(program.ConditionTree()))

	overLimit := repeatedConditionExpression("pinned", MaxFilterConditions+1)
	_, err = engine.Compile(context.Background(), overLimit)
	require.Error(t, err)

	var limitErr *ConditionLimitError
	require.True(t, stderrors.As(err, &limitErr))
	require.Equal(t, MaxFilterConditions+1, limitErr.Count)
	require.Equal(t, MaxFilterConditions, limitErr.Limit)
	require.Contains(t, err.Error(), "exceeds the maximum of 100")

	// The attachment schema uses the same engine guard before its queries run.
	attachmentEngine, err := NewEngine(NewAttachmentSchema())
	require.NoError(t, err)
	attachmentOverLimit := repeatedConditionExpression(`filename.contains("a")`, MaxFilterConditions+1)
	_, err = attachmentEngine.Compile(context.Background(), attachmentOverLimit)
	require.ErrorAs(t, err, &limitErr)
}

func TestCountConditionsCountsPredicatesNotComposers(t *testing.T) {
	t.Parallel()

	condition := &LogicalCondition{
		Operator: LogicalAnd,
		Left:     &FieldPredicateCondition{Field: "has_link"},
		Right: &NotCondition{
			Expr: &ComparisonCondition{
				Left:     &FieldRef{Name: "has_code"},
				Operator: CompareEq,
				Right:    &LiteralValue{Value: true},
			},
		},
	}

	require.Equal(t, 2, CountConditions(condition))
	require.Equal(t, 0, CountConditions(nil))
}

func TestShortCombinedFiltersKeepSemantics(t *testing.T) {
	t.Parallel()

	engine, err := NewEngine(NewSchema())
	require.NoError(t, err)

	program, err := engine.CompileToStatement(context.Background(), "has_link || has_code", RenderOptions{Dialect: DialectSQLite})
	require.NoError(t, err)
	require.Contains(t, program.SQL, "OR")
	require.Contains(t, program.SQL, "hasLink")
	require.Contains(t, program.SQL, "hasCode")
}
