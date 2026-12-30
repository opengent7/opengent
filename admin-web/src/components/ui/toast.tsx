import * as React from "react";
import type {
  Toast as ToastPrimitiveType,
  ToastManager,
  ToastManagerAddOptions,
  ToastManagerEvent,
  ToastManagerPromiseOptions,
  ToastManagerUpdateOptions,
  ToastObject,
} from "@base-ui/react/toast";
import { useTranslation } from "react-i18next";

import {
  CircleCheckIcon,
  InfoIcon,
  LoaderCircleIcon,
  OctagonXIcon,
  TriangleAlertIcon,
  XIcon,
} from "~/components/icons";
import { Button } from "~/components/ui/button";
import { cn } from "~/lib/utils";

const DEFERRED_CONTROL = Symbol("opengent.deferredToastManager");
const MAX_PENDING_EVENTS = 50;

type ToastListener = (data: ToastManagerEvent) => void;

type DeferredControl = {
  subscribeActive: (listener: () => void) => () => void;
  getActive: () => boolean;
  hasPendingEvents: () => boolean;
  mountToaster: () => () => void;
};

type DeferredToastManager<Data extends object = Record<string, unknown>> = ToastManager<Data> & {
  readonly [DEFERRED_CONTROL]: DeferredControl;
};

type ToastViewportRendererProps = Omit<ToastPrimitiveType.Provider.Props, "children">;
type ToastPrimitiveModule = { Toast: typeof ToastPrimitiveType };
type ToastPrimitiveLoader = () => Promise<ToastPrimitiveModule>;

const defaultLoadToastPrimitive: ToastPrimitiveLoader = () => import("@base-ui/react/toast");
let toastPrimitiveLoader: ToastPrimitiveLoader = defaultLoadToastPrimitive;
let loadedToastRenderer: React.ComponentType<ToastViewportRendererProps> | null = null;
let toastRendererVersion = 0;
let inflightToastLoad: Promise<void> | null = null;
const rendererListeners = new Set<() => void>();

function notifyRendererListeners() {
  for (const listener of rendererListeners) {
    listener();
  }
}

function subscribeToastRenderer(listener: () => void): () => void {
  rendererListeners.add(listener);
  return () => {
    rendererListeners.delete(listener);
  };
}

function getToastRendererVersion(): number {
  return toastRendererVersion;
}

function getServerToastRendererVersion(): number {
  return 0;
}

function ensureToastRendererLoaded(): void {
  if (loadedToastRenderer || inflightToastLoad) {
    return;
  }
  const loader = toastPrimitiveLoader;
  let loadPromise: Promise<ToastPrimitiveModule>;
  try {
    loadPromise = Promise.resolve(loader());
  } catch {
    return;
  }
  const request = loadPromise
    .then((mod) => {
      if (inflightToastLoad !== request) return;
      if (!mod?.Toast) {
        throw new Error("Missing Toast primitive export");
      }
      loadedToastRenderer = buildToastRenderer(mod.Toast);
      toastRendererVersion += 1;
      inflightToastLoad = null;
      notifyRendererListeners();
    })
    .catch(() => {
      if (inflightToastLoad === request) {
        inflightToastLoad = null;
      }
    });
  inflightToastLoad = request;
}

function setToastPrimitiveLoaderForTest(loader: ToastPrimitiveLoader | null): void {
  toastPrimitiveLoader = loader ?? defaultLoadToastPrimitive;
  loadedToastRenderer = null;
  toastRendererVersion = 0;
  inflightToastLoad = null;
  notifyRendererListeners();
}

function renderLoadedToastViewport(props: ToastViewportRendererProps): React.ReactNode {
  if (!loadedToastRenderer) return null;
  return React.createElement(loadedToastRenderer, props);
}

function getEventToastId(event: ToastManagerEvent): string | undefined {
  const opts = event.options as { id?: string } | undefined;
  return typeof opts?.id === "string" ? opts.id : undefined;
}

let nextToastSeq = 0;
function generateToastId(): string {
  nextToastSeq += 1;
  return `toast-${nextToastSeq.toString(36)}`;
}

