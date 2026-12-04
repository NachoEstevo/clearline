const CURRENCY_DECIMALS: Record<string, number> = {
  USD: 2,
  EUR: 2,
  GBP: 2,
  JPY: 0,
  KWD: 3,
};

const CURRENCY_SYMBOLS: Record<string, string> = {
  USD: "$",
  EUR: "EUR ",
  GBP: "GBP ",
  JPY: "JPY ",
  KWD: "KWD ",
};

/**
 * Formats an exact integer minor-unit string using BigInt arithmetic so
 * monetary displays never suffer IEEE-754 floating-point precision loss.
 */
export function formatMinorUnits(minorStr: string | undefined | null, currency: string): string {
  if (minorStr === undefined || minorStr === null || minorStr === "") {
    return `${CURRENCY_SYMBOLS[currency] ?? `${currency} `}0.00`;
  }
  const ccy = currency.trim().toUpperCase();
  const decimals = CURRENCY_DECIMALS[ccy] ?? 2;
  const sym = CURRENCY_SYMBOLS[ccy] ?? `${ccy} `;

  let val: bigint;
  try {
    val = BigInt(minorStr.trim());
  } catch {
    return `${sym}—`;
  }
  const neg = val < BigInt(0);
  if (neg) val = -val;

  if (decimals === 0) {
    const whole = val.toString().replace(/\B(?=(\d{3})+(?!\d))/g, ",");
    return `${neg ? "-" : ""}${sym}${whole}`;
  }

  const divisor = BigInt(10) ** BigInt(decimals);
  const whole = (val / divisor).toString().replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  const frac = (val % divisor).toString().padStart(decimals, "0");
  return `${neg ? "-" : ""}${sym}${whole}.${frac}`;
}

/**
 * Formats a scaled FX rate integer string (1e8 fixed precision) as 4-6dp decimal string.
 */
export function formatScaledRate(scaledStr: string | undefined | null): string {
  if (!scaledStr || scaledStr === "0") return "1.000000";
  try {
    const val = BigInt(scaledStr.trim());
    const scale = BigInt(100_000_000);
    const whole = val / scale;
    const frac = (val % scale).toString().padStart(8, "0").slice(0, 6);
    return `${whole.toString()}.${frac}`;
  } catch {
    return "—";
  }
}

export function shortID(id: string | undefined | null): string {
  if (!id) return "—";
  if (id.length <= 14) return id;
  return `${id.slice(0, 8)}...${id.slice(-4)}`;
}

export function formatTimeShort(iso: string | undefined | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace("T", " ").slice(0, 19) + "Z";
}
