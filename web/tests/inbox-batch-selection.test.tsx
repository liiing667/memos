import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { AppSidebarProvider } from "@/contexts/AppSidebarContext";
import type { BatchUpdateNotificationsResponse } from "@/lib/notification-batch";
import Inboxes from "@/pages/Inboxes";
import {
  UserNotification,
  UserNotification_Status,
  UserNotification_Type,
  UserNotificationSchema,
  UserSchema,
} from "@/types/proto/api/user_service_pb";

const state = vi.hoisted(() => ({
  notifications: [] as Array<Record<string, unknown>>,
  batchArchive: vi.fn(),
  toastAdd: vi.fn(),
  showErrorToast: vi.fn(),
  handleError: vi.fn(),
}));

vi.mock("@/hooks/useCurrentUser", () => ({
  default: () => ({ name: "users/alice", username: "alice", displayName: "Alice" }),
}));

vi.mock("@/hooks/useUserQueries", () => ({
  userKeys: { notifications: () => ["users", "notifications"] },
  useNotifications: () => ({ data: state.notifications }),
  useArchiveNotification: () => ({ mutateAsync: vi.fn() }),
  useDeleteNotification: () => ({ mutateAsync: vi.fn() }),
}));

vi.mock("@/lib/notification-batch", () => ({
  batchArchiveNotifications: (...args: unknown[]) => state.batchArchive(...args),
}));

vi.mock("@/lib/toast", () => ({
  toast: { add: state.toastAdd },
  showErrorToast: state.showErrorToast,
}));

vi.mock("@/lib/error", () => ({
  handleError: state.handleError,
}));

vi.mock("@/utils/i18n", () => ({
  useTranslate: () => (key: string, params?: Record<string, unknown>) => (params ? `${key} ${JSON.stringify(params)}` : key),
}));

vi.mock("@/components/Inbox/MemoCommentMessage", () => ({
  default: ({
    notification,
    selection,
  }: {
    notification: { name: string; senderUser?: { displayName?: string } };
    selection?: {
      ariaLabel: string;
      checked: boolean;
      disabled?: boolean;
      onChange: (checked: boolean) => void;
    };
  }) => (
    <div data-testid="inbox-row" data-name={notification.name}>
      <span>{notification.senderUser?.displayName}</span>
      {selection ? (
        <input
          type="checkbox"
          role="checkbox"
          aria-label={selection.ariaLabel}
          checked={selection.checked}
          disabled={selection.disabled}
          onChange={(event) => selection.onChange(event.target.checked)}
        />
      ) : null}
    </div>
  ),
}));

vi.mock("@/components/Inbox/MemoMentionMessage", () => ({
  default: ({ notification }: { notification: { name: string } }) => <div data-testid="inbox-row">{notification.name}</div>,
}));

vi.mock("@/components/Inbox/SpaceInvitationMessage", () => ({
  default: ({ notification }: { notification: { name: string } }) => <div data-testid="inbox-row">{notification.name}</div>,
}));

function notification(id: number, sender: string, displayName: string): UserNotification {
  return create(UserNotificationSchema, {
    name: `users/alice/notifications/${id}`,
    sender: `users/${sender}`,
    senderUser: create(UserSchema, { name: `users/${sender}`, username: sender, displayName }),
    status: UserNotification_Status.UNREAD,
    type: UserNotification_Type.MEMO_COMMENT,
    createTime: timestampFromDate(new Date(1_700_000_000_000 + id * 1000)),
    payload: {
      case: "memoComment",
      value: {
        memo: `memos/comment-${id}`,
        relatedMemo: "memos/parent",
        memoSnippet: `Comment ${id}`,
        relatedMemoSnippet: "Parent memo",
      },
    },
  });
}

function okResponse(names: string[]): BatchUpdateNotificationsResponse {
  return {
    results: names.map((name) => ({ name, ok: true, status: "ARCHIVED" })),
    succeededCount: names.length,
    failedCount: 0,
    requestedCount: names.length,
  };
}

function deferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void;
  const promise = new Promise<T>((resolver) => {
    resolve = resolver;
  });
  return { promise, resolve };
}

