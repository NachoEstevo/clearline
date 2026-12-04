import React from "react";

const CURRENCY_META: Record<string, { symbol: string; bg: string; fg: string; name: string }> = {
  USD: { symbol: "$", bg: "bg-[#E6F4DF]", fg: "text-wise-forest", name: "US Dollar" },
  EUR: { symbol: "€", bg: "bg-[#E5EEF9]", fg: "text-[#143B70]", name: "Euro" },
  GBP: { symbol: "£", bg: "bg-[#EFE7FA]", fg: "text-[#46217C]", name: "British Pound" },
  JPY: { symbol: "¥", bg: "bg-[#FCEAE8]", fg: "text-[#8A2218]", name: "Japanese Yen" },
};

interface CurrencyBadgeProps {
  currency: string;
  size?: "sm" | "md" | "lg";
}

export function getCurrencyName(currency: string): string {
  const ccy = currency.trim().toUpperCase();
  return CURRENCY_META[ccy]?.name ?? ccy;
}

export function CurrencyBadge({ currency, size = "md" }: CurrencyBadgeProps) {
  const ccy = currency.trim().toUpperCase();
  const meta = CURRENCY_META[ccy] ?? {
    symbol: ccy.slice(0, 2),
    bg: "bg-wise-subtle",
    fg: "text-wise-forest",
    name: ccy,
  };

  const sizeClass =
    size === "sm"
      ? "h-7 w-7 text-xs"
      : size === "lg"
        ? "h-12 w-12 text-lg"
        : "h-10 w-10 text-base";

  return (
    <span
      className={`inline-flex shrink-0 items-center justify-center rounded-full font-display font-extrabold ${meta.bg} ${meta.fg} ${sizeClass}`}
      aria-hidden="true"
    >
      {meta.symbol}
    </span>
  );
}
