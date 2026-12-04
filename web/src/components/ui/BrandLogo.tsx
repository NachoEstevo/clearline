import React from "react";

interface BrandLogoProps {
  className?: string;
}

/**
 * Custom geometric Clearline mark paired with Wise-inspired typography.
 */
export function BrandLogo({ className = "" }: BrandLogoProps) {
  return (
    <div className={`inline-flex shrink-0 items-center gap-2.5 select-none ${className}`}>
      <span className="flex h-9 w-9 items-center justify-center rounded-xl bg-wise-bright text-wise-forest shadow-xs ring-1 ring-wise-forest/10">
        <svg
          width="20"
          height="20"
          viewBox="0 0 24 24"
          fill="none"
          aria-hidden="true"
          xmlns="http://www.w3.org/2000/svg"
        >
          <path
            d="M4.5 7.5H15.5L19.5 3.5"
            stroke="currentColor"
            strokeWidth="2.4"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M19.5 16.5H8.5L4.5 20.5"
            stroke="currentColor"
            strokeWidth="2.4"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M7 12H17"
            stroke="currentColor"
            strokeWidth="2.4"
            strokeLinecap="round"
          />
        </svg>
      </span>
      <span className="font-display text-xl font-extrabold tracking-tight text-wise-forest">
        clearline
      </span>
    </div>
  );
}
