import { BinaryWriter } from "@bufbuild/protobuf/wire";
import { Code, ConnectError } from "@connectrpc/connect";
import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import MemoListError from "@/components/PagedMemoList/MemoListError";

vi.mock("@/hooks/useCurrentUser", () => ({ default: () => ({ name: "users/alice" }) }));
vi.mock("@/utils/i18n", () => ({
  useTranslate: () => (key: string, params?: Record<string, number>) => {
    const messages: Record<string, string> = {
      "search.invalid-expression": "Search expression couldn’t be applied",
      "search.filter-too-many-conditions":
        "This filter contains {{count}} conditions, which exceeds the limit of {{limit}}. Remove repeated conditions or combine compatible values into one list.",
      "memo.clear-filters": "Clear filters",
      "search.edit-query": "Edit query",
      "search.clear-query": "Clear query",
    };
    return (messages[key] ?? key).replaceAll("{{count}}", String(params?.count ?? "")).replaceAll("{{limit}}", String(params?.limit ?? ""));
  },
}));

function limitError(): ConnectError {
  const metadata = new BinaryWriter();
  metadata.tag(1, 2).string("count");
  metadata.tag(2, 2).string("101");
  const limit = new BinaryWriter();
  limit.tag(1, 2).string("limit");
  limit.tag(2, 2).string("100");
  const info = new BinaryWriter();
  info.tag(1, 2).string("FILTER_CONDITION_LIMIT_EXCEEDED");
  info.tag(2, 2).string("memos.api");
  info.tag(3, 2).bytes(metadata.finish());
  info.tag(3, 2).bytes(limit.finish());

  const error = new ConnectError("invalid filter: too many conditions", Code.InvalidArgument);
  error.details.push({ type: "google.rpc.ErrorInfo", value: info.finish() });
  return error;
}

describe("MemoListError condition limit", () => {
  it("explains the query rejection and offers a way to clear the imported filters", () => {
    const onClearFilters = vi.fn();
    const onClearQuery = vi.fn();
    render(
      <MemoryRouter>
        <MemoListError
          error={limitError()}
          onRetry={vi.fn(async () => undefined)}
          onClearQuery={onClearQuery}
          onClearFilters={onClearFilters}
        />
      </MemoryRouter>,
    );

    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Search expression couldn’t be applied");
    expect(alert).toHaveTextContent("This filter contains 101 conditions, which exceeds the limit of 100.");
    expect(alert).not.toHaveTextContent("invalid filter: too many conditions");

    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(onClearFilters).toHaveBeenCalledOnce();

    fireEvent.click(screen.getByRole("button", { name: "Clear query" }));
    expect(onClearQuery).toHaveBeenCalledOnce();
  });
});
