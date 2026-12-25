import { drain } from "./reply";

// A picture is at most 1600 by 1600 pixels of three bytes each.
const limit = 8 * 1024 * 1024;

/** What the server says about the picture, before anybody has checked it. */
export type Sheet = Readonly<{ pages: string; plain: string; expiresAt: string }>;

/**
 * Turns a picture into an address that holds all of it. It is never a file, and the
 * browser has nothing that it could keep or that would need to be taken back.
 */
export async function picture(response: Response) {
  let raw = "";
  await drain(response, limit, (piece) => {
    // A call takes only so many arguments.
    for (let at = 0; at < piece.length; at += 32768)
      raw += String.fromCharCode(...piece.subarray(at, at + 32768));
  });
  if (!raw.startsWith("\x89PNG\r\n\x1a\n")) throw new Error("响应类型不符");
  const says = (name: string) => response.headers.get(name) ?? "";
  return {
    status: response.status,
    body: `data:image/png;base64,${btoa(raw)}`,
    sheet: {
      pages: says("X-Page-Count"),
      plain: says("X-Page-Plain"),
      expiresAt: says("X-Page-Expires"),
    },
  };
}
