import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useMemoActionHandlers } from "@/components/MemoActionMenu/hooks";
import { State } from "@/types/proto/api/common_pb";
import type { Memo } from "@/types/proto/api/memo_service_pb";

const mocks = vi.hoisted(() => ({
  updateMemo: vi.fn(),
  deleteMemo: vi.fn(),
  copy: vi.fn(),
  copyTextToClipboard: vi.fn(),
  toastAdd: vi.fn(),
  showErrorToast: vi.fn(),
}));

vi.mock("copy-to-clipboard", () => ({ default: mocks.copy }));
vi.mock("@/lib/clipboard", () => ({ copyTextToClipboard: mocks.copyTextToClipboard }));

vi.mock("@/hooks/useMemoQueries", () => ({
  memoKeys: {
    comments: (name: string) => ["memos", name, "comments"],
    detail: (name: string) => ["memos", name, "detail"],
  },
  useUpdateMemo: () => ({ mutateAsync: mocks.updateMemo }),
  useDeleteMemo: () => ({ mutateAsync: mocks.deleteMemo }),
}));

vi.mock("@/hooks/useUserQueries", () => ({
  userKeys: { stats: () => ["users", "stats"] },
}));

vi.mock("@/contexts/InstanceContext", () => ({
  useInstance: () => ({ profile: { instanceUrl: "" } }),
}));

vi.mock("@/utils/i18n", () => ({
  useTranslate: () => (key: string) => key,
}));

vi.mock("@/lib/toast", () => ({ toast: { add: mocks.toastAdd, close: vi.fn() }, showErrorToast: mocks.showErrorToast }));

const createMemo = (state: State, parent = "", content = "memo"): Memo =>
  ({
    name: "memos/1",
    creator: "users/alice",
    content,
    state,
    parent,
  }) as Memo;

const renderActions = (state: State, parent = "", parentPage?: string, content?: string) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidateQueries = vi.spyOn(queryClient, "invalidateQueries");
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={["/memos/1"]}>{children}</MemoryRouter>
    </QueryClientProvider>
  );

  const rendered = renderHook(
    () => {
      const location = useLocation();
      const handlers = useMemoActionHandlers({
        memo: createMemo(state, parent, content),
        parentPage,
        setDeleteDialogOpen: vi.fn(),
      });
      return { handlers, pathname: location.pathname, search: location.search };
    },
    { wrapper },
  );
  return { ...rendered, invalidateQueries };
};

describe("Memo detail mutation navigation", () => {
  beforeEach(() => {
    mocks.updateMemo.mockReset().mockResolvedValue(undefined);
    mocks.deleteMemo.mockReset().mockResolvedValue(undefined);
    mocks.copy.mockReset();
    mocks.copyTextToClipboard.mockReset();
    mocks.toastAdd.mockReset();
    mocks.showErrorToast.mockReset();
  });

  it.each([
    [State.NORMAL, "/archived"],
    [State.ARCHIVED, "/"],
  ])("switches a %s memo to its user-level destination", async (state, destination) => {
    const { result } = renderActions(state);

    await act(async () => {
      await result.current.handlers.handleToggleMemoStatusClick();
    });

    await waitFor(() => expect(result.current.pathname).toBe(destination));
  });

  it("returns to the full Space origin after deleting a memo detail", async () => {
    const origin = "/spaces/product/calendar/2026/09/06?filter=tagSearch%3Awork";
    const { result } = renderActions(State.NORMAL, "", origin);
    await act(() => result.current.handlers.confirmDeleteMemo());
    expect(result.current.pathname + result.current.search).toBe(origin);
  });

  it("returns directly to a global origin after deleting", async () => {
    const { result } = renderActions(State.NORMAL);

    await act(async () => {
      await result.current.handlers.confirmDeleteMemo();
    });

    await waitFor(() => expect(result.current.pathname).toBe("/"));
  });

  it("refreshes a parent memo after deleting one of its comments", async () => {
    const { result, invalidateQueries } = renderActions(State.NORMAL, "memos/parent");

    await act(async () => {
      await result.current.handlers.confirmDeleteMemo();
    });

    expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ["memos", "memos/parent", "comments"] });
    expect(invalidateQueries).toHaveBeenCalledWith({ queryKey: ["memos", "memos/parent", "detail"] });
  });

  it.each([
    ["", "http://localhost:3000/memos/1"],
    ["memos/parent", "http://localhost:3000/memos/parent#1"],
  ])("copies a link that lands on the memo, or on the comment inside its parent (parent: %s)", (parent, link) => {
    const { result } = renderActions(State.NORMAL, parent);
    act(() => result.current.handlers.handleCopyLink());
    expect(mocks.copy).toHaveBeenCalledWith(link);
  });

  it("copies the memo's Markdown verbatim, keeping dollar signs and backslashes unescaped", async () => {
    const markdown = "Price: $1,000 and \\$escaped, math $x + y$, `code $z`";
    const { result } = renderActions(State.NORMAL, "", undefined, markdown);
    mocks.copyTextToClipboard.mockResolvedValue(true);

    await act(async () => {
      await result.current.handlers.handleCopyContent();
    });

    expect(mocks.copyTextToClipboard).toHaveBeenCalledOnce();
    expect(mocks.copyTextToClipboard).toHaveBeenCalledWith(markdown);
    expect(mocks.toastAdd).toHaveBeenCalledWith({ title: "message.succeed-copy-content", type: "success" });
  });

  it("keeps copying the same original text across repeated copies", async () => {
    const markdown = "a $100 memo\n\nwith two $ signs";
    const { result } = renderActions(State.NORMAL, "", undefined, markdown);
    mocks.copyTextToClipboard.mockResolvedValue(true);

    for (let i = 0; i < 3; i += 1) {
      await act(async () => {
        await result.current.handlers.handleCopyContent();
      });
    }

    expect(mocks.copyTextToClipboard).toHaveBeenCalledTimes(3);
    expect(mocks.copyTextToClipboard.mock.calls.every(([text]: [string]) => text === markdown)).toBe(true);
    // Copy never touches the memo, even on repeat.
    expect(mocks.updateMemo).not.toHaveBeenCalled();
  });

  it("shows an error and leaves the memo untouched when the clipboard rejects the text", async () => {
    const markdown = "costs $5";
    const { result } = renderActions(State.NORMAL, "", undefined, markdown);
    mocks.copyTextToClipboard.mockResolvedValue(false);

    await act(async () => {
      await result.current.handlers.handleCopyContent();
    });

    expect(mocks.copyTextToClipboard).toHaveBeenCalledWith(markdown);
    expect(mocks.showErrorToast).toHaveBeenCalledWith("common.error-occurred");
    expect(mocks.toastAdd).not.toHaveBeenCalled();
    expect(mocks.updateMemo).not.toHaveBeenCalled();
  });
});
