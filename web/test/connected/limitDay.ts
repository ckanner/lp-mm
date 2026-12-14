// Mirrors the fixture's dailyRule zone. The outstanding credit hold is
// separate from the notional booked on the current business day.
const businessDate = new Intl.DateTimeFormat("en-CA", {
  timeZone: "Asia/Hong_Kong",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
});

export function expectedDaily(filledAt: string, asOf: string): string {
  const fill = Date.parse(filledAt);
  const snapshot = Date.parse(asOf);
  if (!Number.isFinite(fill) || !Number.isFinite(snapshot) || snapshot < fill) {
    throw new Error("Invalid capacity timeline");
  }
  return businessDate.format(fill) === businessDate.format(snapshot) ? "3503.5" : "0";
}