function createToastManager<Data extends object = Record<string, unknown>>(): ToastManager<Data> {
  const listeners = new Set<ToastListener>();
  const activationListeners = new Set<() => void>();
  const pendingEvents: ToastManagerEvent[] = [];
  let mountedToasters = 0;
  let activated = false;

  function notifyActivation() {
    for (const listener of activationListeners) {
      listener();
    }
  }

  function pushPending(event: ToastManagerEvent) {
    pendingEvents.push(event);
    while (pendingEvents.length > MAX_PENDING_EVENTS) {
      pendingEvents.shift();
    }
  }

  function emit(event: ToastManagerEvent) {
    if (listeners.size > 0) {
      for (const listener of listeners) {
        listener(event);
      }
      return;
    }
    if (mountedToasters === 0) {
      return;
    }
    if (event.action === "close") {
      const targetId = getEventToastId(event);
      if (targetId === undefined) {
        pendingEvents.length = 0;
        return;
      }
      for (let i = pendingEvents.length - 1; i >= 0; i -= 1) {
        if (getEventToastId(pendingEvents[i]!) === targetId) {
          pendingEvents.splice(i, 1);
        }
      }
      return;
    }
    if (event.action === "update") {
      const targetId = getEventToastId(event);
      if (
        !targetId ||
        !pendingEvents.some((e) => e.action === "add" && getEventToastId(e) === targetId)
      ) {
        return;
      }
      pushPending(event);
      return;
    }
    pushPending(event);
    if (!activated) {
      activated = true;
      notifyActivation();
    }
    ensureToastRendererLoaded();
  }

  const manager: DeferredToastManager<Data> = {
    " subscribe"(listener: ToastListener) {
      listeners.add(listener);
      if (pendingEvents.length > 0) {
        const queued = pendingEvents.splice(0, pendingEvents.length);
        for (const event of queued) {
          listener(event);
        }
      }
      return () => {
        listeners.delete(listener);
      };
    },
    add<T extends Data = Data>(options: ToastManagerAddOptions<T>): string {
      const id = options.id || generateToastId();
      emit({
        action: "add",
        options: {
          ...options,
          id,
          transitionStatus: "starting",
        },
      });
      return id;
    },
    close(id?: string): void {
      emit({
        action: "close",
        options: { id },
      });
    },
    update<T extends Data = Data>(
      id: string,
      updates:
        | ToastManagerUpdateOptions<T>
        | ((prevToast: ToastObject<T>) => ToastManagerUpdateOptions<T>),
    ): void {
      emit({
        action: "update",
        options: { id, updates },
      });
    },
    promise<Value, T extends Data = Data>(
      promiseValue: Promise<Value>,
      options: ToastManagerPromiseOptions<Value, T>,
    ): Promise<Value> {
      let handledPromise = promiseValue;
      emit({
        action: "promise",
        options: {
          ...options,
          promise: promiseValue,
          setPromise(promise: Promise<Value>) {
            handledPromise = promise;
          },
        },
      });
      return handledPromise;
    },
    [DEFERRED_CONTROL]: {
      subscribeActive(listener: () => void) {
        activationListeners.add(listener);
        return () => {
          activationListeners.delete(listener);
        };
      },
      getActive() {
        return activated;
      },
      hasPendingEvents() {
        return pendingEvents.length > 0;
      },
      mountToaster() {
        mountedToasters += 1;
        return () => {
          mountedToasters = Math.max(0, mountedToasters - 1);
          if (mountedToasters === 0) {
            pendingEvents.length = 0;
            activated = false;
          }
        };
      },
    },
  };

  return manager;
}

const toast = createToastManager();

function getDeferredControl(manager: unknown): DeferredControl | null {
  if (manager && typeof manager === "object" && DEFERRED_CONTROL in manager) {
    return (manager as DeferredToastManager)[DEFERRED_CONTROL];
  }
  return null;
}

