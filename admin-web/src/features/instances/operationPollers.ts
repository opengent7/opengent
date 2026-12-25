let abortPollersHandler: (() => void) | undefined;

export function setAbortOperationPollersHandler(fn: (() => void) | undefined): void {
  abortPollersHandler = fn;
}

export function abortActiveOperationPollers(): void {
  abortPollersHandler?.();
}
