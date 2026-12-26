/** Hands over one reply piece by piece, and stops at the first byte over the limit. */
export async function drain(response: Response, limit: number, take: (piece: Uint8Array) => void) {
  const type = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
  if (!response.body || !type) throw new Error("响应内容不完整");
  const reader = response.body.getReader();
  let bytes = 0;
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) return type;
      bytes += chunk.value.byteLength;
      if (bytes > limit) throw new Error("响应过大");
      take(chunk.value);
    }
  } finally {
    await reader.cancel();
  }
}
/** Reads one reply as strict UTF-8 and stops at the first byte over the limit. */
export async function bounded(response: Response, limit: number) {
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let result = "";
  const type = await drain(response, limit, (piece) => {
    result += decoder.decode(piece, { stream: true });
  });
  return { type, body: result + decoder.decode() };
}
