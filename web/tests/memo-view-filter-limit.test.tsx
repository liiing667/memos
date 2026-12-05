import { BinaryWriter } from "@bufbuild/protobuf/wire";
import { Code, ConnectError } from "@connectrpc/connect";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import MemoViews from "@/pages/MemoViews";

const mocks = vi.hoisted(() => ({ create: vi.fn(), update: vi.fn() }));

vi.mock("@/connect", () => ({ userServiceClient: { createMemoView: mocks.create, updateMemoView: mocks.update } }));
vi.mock("@/hooks/useCurrentUser", () => ({ default: () => ({ name: "users/steven" }) }));
vi.mock("@/hooks/useUserQueries", () => ({
  useMemoViews: () => ({ data: [], isPending: false, isError: false, refetch: vi.fn() }),
  userKeys: { memoViews: () => ["views"] },
}));
vi.mock("@/contexts/MemoFilterContext", () => ({ useMemoFilterContext: () => ({ setMemoView: vi.fn() }) }));
vi.mock("@/utils/i18n", () => ({ useTranslate: () => (key: string) => key }));

function encodeErrorInfo(): Uint8Array {
  const writer = new BinaryWriter();
  writer.tag(1, 2).string("FILTER_CONDITION_LIMIT_EXCEEDED");
  writer.tag(2, 2).string("memos.api");
  const metadata = new BinaryWriter();
  metadata.tag(1, 2).string("count");
  metadata.tag(2, 2).string("101");
  const limit = new BinaryWriter();
  limit.tag(1, 2).string("limit");
  limit.tag(2, 2).string("100");
  writer.tag(3, 2).bytes(metadata.finish());
  writer.tag(3, 2).bytes(limit.finish());
  return writer.finish();
}

function serverLimitError(): ConnectError {
  const error = new ConnectError("invalid filter: filter contains 101 conditions", Code.InvalidArgument);
  error.details.push({ type: "google.rpc.ErrorInfo", value: encodeErrorInfo() });
  return error;
}

function renderEditor() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[{ pathname: "/views", state: { openCreate: true } }]}>
        <MemoViews />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("memo view filter condition limit", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.create.mockResolvedValue({});
    mocks.update.mockResolvedValue({});
  });

  it("explains the local over-limit count and keeps the editor editable without saving", async () => {
    renderEditor();
    await screen.findByLabelText("common.title");

    fireEvent.change(screen.getByLabelText("common.title"), { target: { value: "Imported subscription" } });
    const filterInput = screen.getByLabelText("common.filter");
    const overLimitFilter = Array.from({ length: 101 }, () => "pinned").join(" || ");
    fireEvent.change(filterInput, { target: { value: overLimitFilter } });

    expect(screen.getByText("common.filter: 101 / 100")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "common.save" }));

    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("search.filter-too-many-conditions"));
    expect(mocks.create).not.toHaveBeenCalled();
    expect(filterInput).toHaveValue(overLimitFilter);

    fireEvent.change(filterInput, { target: { value: "has_link || has_code" } });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the server's condition-limit refusal under the filter field and retains the draft", async () => {
    mocks.create.mockRejectedValueOnce(serverLimitError());
    renderEditor();
    await screen.findByLabelText("common.title");

    fireEvent.change(screen.getByLabelText("common.title"), { target: { value: "Server limit" } });
    const filterInput = screen.getByLabelText("common.filter");
    fireEvent.change(filterInput, { target: { value: "pinned" } });
    fireEvent.click(screen.getByRole("button", { name: "common.save" }));

    await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("alert")).toHaveTextContent("search.filter-too-many-conditions");
    expect(filterInput).toHaveValue("pinned");
    expect(screen.getByRole("button", { name: "common.save" })).toBeEnabled();
  });
});
