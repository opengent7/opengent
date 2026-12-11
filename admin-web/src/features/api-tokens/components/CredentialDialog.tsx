import { zodResolver } from "@hookform/resolvers/zod";
import { useId, useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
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
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { SecretOnceDialog } from "~/features/api-tokens/components/SecretOnceDialog";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type CredentialInput = {
  name: string;
  scopes: ("read" | "write")[];
  expires_in_days: number;
  overlap_hours?: number;
};
type CredentialDialogProps = {
  title: string;
  description?: string;
  showScopes?: boolean;
  rotate?: boolean;
  onCreate: (input: CredentialInput) => Promise<string>;
  onClose: () => void;
};

/** Keep the one-time secret out of Query's mutation cache and discard it on every close path. */
export function CredentialDialog({
  title,
  description,
  showScopes = false,
  rotate = false,
  onCreate,
  onClose,
}: CredentialDialogProps) {
  const { t } = useTranslation(["apiTokens", "common"]);
  const id = useId();
  const [secret, setSecret] = useState<string | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [dismissed, setDismissed] = useState(false);
  const schema = z.object({
    name: z
      .string()
      .trim()
      .min(1, t("apiTokens:validation.name"))
      .max(100, t("apiTokens:validation.name")),
    scopes: z.array(z.enum(["read", "write"])).min(1, t("apiTokens:validation.scopes")),
    expires_in_days: z
      .number({ error: t("apiTokens:validation.expiry") })
      .int(t("apiTokens:validation.expiry"))
      .min(1, t("apiTokens:validation.expiry"))
      .max(365, t("apiTokens:validation.expiry")),
    overlap_hours: z
      .number({ error: t("apiTokens:validation.overlap") })
      .int(t("apiTokens:validation.overlap"))
      .min(0, t("apiTokens:validation.overlap"))
      .max(168, t("apiTokens:validation.overlap"))
      .optional(),
  });
  const form = useForm<CredentialInput>({
    resolver: zodResolver(schema),
    defaultValues: {
      name: "",
      scopes: ["read"],
      expires_in_days: 90,
      overlap_hours: rotate ? 24 : undefined,
    },
  });
  const { errors, isSubmitting, isDirty } = form.formState;
  const close = () => {
    setSecret(null);
    setDismissed(true);
    onClose();
  };
  const guard = useDirtyGuard({
    dirty: isDirty,
    blocked: isSubmitting,
    onClose: close,
  });
  if (dismissed) return null;
  if (secret !== null) return <SecretOnceDialog value={secret} onClose={close} />;

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description ?? t("apiTokens:once.warning")}</DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit(async (values) => {
            setError(null);
            try {
              setSecret(await onCreate(values));
            } catch (err) {
              setError(err);
            }
          })}
        >
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <Field data-invalid={Boolean(errors.name)}>
              <FieldLabel htmlFor={`${id}-name`}>{t("apiTokens:fields.name")}</FieldLabel>
              <Input
                id={`${id}-name`}
                autoFocus
                autoComplete="off"
                disabled={isSubmitting}
                aria-invalid={Boolean(errors.name)}
                {...form.register("name")}
              />
              <FieldError errors={[errors.name]} />
            </Field>
            {showScopes ? (
              <Controller
                control={form.control}
                name="scopes"
                render={({ field }) => (
                  <FieldSet disabled={isSubmitting}>
                    <FieldLegend variant="label">{t("apiTokens:fields.scopes")}</FieldLegend>
                    {(["read", "write"] as const).map((scope) => (
                      <Field
                        key={scope}
                        orientation="horizontal"
                        data-invalid={Boolean(errors.scopes)}
                      >
                        <Checkbox
                          id={`${id}-${scope}`}
                          checked={field.value.includes(scope)}
                          onCheckedChange={(checked) =>
                            field.onChange(
                              checked
                                ? [...field.value, scope]
                                : field.value.filter((s) => s !== scope),
                            )
                          }
                          aria-invalid={Boolean(errors.scopes)}
                        />
                        <FieldLabel htmlFor={`${id}-${scope}`}>
                          {t(`apiTokens:scopes.${scope}`)}
                        </FieldLabel>
                      </Field>
                    ))}
                    <FieldError errors={[errors.scopes]} />
                  </FieldSet>
                )}
              />
            ) : null}
            <Field data-invalid={Boolean(errors.expires_in_days)}>
              <FieldLabel htmlFor={`${id}-expiry`}>{t("apiTokens:fields.expiryDays")}</FieldLabel>
              <Input
                id={`${id}-expiry`}
                type="number"
                min={1}
                max={365}
                step={1}
                disabled={isSubmitting}
                aria-invalid={Boolean(errors.expires_in_days)}
                {...form.register("expires_in_days", { valueAsNumber: true })}
              />
              <FieldError errors={[errors.expires_in_days]} />
            </Field>
            {rotate ? (
              <Field data-invalid={Boolean(errors.overlap_hours)}>
                <FieldLabel htmlFor={`${id}-overlap`}>
                  {t("apiTokens:fields.overlapHours")}
                </FieldLabel>
                <Input
                  id={`${id}-overlap`}
                  type="number"
                  min={0}
                  max={168}
                  step={1}
                  disabled={isSubmitting}
                  aria-invalid={Boolean(errors.overlap_hours)}
                  {...form.register("overlap_hours", { valueAsNumber: true })}
                />
                <FieldError errors={[errors.overlap_hours]} />
              </Field>
            ) : null}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={isSubmitting}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={isSubmitting}>
                {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
                {rotate ? t("apiTokens:rotate") : t("common:actions.create")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
