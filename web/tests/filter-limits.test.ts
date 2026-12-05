import { BinaryWriter } from "@bufbuild/protobuf/wire";
import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";
import { countCelConditions, FILTER_CONDITION_LIMIT_REASON, getFilterConditionLimit, MAX_FILTER_CONDITIONS } from "@/lib/filter-limits";

function encodeErrorInfo(reason: string, metadata: Record<string, string>): Uint8Array {
  const writer = new BinaryWriter();
  writer.tag(1, 2).string(reason);
  writer.tag(2, 2).string("memos.api");
  for (const [key, value] of Object.entries(metadata)) {
    const entry = new BinaryWriter();
    entry.tag(1, 2).string(key);
    entry.tag(2, 2).string(value);
    writer.tag(3, 2).bytes(entry.finish());
  }
  return writer.finish();
}

const repeatedOr = (count: number): string => Array.from({ length: count }, () => "pinned").join(" || ");

describe("CEL condition counting", () => {
  it("counts predicate leaves in short combined filters", () => {
    expect(countCelConditions("has_link || has_code")).toBe(2);
    expect(countCelConditions("has_task_list && has_incomplete_tasks")).toBe(2);
    expect(countCelConditions('tag in ["work", "personal"]')).toBe(1);
    expect(countCelConditions("!has_location")).toBe(1);
    expect(countCelConditions("")).toBe(0);
  });

  it("counts a long repeated OR subscription at the same boundary as the backend", () => {
    expect(MAX_FILTER_CONDITIONS).toBe(100);
    expect(countCelConditions(repeatedOr(MAX_FILTER_CONDITIONS))).toBe(MAX_FILTER_CONDITIONS);
    expect(countCelConditions(repeatedOr(MAX_FILTER_CONDITIONS + 1))).toBe(MAX_FILTER_CONDITIONS + 1);
  });

  it("ignores logical operator text inside quoted strings", () => {
    const expression = 'content.contains("a && b || c") || pinned';
    expect(countCelConditions(expression)).toBe(2);
  });
});

describe("filter condition limit error", () => {
  it("reads the stable server metadata", () => {
    const error = new ConnectError("invalid filter: too many conditions", Code.InvalidArgument);
    error.details.push({
      type: "google.rpc.ErrorInfo",
      value: encodeErrorInfo(FILTER_CONDITION_LIMIT_REASON, { count: "101", limit: "100" }),
    });

    expect(getFilterConditionLimit(error)).toEqual({ count: 101, limit: 100 });
  });

  it("ignores unrelated and malformed errors", () => {
    expect(getFilterConditionLimit(new ConnectError("bad syntax", Code.InvalidArgument))).toBeUndefined();
    const malformed = new ConnectError("limit", Code.InvalidArgument);
    malformed.details.push({
      type: "google.rpc.ErrorInfo",
      value: encodeErrorInfo(FILTER_CONDITION_LIMIT_REASON, { count: "nope", limit: "100" }),
    });
    expect(getFilterConditionLimit(malformed)).toBeUndefined();
  });
});
