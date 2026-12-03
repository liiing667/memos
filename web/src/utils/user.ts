import { User, User_Role } from "@/types/proto/api/user_service_pb";
import { SpaceMember_Role } from "@/types/proto/api/space_service_pb";

export const isSuperUser = (user: User | undefined) => {
  return user && user.role === User_Role.ADMIN;
};

/**
 * Whether the user holds author-level authority over a memo: its creator, or an
 * instance admin, who is the superuser for named memo operations on the server.
 */
export const canManageMemo = (memo: { creator: string }, user: User | undefined): boolean => {
  return !!user && (memo.creator === user.name || !!isSuperUser(user));
};

/** Whether the user may change an attachment's content: its uploader, or an instance admin. */
export const canManageAttachment = (attachment: { creator: string }, user: User | undefined): boolean => canManageMemo(attachment, user);

/**
 * Whether a Space membership role grants author-level authority over memos
 * placed in that Space. The server revalidates the membership in the write
 * transaction; this only drives what the UI offers.
 */
export const isSpaceAdminRole = (role: SpaceMember_Role | undefined): boolean => role === SpaceMember_Role.ADMIN;
