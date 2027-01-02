import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { catalogKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Agent = components["schemas"]["AgentDefinition"];

export type EditAgentDisplayNameDialogProps = {
  agent: Agent;
  onClose: () => void;
};

export function EditAgentDisplayNameDialog({ agent, onClose }: EditAgentDisplayNameDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [name, setName] = useState(agent.display_name);
  const [touched, setTouched] = useState(false);
  const trimmed = name.trim();
  const runeCount = Array.from(trimmed).length;
  const valid = runeCount >= 1 && runeCount <= 100;
  const invalid = touched && !valid;
  const changed = trimmed !== agent.display_name;

  const save = useApiMutation({
    mutationFn: () =>
      api.agents.update({
        path: { agent: agent.key },
        body: { display_name: trimmed },
      }),
    invalidate: [catalogKeys.agents()],
    success: t("platform:agents.rename.saved", { name: trimmed }),
    toastError: false,
    onSuccess: onClose,
  });

  const guard = useDirtyGuard({
    dirty: name !== agent.display_name,
    blocked: save.isPending,
    onClose,
  });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("platform:agents.rename.title")}</DialogTitle>
          <DialogDescription>
            {t("platform:agents.rename.description", { key: agent.key })}
          </DialogDescription>
        </DialogHeader>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            setTouched(true);
            if (valid && changed && !save.isPending) save.mutate(undefined);
          }}
        >
          <FieldGroup>
            {save.error ? <ErrorAlert error={save.error} /> : null}
            <Field data-invalid={invalid}>
              <FieldLabel htmlFor="agent-display-name">
                {t("platform:agents.rename.label")}
              </FieldLabel>
              <Input
                id="agent-display-name"
                aria-invalid={invalid}
                value={name}
                disabled={save.isPending}
                onChange={(e) => {
                  setName(e.target.value);
                  setTouched(true);
                }}
                onBlur={() => setTouched(true)}
              />
              {invalid ? <FieldError>{t("platform:agents.rename.invalid")}</FieldError> : null}
            </Field>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={save.isPending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={!valid || !changed || save.isPending}>
                {save.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("common:actions.save")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
