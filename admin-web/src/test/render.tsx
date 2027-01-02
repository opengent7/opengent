import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, type RenderOptions, type RenderResult } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import type { ReactElement, ReactNode } from "react";

export function createTestQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
}

type RenderWithQueryClientOptions = RenderOptions & {
  client?: QueryClient;
};

export function renderWithQueryClient(
  ui: ReactElement,
  {
    client = createTestQueryClient(),
    wrapper: InnerWrapper,
    ...options
  }: RenderWithQueryClientOptions = {},
): RenderResult & { queryClient: QueryClient } {
  function Wrapper({ children }: { children: ReactNode }) {
    const content = InnerWrapper ? <InnerWrapper>{children}</InnerWrapper> : children;
    return <QueryClientProvider client={client}>{content}</QueryClientProvider>;
  }
  const result = render(ui, { wrapper: Wrapper, ...options });
  return { ...result, queryClient: client };
}

export async function fillInput(user: UserEvent, element: Element, value: string): Promise<void> {
  await user.click(element);
  if (value.length > 0) {
    await user.paste(value);
  }
}
