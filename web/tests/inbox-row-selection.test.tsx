import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import MemoCommentMessage from "@/components/Inbox/MemoCommentMessage";
import { UserNotification_Status, UserNotification_Type, UserNotificationSchema, UserSchema } from "@/types/proto/api/user_service_pb";

vi.mock("@/hooks/useUserQueries", () => ({
  useArchiveNotification: () => ({ mutateAsync: vi.fn() }),
  useDeleteNotification: () => ({ mutateAsync: vi.fn() }),
}));

vi.mock("@/hooks/useNavigateTo", () => ({
  default: () => vi.fn(),
}));

vi.mock("@/lib/toast", () => ({
  toast: { add: vi.fn() },
  showErrorToast: vi.fn(),
}));

vi.mock("@/components/UserAvatar", () => ({
  default: () => <span data-testid="user-avatar" />,
}));

vi.mock("@/utils/i18n", () => ({
  useTranslate: () => (key: string) => key,
}));

const notification = create(UserNotificationSchema, {
  name: "users/alice/notifications/7",
  sender: "users/bob",
  senderUser: create(UserSchema, { name: "users/bob", username: "bob", displayName: "Bob" }),
  status: UserNotification_Status.UNREAD,
  type: UserNotification_Type.MEMO_COMMENT,
  createTime: timestampFromDate(new Date("2026-12-04T10:00:00Z")),
  payload: {
    case: "memoComment",
    value: {
      memo: "memos/comment-7",
      relatedMemo: "memos/parent-1",
      memoSnippet: "Great point",
      relatedMemoSnippet: "Parent memo",
    },
  },
});

describe("Inbox row selection", () => {
  it("exposes the row checkbox and reports toggles to the batch snapshot state", () => {
    const onChange = vi.fn();
    render(
      <MemoCommentMessage
        notification={notification}
        selection={{ checked: false, ariaLabel: "Select notification from Bob", onChange }}
      />,
    );

    const checkboxes = screen.getAllByRole("checkbox", { name: "Select notification from Bob" });
    expect(checkboxes.length).toBeGreaterThan(0);
    fireEvent.click(checkboxes[0]);
    expect(onChange).toHaveBeenCalledWith(true);
  });

  it("disables row selection while a batch request is running", () => {
    render(
      <MemoCommentMessage
        notification={notification}
        selection={{ checked: true, disabled: true, ariaLabel: "Select notification from Bob", onChange: vi.fn() }}
      />,
    );

    const checkbox = screen.getAllByRole("checkbox", { name: "Select notification from Bob" })[0];
    expect(checkbox).toHaveAttribute("aria-disabled", "true");
    expect(checkbox).toHaveAttribute("data-disabled", "");
  });
});
