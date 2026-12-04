"use client";

import React, { useState } from "react";

interface TooltipProps {
  content: string;
  children: React.ReactNode;
  align?: "left" | "center" | "right";
  side?: "top" | "bottom";
}

export function Tooltip({ content, children, align = "center", side = "bottom" }: TooltipProps) {
  const [visible, setVisible] = useState(false);

  const alignClass =
    align === "left"
      ? "left-0"
      : align === "right"
        ? "right-0"
        : "left-1/2 -translate-x-1/2";

  const sideClass = side === "top" ? "bottom-full mb-2" : "top-full mt-2";

  return (
    <span
      className="relative inline-flex items-center"
      onMouseEnter={() => setVisible(true)}
      onMouseLeave={() => setVisible(false)}
      onFocus={() => setVisible(true)}
      onBlur={() => setVisible(false)}
    >
      {children}
      <span
        role="tooltip"
        className={`pointer-events-none absolute z-50 w-max max-w-[260px] rounded-xl bg-wise-forest px-3 py-2 text-xs font-medium leading-relaxed text-white shadow-lg transition-all duration-150 ${alignClass} ${sideClass} ${
          visible ? "translate-y-0 opacity-100" : "translate-y-1 opacity-0"
        }`}
      >
        {content}
      </span>
    </span>
  );
}
