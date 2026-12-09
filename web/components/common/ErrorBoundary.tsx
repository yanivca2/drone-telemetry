"use client";

import { Component, type ErrorInfo, type ReactNode } from "react";

/**
 * Shows fallback instead of children once rendering them threw, so one
 * broken view does not take the whole page down. The error is logged.
 */
export class ErrorBoundary extends Component<{ fallback: ReactNode; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError(): { failed: boolean } {
    return { failed: true };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    console.error("A view failed to render:", error, info.componentStack);
  }

  render(): ReactNode {
    return this.state.failed ? this.props.fallback : this.props.children;
  }
}
