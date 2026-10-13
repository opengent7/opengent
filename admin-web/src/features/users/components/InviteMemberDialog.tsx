import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { CheckIcon, CopyIcon } from "lucide-react";
import { useState } from "react";
import { Controller, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "~/components/ui/select";
import { Spinner } from "~/components/ui/spinner";
import { tenantProjectsQuery } from "~/features/tenants/api";
import { userKeys } from "~/features/users/api";
import { inviteLink } from "~/features/users/inviteLink";
import { useApiMutation } from "~/hooks/useApiMutation";

const ROLES = ["member", "tenant_admin", "auditor"] as const;

type InviteMemberDialogProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

/** 邀请成员：已注册的邮箱直接加入；未注册时生成邀请，未发出邮件时显示可复制的邀请链接（只显示一次）。 */
export function InviteMemberDialog({ tenant, open, onOpenChange }: InviteMemberDialogProps) {
  const { t } = useTranslation(["users", "common"]);
  const projects = useQuery({ ...tenantProjectsQuery(tenant), enabled: open });
  const [link, setLink] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);
  const schema = z.object({
    email: z.email(t("users:invite.invalidEmail")),
    role: z.enum(ROLES),
    project_ids: z.array(z.string()),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({
    resolver: zodResolver(schema),
    defaultValues: { email: "", role: "member", project_ids: [] },
  });
  const invite = useApiMutation({
    mutationFn: (v: Values) => api.members.inviteTenant({ path: { tenant }, body: v }),
    invalidate: [userKeys.members(tenant), userKeys.invitations(tenant)],
    success: (r) => (r.status === "joined" ? t("users:invite.joined") : t("users:invite.invited")),
    onSuccess: (r) => {
      if (r.status === "invited" && r.invitation_token && !r.email_sent) {
        setLink(inviteLink(r.invitation_token));
      } else {
        close(false);
      }
    },
  });

  function close(next: boolean) {
    if (!next) {
      form.reset();
      setLink(null);
      setCopied(false);
    }
    onOpenChange(next);
  }

  const { errors } = form.formState;
  const role = useWatch({ control: form.control, name: "role" });
  const activeProjects = (projects.data ?? []).filter((p) => p.status === "active");
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("users:invite.title")}</DialogTitle>
          <DialogDescription>{t("users:invite.description")}</DialogDescription>
        </DialogHeader>
        {link ? (
          <div className="flex flex-col gap-3">
            <Alert>
              <AlertTitle>{t("users:invite.linkTitle")}</AlertTitle>
              <AlertDescription>{t("users:invite.linkDescription")}</AlertDescription>
            </Alert>
            <div className="flex gap-2">
              <Input
                readOnly
                value={link}
                aria-label={t("users:invite.linkTitle")}
                className="font-mono"
              />
              <Button
                variant="outline"
                onClick={() => {
                  void navigator.clipboard.writeText(link).then(() => setCopied(true));
                }}
              >
                {copied ? (
                  <CheckIcon data-icon="inline-start" />
                ) : (
                  <CopyIcon data-icon="inline-start" />
                )}
                {copied ? t("common:actions.copied") : t("common:actions.copy")}
              </Button>
            </div>
            <DialogFooter>
              <Button onClick={() => close(false)}>{t("common:actions.done")}</Button>
            </DialogFooter>
          </div>
        ) : (
          <form onSubmit={form.handleSubmit((v) => invite.mutate(v))} noValidate>
            <FieldGroup>
              <Field data-invalid={Boolean(errors.email)}>
                <FieldLabel htmlFor="invite-email">{t("users:fields.email")}</FieldLabel>
                <Input
                  id="invite-email"
                  type="email"
                  autoFocus
                  aria-invalid={Boolean(errors.email)}
                  {...form.register("email")}
                />
                <FieldError errors={[errors.email]} />
              </Field>
              <Field>
                <FieldLabel htmlFor="invite-role">{t("users:fields.role")}</FieldLabel>
                <Controller
                  control={form.control}
                  name="role"
                  render={({ field }) => (
                    <Select
                      value={field.value}
                      onValueChange={(v) => v && field.onChange(v)}
                      items={ROLES.map((r) => ({ value: r, label: t(`users:roles.${r}`) }))}
                    >
                      <SelectTrigger id="invite-role" className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {ROLES.map((r) => (
                            <SelectItem key={r} value={r}>
                              {t(`users:roles.${r}`)}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  )}
                />
                <FieldDescription>{t(`users:roleHelp.${role}`)}</FieldDescription>
              </Field>
              {activeProjects.length > 0 ? (
                <FieldSet>
                  <FieldLegend variant="label">{t("users:invite.projects")}</FieldLegend>
                  <FieldDescription>{t("users:invite.projectsHelp")}</FieldDescription>
                  <Controller
                    control={form.control}
                    name="project_ids"
                    render={({ field }) => (
                      <div className="flex max-h-40 flex-col gap-2 overflow-y-auto">
                        {activeProjects.map((p) => (
                          <Field key={p.id} orientation="horizontal">
                            <Checkbox
                              id={`invite-project-${p.id}`}
                              checked={field.value.includes(p.id)}
                              onCheckedChange={(checked) =>
                                field.onChange(
                                  checked
                                    ? [...field.value, p.id]
                                    : field.value.filter((x) => x !== p.id),
                                )
                              }
                            />
                            <FieldLabel htmlFor={`invite-project-${p.id}`} className="font-normal">
                              {p.name}
                            </FieldLabel>
                          </Field>
                        ))}
                      </div>
                    )}
                  />
                </FieldSet>
              ) : null}
              <DialogFooter>
                <Button type="button" variant="ghost" onClick={() => close(false)}>
                  {t("common:actions.cancel")}
                </Button>
                <Button type="submit" disabled={invite.isPending}>
                  {invite.isPending ? <Spinner data-icon="inline-start" /> : null}
                  {t("users:invite.submit")}
                </Button>
              </DialogFooter>
            </FieldGroup>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}
