export function downloadFilename(disposition: string | null, fallback: string): string {
  const encoded = /filename\*\s*=\s*UTF-8''([^;]+)/i.exec(disposition ?? "");
  if (encoded) {
    try {
      return safeFilename(decodeURIComponent(encoded[1]!.trim()), fallback);
    } catch {}
  }
  const plain = /filename\s*=\s*(?:"([^"]+)"|([^;]+))/i.exec(disposition ?? "");
  return safeFilename(plain?.[1] ?? plain?.[2]?.trim() ?? "", fallback);
}

function safeFilename(value: string, fallback: string): string {
  const name = value.split(/[\\/]/).pop();
  // oxlint-disable-next-line no-control-regex -- 下载文件名必须剥离控制字符。
  return name?.replace(/[\u0000-\u001f\u007f]/g, "") || fallback;
}

// external: Browsers may fail to start downloading a blob if revokeObjectURL runs synchronously after anchor.click().
export function saveDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  document.body.append(anchor);
  try {
    anchor.click();
  } finally {
    anchor.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
}
