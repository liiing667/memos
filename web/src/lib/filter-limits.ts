import { getErrorInfo } from "@/lib/error";

/**
 * Mirrors `filter.MaxFilterConditions` in filter/limits.go. The engine is the
 * authoritative enforcement point; this constant lets the editor explain the
 * limit before the user sends a save or search request.
 */
export const MAX_FILTER_CONDITIONS = 100;

export const FILTER_CONDITION_LIMIT_REASON = "FILTER_CONDITION_LIMIT_EXCEEDED";

export interface FilterConditionLimit {
  count: number;
  limit: number;
}

/**
 * Counts boolean predicate leaves in a CEL expression using its logical
 * operators. String and character literals are skipped so repeated `&&` / `||`
 * text inside a quoted value does not count. A valid binary expression with
 * N predicates has N - 1 logical operators.
 */
export function countCelConditions(expression: string): number {
  const trimmed = expression.trim();
  if (trimmed === "") return 0;

  let logicalOperators = 0;
  let quoted: '"' | "'" | undefined;
  let escaped = false;

  for (let index = 0; index < trimmed.length; index += 1) {
    const character = trimmed[index];

    if (quoted !== undefined) {
      if (escaped) {
        escaped = false;
      } else if (character === "\\") {
        escaped = true;
      } else if (character === quoted) {
        quoted = undefined;
      }
      continue;
    }

    if (character === '"' || character === "'") {
      quoted = character;
      continue;
    }

    const next = trimmed[index + 1];
    if ((character === "&" && next === "&") || (character === "|" && next === "|")) {
      logicalOperators += 1;
      index += 1;
    }
  }

  return logicalOperators + 1;
}

/** Reads the stable condition-limit detail attached by the API service. */
export function getFilterConditionLimit(error: unknown): FilterConditionLimit | undefined {
  const info = getErrorInfo(error);
  if (!info || info.reason !== FILTER_CONDITION_LIMIT_REASON) return undefined;

  const count = Number.parseInt(info.metadata.count ?? "", 10);
  const limit = Number.parseInt(info.metadata.limit ?? "", 10);
  if (!Number.isFinite(count) || !Number.isFinite(limit) || count <= 0 || limit <= 0) return undefined;

  return { count, limit };
}
