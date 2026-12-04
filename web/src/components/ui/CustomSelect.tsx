"use client";

import React, { useCallback, useEffect, useId, useRef, useState } from "react";
import { Check, ChevronDown } from "lucide-react";

export interface CustomSelectOption {
  value: string;
  label: string;
  sublabel?: string;
  badge?: string;
  disabled?: boolean;
}

interface CustomSelectProps {
  value: string;
  onChange: (value: string) => void;
  options: CustomSelectOption[];
  placeholder?: string;
  ariaLabel?: string;
  origin?: "top-left" | "top-center" | "top-right";
  className?: string;
  disabled?: boolean;
}

export function CustomSelect({
  value,
  onChange,
  options,
  placeholder = "Select option",
  ariaLabel,
  origin = "top-center",
  className = "",
  disabled = false,
}: CustomSelectProps) {
  const [open, setOpen] = useState(false);
  const [highlightedIdx, setHighlightedIdx] = useState<number>(-1);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const closeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const listboxId = useId();

  const selectedOption = options.find((o) => o.value === value) || null;

  const getCloseDurMs = () => {
    if (typeof window === "undefined") return 150;
    const raw = getComputedStyle(document.documentElement).getPropertyValue("--dropdown-close-dur");
    const parsed = parseFloat(raw);
    return Number.isFinite(parsed) ? parsed : 150;
  };

  const openMenu = useCallback(() => {
    if (disabled) return;
    if (closeTimerRef.current) {
      clearTimeout(closeTimerRef.current);
      closeTimerRef.current = null;
    }
    const el = menuRef.current;
    if (el) {
      el.classList.remove("is-closing");
      el.classList.add("is-open");
    }
    const currentIdx = options.findIndex((o) => o.value === value && !o.disabled);
    setHighlightedIdx(currentIdx >= 0 ? currentIdx : options.findIndex((o) => !o.disabled));
    setOpen(true);
  }, [disabled, options, value]);

  const closeMenu = useCallback(() => {
    const el = menuRef.current;
    if (el) {
      el.classList.remove("is-open");
      el.classList.add("is-closing");
      if (closeTimerRef.current) clearTimeout(closeTimerRef.current);
      closeTimerRef.current = setTimeout(() => {
        el.classList.remove("is-closing");
        closeTimerRef.current = null;
      }, getCloseDurMs());
    }
    setOpen(false);
  }, []);

  useEffect(() => {
    const el = menuRef.current;
    if (el) {
      el.inert = !open;
    }
  }, [open]);

  useEffect(() => {
    return () => {
      if (closeTimerRef.current) clearTimeout(closeTimerRef.current);
    };
  }, []);

  useEffect(() => {
    if (!open) return;
    const handlePointerDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        closeMenu();
      }
    };
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        closeMenu();
      }
    };
    document.addEventListener("mousedown", handlePointerDown);
    document.addEventListener("keydown", handleKey);
    return () => {
      document.removeEventListener("mousedown", handlePointerDown);
      document.removeEventListener("keydown", handleKey);
    };
  }, [open, closeMenu]);

  const moveHighlight = (delta: 1 | -1) => {
    if (options.length === 0) return;
    let next = highlightedIdx;
    for (let i = 0; i < options.length; i++) {
      next = (next + delta + options.length) % options.length;
      if (!options[next].disabled) {
        setHighlightedIdx(next);
        break;
      }
    }
  };

  const handleTriggerKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (disabled) return;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      if (!open) openMenu();
      else moveHighlight(1);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      if (!open) openMenu();
      else moveHighlight(-1);
    } else if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      if (!open) {
        openMenu();
      } else if (highlightedIdx >= 0 && options[highlightedIdx] && !options[highlightedIdx].disabled) {
        onChange(options[highlightedIdx].value);
        closeMenu();
      } else {
        closeMenu();
      }
    }
  };

  return (
    <div ref={containerRef} className={`relative ${className}`}>
      <button
        type="button"
        disabled={disabled}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={listboxId}
        aria-label={ariaLabel}
        onClick={() => (open ? closeMenu() : openMenu())}
        onKeyDown={handleTriggerKeyDown}
        className={`flex h-11 w-full items-center justify-between gap-2 rounded-xl border bg-wise-surface px-3.5 text-left text-sm transition-colors focus:outline-none ${
          open
            ? "border-wise-forest ring-2 ring-wise-bright/60"
            : "border-wise-border hover:border-wise-forest/50"
        } ${disabled ? "cursor-not-allowed opacity-60" : "cursor-pointer"}`}
      >
        <div className="flex min-w-0 flex-1 items-center gap-2">
          {selectedOption ? (
            <span className="truncate font-semibold text-wise-ink">{selectedOption.label}</span>
          ) : (
            <span className="truncate text-wise-muted">{placeholder}</span>
          )}
        </div>
        <ChevronDown
          className={`h-4 w-4 shrink-0 text-wise-muted transition-transform duration-200 ${
            open ? "rotate-180 text-wise-forest" : ""
          }`}
        />
      </button>

      <div
        ref={menuRef}
        id={listboxId}
        role="listbox"
        aria-hidden={!open}
        data-origin={origin}
        className="t-dropdown absolute left-0 right-0 top-[calc(100%+6px)] z-50 max-h-64 overflow-y-auto rounded-2xl border border-wise-border bg-wise-surface p-1.5 shadow-xl shadow-wise-forest/10"
      >
        {options.map((opt, idx) => {
          const isSelected = opt.value === value;
          const isHighlighted = idx === highlightedIdx;
          return (
            <button
              key={opt.value}
              type="button"
              role="option"
              tabIndex={open ? 0 : -1}
              aria-selected={isSelected}
              disabled={opt.disabled}
              onMouseEnter={() => setHighlightedIdx(idx)}
              onClick={() => {
                if (opt.disabled) return;
                onChange(opt.value);
                closeMenu();
              }}
              className={`flex w-full items-center justify-between gap-2.5 rounded-xl px-3 py-2 text-left text-sm transition-colors ${
                opt.disabled
                  ? "cursor-not-allowed opacity-45"
                  : isSelected
                    ? "bg-wise-subtle font-semibold text-wise-forest"
                    : isHighlighted
                      ? "bg-wise-canvas text-wise-ink"
                      : "text-wise-ink hover:bg-wise-canvas"
              }`}
            >
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <span className="truncate">{opt.label}</span>
                  {opt.badge && (
                    <span className="shrink-0 rounded-full bg-wise-bright/60 px-2 py-0.5 text-[10px] font-bold text-wise-forest">
                      {opt.badge}
                    </span>
                  )}
                </div>
                {opt.sublabel && (
                  <div className="truncate text-xs font-normal text-wise-muted">{opt.sublabel}</div>
                )}
              </div>
              <Check
                className={`h-4 w-4 shrink-0 text-wise-forest transition-opacity ${
                  isSelected ? "opacity-100" : "opacity-0"
                }`}
              />
            </button>
          );
        })}
      </div>
    </div>
  );
}
