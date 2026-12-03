import { useMemo } from "react";
import useCurrentUser from "@/hooks/useCurrentUser";
import { useSpaces } from "@/hooks/useSpaceQueries";
import type { Memo } from "@/types/proto/api/memo_service_pb";
import { canManageMemo, isSpaceAdminRole, isSuperUser } from "@/utils/user";

/**
 * Whether the current session holds author-level authority over a memo: the
 * memo's creator, an instance admin, or an active ADMIN of the Space the memo
 * is placed in. The server revalidates every input inside the write
 * transaction, so this only decides what the UI offers; it never grants
 * access by itself.
 */
export function useCanManageMemo(memo: Pick<Memo, "creator" | "space"> | undefined): boolean {
  const currentUser = useCurrentUser();
  const admin = isSuperUser(currentUser);
  const { data: spaces } = useSpaces(currentUser?.name, {
    enabled: Boolean(memo?.space) && !admin && Boolean(currentUser),
  });

  return useMemo(() => {
    if (!memo || !currentUser) return false;
    if (canManageMemo(memo, currentUser)) return true;
    if (!memo.space) return false;
    const role = spaces?.find((space) => space.name === memo.space)?.currentUserRole;
    return isSpaceAdminRole(role);
  }, [memo, currentUser, spaces, admin]);
}
