import type { Currency } from "@lpmm/contracts/wallet";
import { memo } from "react";
import type { Quote } from "./conversion";
import { formatMoney } from "./format";
import { useText } from "./text";

/** From here on the end is announced. */
const soon = 5;

/** What the customer gives and gets, as it is shown and read out. */
export const summaryOf = ({
  fromAmount,
  fromCurrency,
  toAmount,
  toCurrency,
}: Pick<Quote, "fromAmount" | "fromCurrency" | "toAmount" | "toCurrency">) => ({
  paid: formatMoney(fromAmount, fromCurrency as Currency),
  got: formatMoney(toAmount, toCurrency as Currency),
});

export function Countdown({ seconds }: { seconds: number }) {
  const { t } = useText();
  return (
    <p className="convert-left" role="timer" data-soon={seconds <= soon}>
      {t("convert.left", { seconds: `${seconds}` })}
    </p>
  );
}

/**
 * Three times and no more: the quote is there, it is about to expire, it is gone. The seconds
 * themselves are not read out. It stays on the page all the time, or nobody would hear it.
 */
export const Announcement = memo(
  function Announcement({
    offer,
    seconds,
    ended,
  }: {
    offer: Readonly<{ quote: Quote; seconds: number }> | undefined;
    seconds: number;
    ended: "late" | "changed" | undefined;
    /** A request is under way. What was said last stays, and is not said again after it. */
    held: boolean;
  }) {
    const { t } = useText();
    let text = ended ? t(`convert.${ended}`) : "";
    if (offer)
      text =
        seconds <= soon && offer.seconds > soon
          ? t("convert.soon")
          : t("convert.arrived", { ...summaryOf(offer.quote), seconds: `${offer.seconds}` });
    return (
      <p className="visually-hidden" role="status">
        {text}
      </p>
    );
  },
  (_, { held }) => held,
);
