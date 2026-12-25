import * as React from "react";

type OverlayEntry = {
  id: symbol;
  dismiss: () => void;
  prevFocused: HTMLElement | null;
};

type ModalSurfaceContextValue = {
  host: HTMLDivElement | null;
  setHost: (el: HTMLDivElement | null) => void;
  registerOverlay: (dismiss: () => void) => () => void;
  hasActiveOverlay: () => boolean;
  dismissTopOverlay: () => boolean;
  consumeClosedFocus: () => HTMLElement | null;
};

const ModalSurfaceContext = React.createContext<ModalSurfaceContextValue | null>(null);
const ModalOverlayCountContext = React.createContext(0);

export function ModalSurfaceProvider({ children }: { children: React.ReactNode }) {
  const [host, setHost] = React.useState<HTMLDivElement | null>(null);
  const [overlayCount, setOverlayCount] = React.useState(0);
  const stackRef = React.useRef<OverlayEntry[]>([]);
  const lastClosedFocusRef = React.useRef<HTMLElement | null>(null);

  const registerOverlay = React.useCallback((dismiss: () => void) => {
    const prevFocused =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const entry: OverlayEntry = { id: Symbol(), dismiss, prevFocused };
    stackRef.current = [...stackRef.current, entry];
    setOverlayCount(stackRef.current.length);
    return () => {
      const removed = stackRef.current.find((item) => item.id === entry.id);
      stackRef.current = stackRef.current.filter((item) => item.id !== entry.id);
      if (stackRef.current.length === 0 && removed) {
        lastClosedFocusRef.current = removed.prevFocused;
      }
      setOverlayCount(stackRef.current.length);
    };
  }, []);

  const hasActiveOverlay = React.useCallback(() => stackRef.current.length > 0, []);

  const dismissTopOverlay = React.useCallback(() => {
    const top = stackRef.current[stackRef.current.length - 1];
    if (!top) return false;
    top.dismiss();
    return true;
  }, []);

  const consumeClosedFocus = React.useCallback(() => {
    const el = lastClosedFocusRef.current;
    lastClosedFocusRef.current = null;
    return el;
  }, []);

  const value = React.useMemo(
    () => ({
      host,
      setHost,
      registerOverlay,
      hasActiveOverlay,
      dismissTopOverlay,
      consumeClosedFocus,
    }),
    [host, registerOverlay, hasActiveOverlay, dismissTopOverlay, consumeClosedFocus],
  );

  return (
    <ModalSurfaceContext.Provider value={value}>
      <ModalOverlayCountContext.Provider value={overlayCount}>
        {children}
      </ModalOverlayCountContext.Provider>
    </ModalSurfaceContext.Provider>
  );
}

export function useModalSurface() {
  return React.useContext(ModalSurfaceContext);
}

export function ModalSurfaceBody({ className, children, ...props }: React.ComponentProps<"div">) {
  const overlayCount = React.useContext(ModalOverlayCountContext);
  const active = overlayCount > 0;
  return (
    <div
      data-slot="modal-surface-body"
      inert={active || undefined}
      aria-hidden={active || undefined}
      className={className}
      {...props}
    >
      {children}
    </div>
  );
}

export function ModalInlineOverlayHost() {
  const surface = useModalSurface();
  const overlayCount = React.useContext(ModalOverlayCountContext);
  const hostRef = React.useRef<HTMLDivElement | null>(null);
  const active = overlayCount > 0;
  const dismissTopOverlay = surface?.dismissTopOverlay;
  const consumeClosedFocus = surface?.consumeClosedFocus;

  React.useEffect(() => {
    const hostEl = hostRef.current;
    if (!hostEl || overlayCount === 0 || !dismissTopOverlay) return;

    const candidates = hostEl.querySelectorAll<HTMLElement>(
      '[data-slot="inline-overlay-initial-focus"]',
    );
    const initialFocus = candidates[candidates.length - 1] ?? hostEl;
    initialFocus.focus();

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      dismissTopOverlay();
    };
    document.addEventListener("keydown", onKeyDown, true);

    return () => {
      document.removeEventListener("keydown", onKeyDown, true);
    };
  }, [overlayCount, dismissTopOverlay]);

  React.useEffect(() => {
    if (!active || !consumeClosedFocus) return;
    const popup = hostRef.current?.parentElement ?? null;
    return () => {
      const prev = consumeClosedFocus();
      if (prev?.isConnected && popup?.contains(prev)) {
        prev.focus();
      }
    };
  }, [active, consumeClosedFocus]);

  if (!surface) return null;
  return (
    <div
      ref={(el) => {
        hostRef.current = el;
        surface.setHost(el);
      }}
      role="presentation"
      tabIndex={-1}
      data-slot="modal-inline-overlay-host"
      onClick={(e) => {
        if (e.target === e.currentTarget) {
          surface.dismissTopOverlay();
        }
      }}
      className={
        active
          ? "absolute inset-0 z-20 flex items-center justify-center overflow-y-auto rounded-[inherit] bg-popover/95 p-6 outline-none"
          : "hidden"
      }
    />
  );
}
