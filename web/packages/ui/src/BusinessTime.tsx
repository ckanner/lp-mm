import { createContext, useContext } from "react";

// Only the display uses the business zone. Server instants, comparisons,
// countdowns and version checks continue to use UTC.
export function businessTime(zone: string) {
  const format = new Intl.DateTimeFormat("en-GB", {
    timeZone: zone,
    calendar: "gregory",
    numberingSystem: "latn",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hourCycle: "h23",
    fractionalSecondDigits: 3,
  });
  function at(value: string | null) {
    if (value === null || value === "未知") return "未知";
    const fields = Object.fromEntries(
      format.formatToParts(new Date(value)).map(({ type, value }) => [type, value]),
    );
    return `${fields.year}-${fields.month}-${fields.day} ${fields.hour}:${fields.minute}:${fields.second}.${fields.fractionalSecond} ${zone}`;
  }
  return { zone, at };
}

export const utcTime = businessTime("UTC");
export const BusinessTime = createContext(utcTime);
export function useBusinessTime() {
  return useContext(BusinessTime);
}
