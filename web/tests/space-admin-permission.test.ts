import { describe, expect, it } from "vitest";
import { SpaceMember_Role } from "@/types/proto/api/space_service_pb";
import { User, User_Role } from "@/types/proto/api/user_service_pb";
import { canManageMemo, isSpaceAdminRole } from "@/utils/user";

const user = (name: string, role: User_Role) => ({ name, role }) as User;

describe("space administrator permission", () => {
  it("treats only the active ADMIN space role as managing authority", () => {
    expect(isSpaceAdminRole(SpaceMember_Role.ADMIN)).toBe(true);
    expect(isSpaceAdminRole(SpaceMember_Role.USER)).toBe(false);
    expect(isSpaceAdminRole(undefined)).toBe(false);
  });

  it("keeps the plain author/admin predicate unchanged", () => {
    const memo = { creator: "users/alice" };
    expect(canManageMemo(memo, user("users/alice", User_Role.USER))).toBe(true);
    expect(canManageMemo(memo, user("users/bob", User_Role.USER))).toBe(false);
    expect(canManageMemo(memo, user("users/root", User_Role.ADMIN))).toBe(true);
  });
});
