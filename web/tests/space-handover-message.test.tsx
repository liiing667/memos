import { create } from "@bufbuild/protobuf";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import SpaceHandoverMessage from "@/components/Inbox/SpaceHandoverMessage";
import { SpaceHandover_Status, type Space, SpaceSchema } from "@/types/proto/api/space_service_pb";
import {
  type UserNotification,
  UserNotification_Status,
  UserNotification_Type,
  UserNotificationSchema,
  UserSchema,
} from "@/types/proto/api/user_service_pb";

const state = vi.hoisted(() => ({
  acceptHandover: vi.fn(),
  rejectHandover: vi.fn(),
  selectSpace: vi.fn(),
  archiveNotification: vi.fn(),
  deleteNotification: vi.fn(),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
}));

vi.mock("@/lib/toast", () => ({
  toast: {
    add: (options: { title: string; type?: string }) => (options.type === "danger" ? state.toastError : state.toastSuccess)(options.title),
    close: vi.fn(),
  },
  showErrorToast: state.toastError,
}));

vi.mock("@/hooks/useCurrentUser", () => ({
  default: () => ({ name: "users/alice" }),
}));

vi.mock("@/hooks/useSpaceQueries", () => ({
  useAcceptSpaceHandover: () => ({ isPending: false, mutateAsync: state.acceptHandover }),
  useRejectSpaceHandover: () => ({ isPending: false, mutateAsync: state.rejectHandover }),
}));

vi.mock("@/contexts/SpaceContext", () => ({
  useSpaceContext: () => ({ selectSpace: state.selectSpace }),
}));

vi.mock("@/hooks/useUserQueries", () => ({
  useArchiveNotification: () => ({ isPending: false, mutateAsync: state.archiveNotification }),
  useDeleteNotification: () => ({ isPending: false, mutateAsync: state.deleteNotification }),
}));

vi.mock("@/components/SpaceMark", () => ({
  default: () => <span aria-hidden>space-mark</span>,
}));

vi.mock("@/components/UserAvatar", () => ({
  default: () => <span aria-hidden data-testid="user-avatar" />,
}));

vi.mock("@/utils/i18n", () => ({
  useTranslate: () => (key: string, params?: Record<string, string>) => (params ? `${key}:${Object.values(params).join(",")}` : key),
  translate: (key: string) => key,
}));

const space: Space = create(SpaceSchema, { name: "spaces/design", title: "Design team", description: "Product design notes" });
const handoverName = "spaces/design/handovers/h1";

const createNotification = (overrides: { state: SpaceHandover_Status; status?: UserNotification_Status }): UserNotification =>
  create(UserNotificationSchema, {
    name: "users/alice/notifications/9",
    sender: "users/bob",
    senderUser: create(UserSchema, { name: "users/bob", username: "bob", displayName: "Bob" }),
    status: overrides.status ?? UserNotification_Status.UNREAD,
    type: UserNotification_Type.SPACE_HANDOVER,
    payload: {
      case: "spaceHandover",
      value: {
        spaceHandover: handoverName,
        space,
        state: overrides.state,
        fromUser: "users/bob",
        toUser: "users/alice",
      },
    },
  });

describe("SpaceHandoverMessage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    state.acceptHandover.mockResolvedValue({ name: "spaces/design/members/alice" });
    state.rejectHandover.mockResolvedValue(undefined);
  });

  it("offers accept and decline while the handover is pending", async () => {
    render(<SpaceHandoverMessage notification={createNotification({ state: SpaceHandover_Status.PENDING })} />);

    expect(screen.getByText("Bob")).toBeInTheDocument();
    expect(screen.getByText("inbox.space-handover")).toBeInTheDocument();
    expect(screen.getByText("Design team")).toBeInTheDocument();
    expect(screen.getByText("design")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "inbox.space-invitation-open" })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "setting.spaces.accept" }));
    await waitFor(() => expect(state.acceptHandover).toHaveBeenCalledWith({ name: handoverName }));
    await waitFor(() =>
      expect(state.toastSuccess).toHaveBeenCalledWith("setting.spaces.handover-accept-success:Design team (design)"),
    );
  });

  it("declines the handover from the inbox", async () => {
    render(<SpaceHandoverMessage notification={createNotification({ state: SpaceHandover_Status.PENDING })} />);

    fireEvent.click(screen.getByRole("button", { name: "setting.spaces.decline" }));
    await waitFor(() => expect(state.rejectHandover).toHaveBeenCalledWith({ name: handoverName }));
    expect(state.acceptHandover).not.toHaveBeenCalled();
    await waitFor(() => expect(state.toastSuccess).toHaveBeenCalledWith("setting.spaces.handover-reject-success"));
  });

  it("shows the accepted state for the successor with a shortcut into the space", () => {
    render(
      <SpaceHandoverMessage
        notification={createNotification({ state: SpaceHandover_Status.ACCEPTED, status: UserNotification_Status.ARCHIVED })}
      />,
    );

    expect(screen.getByText("inbox.space-handover-accepted-successor")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "setting.spaces.accept" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "setting.spaces.decline" })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "inbox.space-invitation-open" }));
    expect(state.selectSpace).toHaveBeenCalledWith(space);
  });

  it("falls back to the error row when the payload is missing", () => {
    const notification = create(UserNotificationSchema, {
      name: "users/alice/notifications/10",
      type: UserNotification_Type.SPACE_HANDOVER,
      status: UserNotification_Status.UNREAD,
    });
    render(<SpaceHandoverMessage notification={notification} />);

    expect(screen.getByText("inbox.failed-to-load")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "setting.spaces.accept" })).not.toBeInTheDocument();
  });
});
