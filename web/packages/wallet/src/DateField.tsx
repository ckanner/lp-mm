import type { MessageKey } from "@lpmm/contracts/wallet";
import { type ReactNode, useId } from "react";
import type { Visit } from "./Form";
import { useText } from "./text";

/** One day of the calendar. The browser brings the picker. */
export function DateField({
  visit,
  name,
  text,
  initial = "",
  wrong,
}: {
  visit: Visit;
  name: string;
  text: MessageKey;
  initial?: string;
  wrong: ReactNode;
}) {
  const { t } = useText();
  const { desk, work } = visit;
  const id = useId();
  return (
    <div className="wallet-field">
      <label htmlFor={id}>{t(text)}</label>
      <input
        id={id}
        name={name}
        type="date"
        defaultValue={desk.draft(work.view, name) || initial}
        aria-invalid={Boolean(wrong)}
        aria-describedby={wrong ? `${id}-wrong` : undefined}
        onInput={({ currentTarget }) => desk.type(work.view, name, currentTarget.value, true)}
      />
      {wrong && (
        <small id={`${id}-wrong`} className="wallet-wrong">
          {wrong}
        </small>
      )}
    </div>
  );
}

/** Half a date reads as an empty one. */
export const dateIn = (form: HTMLFormElement, name: string) => {
  const input = form.elements.namedItem(name) as HTMLInputElement;
  return input.validity.badInput ? "?" : input.value;
};
