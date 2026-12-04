"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { X } from "lucide-react";

interface OverlayModalProps {
  open: boolean;
  onClose: () => void;
  title: string;
  subtitle?: string;
  badge?: React.ReactNode;
  children: React.ReactNode;
  footer?: React.ReactNode;
  maxWidthClass?: string;
}

export function OverlayModal({
  open,
  onClose,
  title,
  subtitle,
  badge,
  children,
  footer,
  maxWidthClass = "max-w-xl",
}: OverlayModalProps) {
  const [rendered, setRendered] = useState(open);
  const modalRef = useRef<HTMLDivElement | null>(null);
  const scrimRef = useRef<HTMLDivElement | null>(null);
  const closeBtnRef = useRef<HTMLButtonElement | null>(null);
  const previousFocusRef = useRef<HTMLElement | null>(null);
  const closeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const getCloseMs = () => {
    if (typeof window === "undefined") return 150;
    const raw = getComputedStyle(document.documentElement).getPropertyValue("--modal-close-dur");
    const parsed = parseFloat(raw);
    return Number.isFinite(parsed) ? parsed : 150;
  };

  useEffect(() => {
    if (open) {
      if (closeTimerRef.current) {
        clearTimeout(closeTimerRef.current);
        closeTimerRef.current = null;
      }
      setRendered(true);
    } else if (rendered) {
      const modal = modalRef.current;
      const scrim = scrimRef.current;
      if (modal) {
        modal.classList.remove("is-open");
        modal.classList.add("is-closing");
      }
      if (scrim) {
        scrim.classList.remove("is-open");
        scrim.classList.add("is-closing");
      }
      const closeMs = getCloseMs();
      closeTimerRef.current = setTimeout(() => {
        if (modal) modal.classList.remove("is-closing");
        if (scrim) scrim.classList.remove("is-closing");
        setRendered(false);
        closeTimerRef.current = null;
      }, closeMs);
    }
    return () => {
      if (closeTimerRef.current) {
        clearTimeout(closeTimerRef.current);
        closeTimerRef.current = null;
      }
    };
  }, [open, rendered]);

  useEffect(() => {
    if (!rendered || !open) return;
    const raf = requestAnimationFrame(() => {
      const modal = modalRef.current;
      const scrim = scrimRef.current;
      if (modal) {
        modal.classList.remove("is-closing");
        modal.classList.add("is-open");
      }
      if (scrim) {
        scrim.classList.remove("is-closing");
        scrim.classList.add("is-open");
      }
    });
    return () => cancelAnimationFrame(raf);
  }, [rendered, open]);

  useEffect(() => {
    if (!open) return;
    previousFocusRef.current = document.activeElement as HTMLElement | null;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const focusTimer = setTimeout(() => {
      closeBtnRef.current?.focus();
    }, 0);
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    document.addEventListener("keydown", handleKey);
    return () => {
      clearTimeout(focusTimer);
      document.body.style.overflow = prevOverflow;
      document.removeEventListener("keydown", handleKey);
      previousFocusRef.current?.focus?.();
    };
  }, [open, onClose]);

  const handleBackdropClick = useCallback(
    (e: React.MouseEvent<HTMLDivElement>) => {
      if (e.target === e.currentTarget) {
        onClose();
      }
    },
    [onClose],
  );

  if (!rendered || typeof document === "undefined") return null;

  return createPortal(
    <div
      ref={scrimRef}
      onMouseDown={handleBackdropClick}
      className="t-scrim fixed inset-0 z-[100] flex items-center justify-center bg-wise-ink/40 p-4 backdrop-blur-[2px] sm:p-6"
    >
      <div
        ref={modalRef}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        className={`t-modal flex max-h-[88vh] w-full flex-col overflow-hidden rounded-3xl border border-wise-border bg-wise-surface shadow-2xl shadow-wise-forest/15 ${maxWidthClass}`}
      >
        <div className="flex items-start justify-between gap-4 border-b border-wise-border px-6 py-5 sm:px-7">
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2.5">
              <h2 className="font-display text-lg font-extrabold tracking-tight text-wise-forest sm:text-xl">
                {title}
              </h2>
              {badge}
            </div>
            {subtitle && <p className="mt-1 text-sm text-wise-muted">{subtitle}</p>}
          </div>
          <button
            ref={closeBtnRef}
            type="button"
            onClick={onClose}
            aria-label="Close modal"
            className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-wise-canvas text-wise-muted transition-colors hover:bg-wise-subtle hover:text-wise-forest focus:outline-none focus:ring-2 focus:ring-wise-forest/30"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="overflow-y-auto px-6 py-6 sm:px-7">{children}</div>

        {footer && (
          <div className="flex flex-wrap items-center justify-end gap-2.5 border-t border-wise-border bg-wise-canvas/60 px-6 py-4 sm:px-7">
            {footer}
          </div>
        )}
      </div>
    </div>,
    document.body,
  );
}
