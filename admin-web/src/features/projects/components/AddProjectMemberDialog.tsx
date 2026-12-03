import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { SearchPicker, type SearchPickerOption } from "~/components/SearchPicker";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { Spinner } from "~/components/ui/spinner";
import {
  projectKeys,
  projectMembersByIdsQuery,
  tenantMemberSearchQuery,
} from "~/features/projects/api";
import { PROJECT_ROLES } from "~/features/projects/components/ProjectMembersTab";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type AddProjectMemberDialogProps = {
  tenant: string;
  projectId: string;
  exclude: Set<string>;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

/** 从租户的有效成员中挑选并加入项目；成员按邮箱或姓名在服务端搜索，不一次拉取全部成员。 */
export function AddProjectMemberDialog({
  tenant,
  projectId,
  exclude,
  open,
  onOpenChange,
}: AddProjectMemberDialogProps) {
  const { t } = useTranslation(["projects", "common", "shell"]);
  const [search, setSearch] = useState("");
  const q = useDebouncedValue(search.trim());
  const members = useQuery({
    ...tenantMemberSearchQuery(tenant, q),
    enabled: open,
    placeholderData: keepPreviousData,
  });
  const [user, setUser] = useState<SearchPickerOption | null>(null);
  const [role, setRole] = useState<(typeof PROJECT_ROLES)[number]>("project_member");
  const add = useApiMutation({
    mutationFn: () =>
      api.projects.addMember({
        path: { project: projectId },
        body: { user_id: user!.value, role },
      }),
    invalidate: [projectKeys.members(tenant, projectId)],
    success: t("projects:members.added_toast"),
    onSuccess: () => close(false),
  });
  function close(next: boolean) {
    if (!next) {
      setUser(null);
      setSearch("");
      setRole("project_member");
    }
    onOpenChange(next);
  }
  const activeMembers = (members.data?.items ?? []).filter(
    (m) => m.status === "active" && !exclude.has(m.user_id),
  );
  const verifyIds = [
    ...activeMembers.map((m) => m.user_id),
    ...(user && !exclude.has(user.value) ? [user.value] : []),
  ];
  const existingInProject = useQuery({
    ...projectMembersByIdsQuery(tenant, projectId, verifyIds),
    enabled: open && verifyIds.length > 0,
  });
  const candidatesVerified =
    verifyIds.length === 0 || (existingInProject.isSuccess && !existingInProject.isFetching);
  const alreadyJoined = new Set(
    candidatesVerified ? (existingInProject.data?.items ?? []).map((m) => m.user_id) : [],
  );
  const selectedUserValid =
    Boolean(user) &&
    candidatesVerified &&
    !exclude.has(user!.value) &&
    !alreadyJoined.has(user!.value);
  const candidates = candidatesVerified
    ? activeMembers.filter((m) => !alreadyJoined.has(m.user_id))
    : [];
  const userItems = candidates.map((m) => ({
    value: m.user_id,
    label: m.name ? `${m.name} · ${m.email}` : m.email,
  }));
  const pickerLoading =
    members.isFetching || (verifyIds.length > 0 && existingInProject.isFetching);
  const queryError = members.isError
    ? members.error
    : existingInProject.isError
      ? existingInProject.error
      : null;
  const roleItems = PROJECT_ROLES.map((r) => ({ value: r, label: t(`shell:roles.${r}`) }));

  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("projects:members.add")}</DialogTitle>
          <DialogDescription>{t("projects:members.addDescription")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="add-member-user">{t("projects:members.member")}</FieldLabel>
            <SearchPicker
              id="add-member-user"
              label={t("projects:members.member")}
              placeholder={t("projects:members.pick")}
              value={selectedUserValid ? user : null}
              options={userItems}
              search={search}
              onSearchChange={setSearch}
              onChange={setUser}
              loading={pickerLoading}
              truncated={Boolean(members.data?.next_page_token)}
              emptyText={t("projects:members.noCandidates")}
            />
            {queryError ? <ErrorAlert error={queryError} /> : null}
          </Field>
          <Field>
            <FieldLabel htmlFor="add-member-role">{t("projects:members.role")}</FieldLabel>
            <Select
              value={role}
              items={roleItems}
              onValueChange={(v: (typeof PROJECT_ROLES)[number] | null) => v && setRole(v)}
            >
              <SelectTrigger id="add-member-role" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {roleItems.map((r) => (
                    <SelectItem key={r.value} value={r.value}>
                      {r.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>
          <DialogFooter>
            <Button variant="outline" onClick={() => close(false)}>
              {t("common:actions.cancel")}
            </Button>
            <Button disabled={!selectedUserValid || add.isPending} onClick={() => add.mutate()}>
              {add.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("common:actions.add")}
            </Button>
          </DialogFooter>
        </FieldGroup>
      </DialogContent>
    </Dialog>
  );
}
