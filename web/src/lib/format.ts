const CURRENCY_DECIMALS: Record<string, number> = {
  USD: 2,
  EUR: 2,
  GBP: 2,
  JPY: 0,
  KWD: 3,
};

const CURRENCY_SYMBOLS: Record<string, string> = {
  USD: "$",
  EUR: "€",
  GBP: "£",
  JPY: "¥",
  KWD: "KD ",
};

const MAX_INT64_MINOR = BigInt("9223372036854775807");

export function currencyDecimals(currency: string): number {
  return CURRENCY_DECIMALS[currency.trim().toUpperCase()] ?? 2;
}

export function currencySymbol(currency: string): string {
  const ccy = currency.trim().toUpperCase();
  return CURRENCY_SYMBOLS[ccy] ?? `${ccy} `;
}

/**
 * Formats an exact integer minor-unit string using BigInt arithmetic so
 * monetary displays never suffer IEEE-754 floating-point precision loss.
 */
export function formatMinorUnits(minorStr: string | undefined | null, currency: string): string {
  const ccy = currency.trim().toUpperCase();
  const decimals = currencyDecimals(ccy);
  const sym = currencySymbol(ccy);

  if (minorStr === undefined || minorStr === null || minorStr === "") {
    return decimals === 0 ? `${sym}0` : `${sym}0.${"0".repeat(decimals)}`;
  }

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
 * Converts a human-readable decimal input (e.g. "100.00" EUR, "1,250.50" USD, or "5000" JPY)
 * to exact positive signed-int64 minor units using string + BigInt math only.
 * Rejects ambiguous decimal commas (e.g. "1,50"), negative/zero, over-precision, or int64 overflow.
 */
export function parseDecimalToMinorUnits(input: string, currency: string): string | null {
  const trimmed = input.trim();
  if (!trimmed) return null;

  const groupedMatch = /^(\d{1,3}(?:,\d{3})+)(?:\.(\d*))?$/.exec(trimmed);
  const plainMatch = /^(\d+)(?:\.(\d*))?$/.exec(trimmed);
  const match = groupedMatch || plainMatch;
  if (!match) return null;

  const wholePart = match[1].replace(/,/g, "");
  const fracPart = match[2] ?? "";
  const decimals = currencyDecimals(currency);

  if (decimals === 0) {
    if (fracPart.length > 0) return null;
    const val = BigInt(wholePart);
    return val > BigInt(0) && val <= MAX_INT64_MINOR ? val.toString() : null;
  }

  if (fracPart.length > decimals) return null;

  const paddedFrac = fracPart.padEnd(decimals, "0");
  const minor = BigInt(wholePart) * (BigInt(10) ** BigInt(decimals)) + BigInt(paddedFrac || "0");
  if (minor <= BigInt(0) || minor > MAX_INT64_MINOR) return null;
  return minor.toString();
}

/**
 * Formats a scaled FX rate integer string (1e8 fixed precision) as 6dp decimal string.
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

export function formatRelativeOrShort(iso: string | undefined | null): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const diffSec = Math.floor((Date.now() - d.getTime()) / 1000);
  if (diffSec < 0) return formatTimeShort(iso);
  if (diffSec < 60) return `${diffSec}s ago`;
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `${diffHr}h ago`;
  return formatTimeShort(iso);
}
