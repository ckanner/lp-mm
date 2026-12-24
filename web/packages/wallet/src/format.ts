import { type Currency, formatAmount, type Locale } from "@lpmm/contracts/wallet";
import { grouped } from "@lpmm/ui/Amount";

/** An exact decimal amount with its unit, such as "1,250.00 USD". */
export function formatMoney(value: string, currency: Currency): string {
  return `${grouped(formatAmount(value, currency))} ${currency}`;
}

/** A server instant in the reader's own zone, which is always named last. */
export function formatTime(value: string, locale: Locale, zone?: string): string {
  const parts = new Intl.DateTimeFormat(locale, {
    timeZone: zone,
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
    timeZoneName: "short",
  }).formatToParts(new Date(value));
  const name = (part: Intl.DateTimeFormatPart) => part.type === "timeZoneName";
  const text = parts.map((part) => (name(part) ? "" : part.value)).join("");
  return `${text.replace(/\s+/g, " ").trim()} ${parts.find(name)?.value}`;
}

/** A remaining time such as "0:59" or "23:59:59". */
export function formatLeft(seconds: number): string {
  const [hours, minutes, rest] = [seconds / 3600, (seconds / 60) % 60, seconds % 60].map((part) =>
    String(Math.floor(part)),
  ) as [string, string, string];
  const tail = rest.padStart(2, "0");
  return hours === "0" ? `${minutes}:${tail}` : `${hours}:${minutes.padStart(2, "0")}:${tail}`;
}
