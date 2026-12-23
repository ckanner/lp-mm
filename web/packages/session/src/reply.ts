/** Reads one reply as strict UTF-8 and stops at the first byte over the limit. */
export async function bounded(response: Response, limit: number) {
  const type = response.headers.get("content-type")?.split(";")[0]?.trim().toLowerCase();
  if (!response.body || !type) throw new Error("响应内容不完整");
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  let result = "",
    bytes = 0;
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) break;
      bytes += chunk.value.byteLength;
      if (bytes > limit) throw new Error("响应过大");
      result += decoder.decode(chunk.value, { stream: true });
    }
    return { type, body: result + decoder.decode() };
  } finally {
    await reader.cancel();
  }
}