function ToastIcon({ type }: { type: string | undefined }) {
  let icon: React.ReactNode = null;

  if (type === "success") {
    icon = <CircleCheckIcon aria-hidden="true" />;
  }

  if (type === "info") {
    icon = <InfoIcon aria-hidden="true" />;
  }

  if (type === "warning") {
    icon = <TriangleAlertIcon aria-hidden="true" />;
  }

  if (type === "error") {
    icon = <OctagonXIcon className="text-destructive" aria-hidden="true" />;
  }

  if (type === "loading") {
    icon = <LoaderCircleIcon className="animate-spin" aria-hidden="true" />;
  }

  if (!icon) {
    return null;
  }

  return (
    <span
      data-slot="toast-icon"
      className="shrink-0 [&_svg]:pointer-events-none [&_svg:not([class*='size-'])]:size-4"
    >
      {icon}
    </span>
  );
}

function buildToastRenderer(
  ToastPrimitive: typeof ToastPrimitiveType,
): React.ComponentType<ToastViewportRendererProps> {
  function ToastViewport({ className, ...props }: ToastPrimitiveType.Viewport.Props) {
    const { t } = useTranslation("common");
    return (
      <ToastPrimitive.Viewport
        data-slot="toast-viewport"
        aria-label={t("toast.notifications")}
        className={cn(
          "pointer-events-none fixed inset-x-4 top-4 bottom-auto z-[60] mx-auto w-auto max-w-sm outline-none sm:w-full",
          className,
        )}
        {...props}
      />
    );
  }

  function ToastClose({ className, children, render, ...props }: ToastPrimitiveType.Close.Props) {
    const { t } = useTranslation("common");
    return (
      <ToastPrimitive.Close
        data-slot="toast-close"
        aria-label={t("actions.close")}
        render={render ?? <Button variant="ghost" size="icon-sm" />}
        className={cn(
          "relative shrink-0 text-muted-foreground after:absolute after:-inset-2 after:content-[''] hover:text-foreground",
          className,
        )}
        {...props}
      >
        {children ?? <XIcon aria-hidden="true" />}
      </ToastPrimitive.Close>
    );
  }

  function ToastList() {
    const { toasts } = ToastPrimitive.useToastManager();

    return toasts.map((toastItem) => (
      <ToastPrimitive.Root
        key={toastItem.id}
        data-slot="toast"
        swipeDirection="up"
        toast={toastItem}
        className={cn(
          "group/toast pointer-events-auto absolute top-0 right-0 left-0 z-[calc(1000-var(--toast-index))] mx-auto w-full origin-top rounded-md border bg-popover text-popover-foreground shadow-lg will-change-transform outline-none select-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50",
          "[--gap:0.75rem] [--height:var(--toast-frontmost-height,var(--toast-height))] [--offset-y:calc(var(--toast-offset-y)+(var(--toast-index)*var(--gap))+var(--toast-swipe-movement-y))] [--peek:0.75rem] [--scale:calc(max(0,1-(var(--toast-index)*0.1)))] [--shrink:calc(1-var(--scale))]",
          "h-(--height) [transform:translateX(var(--toast-swipe-movement-x))_translateY(calc(var(--toast-swipe-movement-y)+(var(--toast-index)*var(--peek))+(var(--shrink)*var(--height))))_scale(var(--scale))] [transition:transform_500ms_cubic-bezier(0.22,1,0.36,1),opacity_500ms,height_150ms]",
          "after:absolute after:bottom-full after:left-0 after:h-[calc(var(--gap)+1px)] after:w-full after:content-['']",
          "data-expanded:h-(--toast-height) data-expanded:[transform:translateX(var(--toast-swipe-movement-x))_translateY(var(--offset-y))]",
          "data-limited:opacity-0 data-starting-style:[transform:translateY(-150%)]",
          "[&[data-ending-style]:not([data-limited]):not([data-swipe-direction])]:[transform:translateY(-150%)]",
          "data-ending-style:data-[swipe-direction=down]:[transform:translateY(calc(var(--toast-swipe-movement-y)+150%))]",
          "data-ending-style:data-[swipe-direction=left]:[transform:translateX(calc(var(--toast-swipe-movement-x)-150%))_translateY(var(--offset-y))]",
          "data-ending-style:data-[swipe-direction=right]:[transform:translateX(calc(var(--toast-swipe-movement-x)+150%))_translateY(var(--offset-y))]",
          "data-ending-style:data-[swipe-direction=up]:[transform:translateY(calc(var(--toast-swipe-movement-y)-150%))]",
          "data-expanded:data-[swipe-direction=down]:data-ending-style:[transform:translateY(calc(var(--toast-swipe-movement-y)+150%))]",
          "data-expanded:data-[swipe-direction=left]:data-ending-style:[transform:translateX(calc(var(--toast-swipe-movement-x)-150%))_translateY(var(--offset-y))]",
          "data-expanded:data-[swipe-direction=right]:data-ending-style:[transform:translateX(calc(var(--toast-swipe-movement-x)+150%))_translateY(var(--offset-y))]",
          "data-expanded:data-[swipe-direction=up]:data-ending-style:[transform:translateY(calc(var(--toast-swipe-movement-y)-150%))]",
        )}
      >
        <ToastPrimitive.Content
          data-slot="toast-content"
          className="flex h-full items-center gap-3 overflow-hidden p-4 transition-opacity duration-250 ease-[cubic-bezier(0.22,1,0.36,1)] data-behind:opacity-0 data-expanded:opacity-100"
        >
          <ToastIcon type={toastItem.type} />
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <ToastPrimitive.Title data-slot="toast-title" className="text-sm font-medium" />
            <ToastPrimitive.Description
              data-slot="toast-description"
              className="text-sm text-muted-foreground"
            />
          </div>
          <ToastPrimitive.Action
            data-slot="toast-action"
            render={<Button variant="outline" size="sm" />}
            className="shrink-0"
          />
          <ToastClose />
        </ToastPrimitive.Content>
      </ToastPrimitive.Root>
    ));
  }

  function ToastViewportRenderer({ toastManager, ...props }: ToastViewportRendererProps) {
    return (
      <ToastPrimitive.Provider toastManager={toastManager} {...props}>
        <ToastPrimitive.Portal data-slot="toast-portal">
          <ToastViewport>
            <ToastList />
          </ToastViewport>
        </ToastPrimitive.Portal>
      </ToastPrimitive.Provider>
    );
  }

  return ToastViewportRenderer;
}

