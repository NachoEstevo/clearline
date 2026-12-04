"use client";

import React, { useEffect, useRef } from "react";

interface SuccessCheckProps {
  active: boolean;
  triggerKey?: string | number;
  size?: number;
  className?: string;
}

/**
 * Verbatim transitions.dev 10-success-check.md component with dynamic
 * path.getTotalLength() calibration and reflow replay.
 */
export function SuccessCheck({
  active,
  triggerKey = 0,
  size = 20,
  className = "",
}: SuccessCheckProps) {
  const wrapRef = useRef<HTMLSpanElement | null>(null);

  useEffect(() => {
    const wrapper = wrapRef.current;
    if (!wrapper) return;
    const path = wrapper.querySelector("svg path") as SVGPathElement | null;
    if (path && typeof path.getTotalLength === "function") {
      const len = Math.ceil(path.getTotalLength()) + 1;
      path.style.strokeDasharray = String(len);
      if (!active) {
        path.style.strokeDashoffset = String(len);
      }
    }

    if (active) {
      wrapper.setAttribute("data-state", "out");
      void wrapper.offsetWidth;
      wrapper.setAttribute("data-state", "in");
    } else {
      wrapper.setAttribute("data-state", "out");
    }
  }, [active, triggerKey]);

  return (
    <span
      ref={wrapRef}
      className={`t-success-check ${className}`}
      data-state={active ? "in" : "out"}
      aria-hidden="true"
    >
      <svg width={size} height={size} viewBox="0 0 24 24" fill="none">
        <path
          d="M5 13L9.5 17.5L19 7"
          stroke="currentColor"
          strokeWidth="2.5"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </svg>
    </span>
  );
}
