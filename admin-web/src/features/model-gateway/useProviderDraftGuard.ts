import { type FocusEvent, type MouseEvent, type PointerEvent, useRef } from "react";

import type { GatewayPreset } from "~/features/model-gateway/api";
import {
  bindDraftKeyBinding,
  type DraftKeyBinding,
  type DraftUrls,
  EMPTY_KEY_BINDING,
  isCurrentAsyncEpoch,
  type ProviderDraftState,
  reconcileDraftKeyBinding,
  transitionBlurReconcile,
} from "~/features/model-gateway/providerDraft";

export function useProviderDraftGuard() {
  const contextEpochRef = useRef(0);
  const keyBindingRef = useRef<DraftKeyBinding>(EMPTY_KEY_BINDING);
  const blurClearedKeysRef = useRef(false);
  const blurClearedTargetRef = useRef<HTMLButtonElement | null>(null);
  const pointerDownButtonRef = useRef<HTMLButtonElement | null>(null);

  const resetBlurKeyGuard = () => {
    blurClearedKeysRef.current = false;
    blurClearedTargetRef.current = null;
  };

  const getEpoch = () => contextEpochRef.current;

  const setEpoch = (nextEpoch?: number) => {
    const resolved = nextEpoch ?? contextEpochRef.current + 1;
    contextEpochRef.current = resolved;
    return resolved;
  };

  const isEpochCurrent = (epoch: number) => isCurrentAsyncEpoch(epoch, contextEpochRef.current);

  const getKeyBinding = () => keyBindingRef.current;

  const setKeyBinding = (binding: DraftKeyBinding) => {
    keyBindingRef.current = binding;
  };

  const clearKeyBinding = () => {
    keyBindingRef.current = EMPTY_KEY_BINDING;
  };

  const bindKeyDestinationsIfUnbound = (
    editing: boolean,
    urls: DraftUrls,
    presetId: string | null,
    regionId: string | null,
    upstreamProvider?: GatewayPreset["upstream_provider"],
  ) => {
    if (editing || keyBindingRef.current.origins !== null) return;
    keyBindingRef.current = bindDraftKeyBinding(
      keyBindingRef.current,
      urls,
      presetId,
      regionId,
      upstreamProvider,
    );
  };

  const reconcileKeysForUrls = (
    editing: boolean,
    hasDraftKey: boolean,
    nextUrls: DraftUrls,
    clearDraftKeysUi: () => void,
    opts?: {
      nextPresetPlan?: string | null;
      presetOrPlanSwitched?: boolean;
      upstreamProvider?: GatewayPreset["upstream_provider"];
      allowPendingVersionPrefix?: boolean;
    },
  ): boolean => {
    if (editing) return false;
    const { binding, shouldClearKeys } = reconcileDraftKeyBinding(
      keyBindingRef.current,
      hasDraftKey,
      nextUrls,
      opts,
    );
    keyBindingRef.current = binding;
    if (shouldClearKeys) {
      clearDraftKeysUi();
    }
    return shouldClearKeys;
  };

  const handleUrlInputBlur = (draftState: ProviderDraftState, clearDraftKeysUi: () => void) => {
    const clickedBtn = pointerDownButtonRef.current;
    pointerDownButtonRef.current = null;
    const res = transitionBlurReconcile(draftState);
    keyBindingRef.current = res.state.keyBinding;
    if (res.clearedKeys) {
      clearDraftKeysUi();
      // Arm one-shot click guard only for pointer-caused blur; keyboard Tab clears the key without swallowing Enter.
      if (clickedBtn) {
        blurClearedTargetRef.current = clickedBtn;
        blurClearedKeysRef.current = true;
      } else {
        resetBlurKeyGuard();
      }
    }
  };

  const consumeKeyClearGuard = (
    editing: boolean,
    hasDraftKey: boolean,
    urls: DraftUrls,
    upstreamProvider: GatewayPreset["upstream_provider"] | undefined,
    clearDraftKeysUi: () => void,
    clickedBtn?: HTMLButtonElement | null,
  ): boolean => {
    if (blurClearedKeysRef.current) {
      const expectedBtn = blurClearedTargetRef.current;
      resetBlurKeyGuard();
      if (!expectedBtn || !clickedBtn || expectedBtn === clickedBtn) {
        return true;
      }
    }
    return reconcileKeysForUrls(editing, hasDraftKey, urls, clearDraftKeysUi, {
      upstreamProvider,
    });
  };

  const sheetCaptureProps = {
    onPointerDownCapture: (e: PointerEvent<HTMLDivElement>) => {
      const btn = e.target instanceof HTMLElement ? e.target.closest("button") : null;
      pointerDownButtonRef.current = btn;
      if (!btn) resetBlurKeyGuard();
    },
    onMouseDownCapture: (e: MouseEvent<HTMLDivElement>) => {
      const btn = e.target instanceof HTMLElement ? e.target.closest("button") : null;
      if (btn) pointerDownButtonRef.current = btn;
    },
    onKeyDownCapture: () => {
      pointerDownButtonRef.current = null;
      resetBlurKeyGuard();
    },
    onFocusCapture: (e: FocusEvent<HTMLDivElement>) => {
      if (!(e.target instanceof HTMLElement) || !e.target.closest("button")) {
        resetBlurKeyGuard();
      }
    },
  };

  return {
    resetBlurKeyGuard,
    getEpoch,
    setEpoch,
    isEpochCurrent,
    getKeyBinding,
    setKeyBinding,
    clearKeyBinding,
    bindKeyDestinationsIfUnbound,
    reconcileKeysForUrls,
    handleUrlInputBlur,
    consumeKeyClearGuard,
    sheetCaptureProps,
  };
}
