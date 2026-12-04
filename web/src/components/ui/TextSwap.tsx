"use client";

import React, { useEffect, useRef, useState } from "react";

interface TextSwapProps {
  text: string;
  className?: string;
}

/**
 * Verbatim three-phase text swap per transitions.dev 04-text-states-swap.md,
 * guarded against rapid state flips faster than --text-swap-dur.
 */
export function TextSwap({ text, className = "" }: TextSwapProps) {
  const [displayed, setDisplayed] = useState(text);
  const displayedRef = useRef(text);
  const elRef = useRef<HTMLSpanElement | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const firstRender = useRef(true);

  useEffect(() => {
    if (firstRender.current) {
      firstRender.current = false;
      displayedRef.current = text;
      setDisplayed(text);
      return;
    }

    const el = elRef.current;
    if (timerRef.current) {
      clearTimeout(timerRef.current);
      timerRef.current = null;
    }

    if (text === displayedRef.current) {
      el?.classList.remove("is-exit", "is-enter-start");
      return;
    }

    if (!el) {
      displayedRef.current = text;
      setDisplayed(text);
      return;
    }

    const raw = getComputedStyle(document.documentElement).getPropertyValue("--text-swap-dur");
    const dur = parseFloat(raw) || 150;

    el.classList.remove("is-enter-start");
    el.classList.add("is-exit");
    timerRef.current = setTimeout(() => {
      timerRef.current = null;
      displayedRef.current = text;
      setDisplayed(text);
      el.classList.remove("is-exit");
      el.classList.add("is-enter-start");
      void el.offsetHeight;
      el.classList.remove("is-enter-start");
    }, dur);

    return () => {
      if (timerRef.current) {
        clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, [text]);

  return (
    <span ref={elRef} className={`t-text-swap ${className}`}>
      {displayed}
    </span>
  );
}
