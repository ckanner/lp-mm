import { type Locale, type MessageKey, translate, walletValues } from "@lpmm/contracts/wallet";
import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";

const key = "lpmm:locale:wallet";
export const locales: readonly Locale[] = walletValues.locales;

type Text = Readonly<{
  locale: Locale;
  choose: (locale: Locale) => void;
  t: (key: MessageKey, params?: Readonly<Record<string, string>>) => string;
}>;

const known = (value: string | null | undefined) => locales.find((locale) => locale === value);

function stored() {
  try {
    return known(localStorage.getItem(key));
  } catch {
    // Storage may be blocked. The choice then lasts for this page only.
    return undefined;
  }
}
function follow(changed: () => void) {
  window.addEventListener("storage", changed);
  return () => window.removeEventListener("storage", changed);
}

const TextContext = createContext<Text | undefined>(undefined);

/** The reader's own choice wins over the account language, then the browser. */
export function TextProvider({ account, children }: { account?: string; children: ReactNode }) {
  const saved = useSyncExternalStore(follow, stored);
  const [chosen, setChosen] = useState<Locale>();
  const browser = navigator.language.toLowerCase().startsWith("zh") ? "zh-CN" : "en-US";
  const locale = saved ?? chosen ?? known(account) ?? browser;
  useEffect(() => {
    document.documentElement.lang = locale;
  }, [locale]);
  const text = useMemo<Text>(
    () => ({
      locale,
      choose(next) {
        setChosen(next);
        try {
          localStorage.setItem(key, next);
        } catch {
          // The state above still applies.
        }
      },
      t: (name, params) => translate(locale, name, params),
    }),
    [locale],
  );
  return <TextContext value={text}>{children}</TextContext>;
}

export function useText(): Text {
  const text = useContext(TextContext);
  if (!text) throw new Error("TextProvider is missing");
  return text;
}
