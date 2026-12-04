import React from "react";

interface BrandLogoProps {
  className?: string;
}

/**
 * Clean uppercase Wise-inspired wordmark for Clearline.
 */
export function BrandLogo({ className = "" }: BrandLogoProps) {
  return (
    <span
      className={`inline-flex shrink-0 select-none font-display text-xl font-extrabold uppercase tracking-[0.06em] text-wise-forest ${className}`}
    >
      CLEARLINE
    </span>
  );
}