const noopUnsubscribe = () => () => {};
const alwaysActive = () => true;
const serverInactive = () => false;

function ToastViewportHost(props: ToastViewportRendererProps) {
  return renderLoadedToastViewport(props);
}

function Toaster({ children, toastManager = toast, ...props }: ToastPrimitiveType.Provider.Props) {
  const control = getDeferredControl(toastManager);

  React.useLayoutEffect(() => {
    if (!control) return undefined;
    return control.mountToaster();
  }, [control]);

  const active = React.useSyncExternalStore(
    control ? control.subscribeActive : noopUnsubscribe,
    control ? control.getActive : alwaysActive,
    serverInactive,
  );

  const rendererVersion = React.useSyncExternalStore(
    subscribeToastRenderer,
    getToastRendererVersion,
    getServerToastRendererVersion,
  );

  React.useEffect(() => {
    if (!active || rendererVersion > 0) return undefined;
    if (!control) {
      ensureToastRendererLoaded();
    }
    if (typeof window === "undefined") return undefined;
    const onOnline = () => {
      if (!control || control.hasPendingEvents()) {
        ensureToastRendererLoaded();
      }
    };
    window.addEventListener("online", onOnline);
    return () => {
      window.removeEventListener("online", onOnline);
    };
  }, [active, rendererVersion, control]);

  return (
    <>
      {children}
      {active && rendererVersion > 0 ? (
        <ToastViewportHost key={rendererVersion} toastManager={toastManager} {...props} />
      ) : null}
    </>
  );
}

export { Toaster, createToastManager, setToastPrimitiveLoaderForTest, toast };