function renderInbox(initialEntry = "/inbox?filter=unread") {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const App = () => (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <AppSidebarProvider>
          <Inboxes />
        </AppSidebarProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const utils = render(<App />);
  return { ...utils, rerender: () => utils.rerender(<App />) };
}

describe("Inbox batch selection", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    state.notifications = [];
  });

  it("captures the clicked unread snapshot and excludes notifications arriving during the batch", async () => {
    const first = notification(1, "bob", "Bob");
    const second = notification(2, "bob", "Bob");
    const third = notification(3, "carol", "Carol");
    state.notifications = [first, second, third];
    const batch = deferred<BatchUpdateNotificationsResponse>();
    state.batchArchive.mockReturnValue(batch.promise);

    const { rerender } = renderInbox();
    const archiveAll = await screen.findByRole("button", { name: /inbox\.archive-all-unread/ });
    fireEvent.click(archiveAll);

    await waitFor(() => expect(state.batchArchive).toHaveBeenCalledTimes(1));
    expect(state.batchArchive.mock.calls[0][0]).toBe("users/alice");
    // The page sorts newest notifications first; the snapshot preserves that rendered order.
    const snapshotNames = [third.name, second.name, first.name];
    expect(state.batchArchive.mock.calls[0][1]).toEqual(snapshotNames);

    // A new comment notification arrives while the old batch is still in flight.
    state.notifications = [first, second, third, notification(4, "dave", "Dave")];
    rerender();
    await screen.findByRole("button", { name: /archive-all-unread.*"count":4/ });
    expect(state.batchArchive).toHaveBeenCalledTimes(1);

    batch.resolve(okResponse(snapshotNames));
    await waitFor(() => expect(state.toastAdd).toHaveBeenCalledTimes(1));
    expect(state.toastAdd.mock.calls[0][0].title).toContain("inbox.batch-success");
    expect(state.batchArchive).toHaveBeenCalledTimes(1);
  });

  it("keeps failed items in the result panel and retries only those names", async () => {
    const first = notification(1, "bob", "Bob");
    const second = notification(2, "carol", "Carol");
    state.notifications = [first, second];
    state.batchArchive
      .mockResolvedValueOnce({
        results: [{ name: first.name, ok: false, code: "Internal", message: "temporary failure" }],
        succeededCount: 1,
        failedCount: 1,
        requestedCount: 2,
      })
      .mockResolvedValueOnce(okResponse([first.name]));

    renderInbox();
    const bobCheckbox = await screen.findByRole("checkbox", { name: /select-notification.*Bob/ });
    fireEvent.click(bobCheckbox);

    const archiveSelected = screen.getByRole("button", { name: /inbox\.archive-selected/ });
    expect(archiveSelected).toBeEnabled();
    fireEvent.click(archiveSelected);

    const resultPanel = await screen.findByTestId("inbox-batch-result");
    expect(resultPanel).toHaveTextContent("temporary failure");
    await waitFor(() => expect(state.batchArchive).toHaveBeenCalledTimes(1));
    expect(state.batchArchive.mock.calls[0][1]).toEqual([first.name]);

    fireEvent.click(screen.getByTestId("inbox-retry-failed"));
    await waitFor(() => expect(state.batchArchive).toHaveBeenCalledTimes(2));
    expect(state.batchArchive.mock.calls[1][1]).toEqual([first.name]);
    await waitFor(() =>
      expect(state.toastAdd).toHaveBeenLastCalledWith(expect.objectContaining({ title: expect.stringContaining("inbox.batch-success") })),
    );
  });

  it("does not show selection controls on the default all filter", async () => {
    state.notifications = [notification(1, "bob", "Bob")];
    renderInbox("/inbox");

    expect(await screen.findByRole("heading", { name: "common.inbox" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /inbox\.archive-all-unread/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: /select-notification/ })).not.toBeInTheDocument();
  });

  it("treats terminal missing or inaccessible items as skipped without a retry action", async () => {
    const first = notification(1, "bob", "Bob");
    state.notifications = [first];
    state.batchArchive.mockResolvedValueOnce({
      results: [
        {
          name: first.name,
          ok: false,
          outcome: "skipped",
          retryable: false,
          code: "NotFound",
          message: "notification not found",
        },
      ],
      succeededCount: 0,
      failedCount: 0,
      skippedCount: 1,
      requestedCount: 1,
    });

    renderInbox();
    fireEvent.click(await screen.findByRole("button", { name: /inbox\.archive-all-unread/ }));

    await waitFor(() => expect(state.batchArchive).toHaveBeenCalledTimes(1));
    expect(state.batchArchive.mock.calls[0][1]).toEqual([first.name]);

    const panel = await screen.findByTestId("inbox-batch-result");
    expect(panel).toHaveTextContent("notification not found");
    expect(screen.queryByTestId("inbox-retry-failed")).not.toBeInTheDocument();
  });
});
