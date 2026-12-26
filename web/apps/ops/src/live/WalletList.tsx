import { type ReactNode, useLayoutEffect, useRef, useState } from "react";
import type { Desk } from "./navigation";
import type { WalletPage } from "./walletWrites";

/**
 * A list that stays where it was, with its page and its filter, while one of its records
 * is open. Going back leads to the button that opened it.
 */
export function WalletList({
  desk,
  page,
  allowed,
  detail,
  children,
}: {
  desk: Desk;
  page: WalletPage;
  allowed: boolean;
  detail: (id: string, back: () => void) => ReactNode;
  children: (open: (id: string, button: HTMLElement) => void) => ReactNode;
}) {
  const [id, select] = useState(allowed ? desk.target : "");
  const origin = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    if (!id) origin.current?.focus();
  }, [id]);
  // After a decision the list was never read. The shell starts it anew, without the receipt.
  if (id && id === desk.target) return detail(id, () => desk.open(page));
  return (
    <>
      <div hidden={!!id}>
        {children((next, button) => {
          origin.current = button;
          select(next);
        })}
      </div>
      {id && detail(id, () => select(""))}
    </>
  );
}
