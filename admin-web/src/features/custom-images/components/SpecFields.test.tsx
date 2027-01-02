import "~/i18n";
import { fillInput } from "~/test/render";

import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Profiler } from "react";
import { FormProvider, useForm } from "react-hook-form";
import { afterEach, describe, expect, it } from "vite-plus/test";

import {
  SpecEnvField,
  SpecFilesField,
  SpecPackageListsFields,
  SpecProvidersField,
  SpecRunField,
  type WithSpec,
} from "~/features/custom-images/components/SpecFields";
import { EMPTY_SPEC_FORM, type SpecFormValues } from "~/features/custom-images/schema";

afterEach(() => cleanup());

function makeFiles(count: number): SpecFormValues["files"] {
  return Array.from({ length: count }, (_, i) => ({
    path: `/etc/app/file-${i}.conf`,
    mode: "0644",
    content: `key_${i}=value_${i}`,
  }));
}

function Harness({ onFilesRender, fileCount }: { onFilesRender: () => void; fileCount: number }) {
  const form = useForm<WithSpec>({
    defaultValues: {
      spec: {
        ...EMPTY_SPEC_FORM,
        files: makeFiles(fileCount),
      },
    },
  });
  return (
    <FormProvider {...form}>
      <SpecProvidersField />
      <SpecPackageListsFields />
      <SpecEnvField />
      <Profiler id="spec-files" onRender={onFilesRender}>
        <SpecFilesField />
      </Profiler>
      <SpecRunField />
    </FormProvider>
  );
}

describe("SpecFields isolation", () => {
  it("does not re-render 100 file textareas when editing providers, env, packages, or run", async () => {
    const user = userEvent.setup();
    let filesRenders = 0;

    render(<Harness fileCount={100} onFilesRender={() => (filesRenders += 1)} />);
    expect(screen.getAllByLabelText(/第 \d+ 个文件的内容|File \d+ content/)).toHaveLength(100);
    const baseline = filesRenders;

    await user.click(screen.getByRole("button", { name: /自定义选择|Custom/ }));
    await user.click(screen.getByRole("checkbox", { name: /Codex/ }));
    await fillInput(user, screen.getByLabelText(/系统包（apt）|System packages/), "curl");
    await user.click(screen.getByRole("button", { name: /添加变量|Add variable/ }));
    await fillInput(user, screen.getByLabelText(/第 1 个变量的名称|Variable 1 name/), "FOO");
    await user.click(screen.getByRole("button", { name: /添加命令|Add command/ }));
    await fillInput(user, screen.getByLabelText(/^第 1 条命令$|^Command 1$/), "echo hi");

    expect(filesRenders).toBe(baseline);
  });
});
