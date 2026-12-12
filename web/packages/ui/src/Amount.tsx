import { useId } from "react";

// Parse editable text separately from display formatting. Never coerce a
// decimal to a JS number. The precision comes from the instrument definition.
export function units(value: string, scale: number): bigint | undefined {
  if (!/^(?:0|[1-9]\d*)(?:\.\d+)?$/.test(value) || value.replace(".", "").length > 38) return;
  const [whole, fraction = ""] = value.split(".");
  if (fraction.length > scale) return;
  return BigInt(whole + fraction.padEnd(scale, "0"));
}

export function decimal(value: bigint, scale: number) {
  if (scale === 0) return value.toString();
  const digits = (value < 0n ? -value : value).toString().padStart(scale + 1, "0");
  return `${value < 0n ? "-" : ""}${digits.slice(0, -scale)}.${digits.slice(-scale)}`;
}

export function grouped(value: string) {
  return value.replace(/^-?\d+/, (whole) => whole.replace(/\B(?=(\d{3})+(?!\d))/g, ","));
}

export function AmountText({ value, unit }: { value: string; unit: string }) {
  return (
    <span className="amount-text">
      {grouped(value)}
      <span> {unit}</span>
    </span>
  );
}

type InputProps = {
  label: string;
  unit: string;
  value: string;
  issue?: string | undefined;
  onValue: (text: string) => void;
};

export function AmountInput({ label, unit, value, issue, onValue }: InputProps) {
  const id = useId();
  return (
    <div className="amount-field">
      <label htmlFor={id}>{label}</label>
      <div>
        <input
          id={id}
          inputMode="decimal"
          type="text"
          autoComplete="off"
          spellCheck={false}
          aria-invalid={!!issue}
          aria-describedby={`${id}-detail`}
          value={value}
          onChange={(event) => onValue(event.target.value)}
        />
        <span>{unit}</span>
      </div>
      <div id={`${id}-detail`}>
        <span className="visually-hidden">单位 {unit}。</span>
        {issue && <small role="alert">{issue}</small>}
      </div>
    </div>
  );
}
