import { vi } from "vitest";

/**
 * jsdom lays nothing out and cannot scroll. Give every element a 1024 × 600
 * px client box, a scroll height equal to its first child's style height
 * (the virtualised lists' full height), and a scrollTop that scrollTo and
 * assignment move and that fires "scroll" when it moved, so a virtualiser
 * can measure, scroll and be scrolled. Call it in beforeEach; it lasts for
 * the test file.
 */
export function installScrollBox(clientHeight = 600): void {
  const tops = new WeakMap<Element, number>();
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(1024);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(clientHeight);
  vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (this: HTMLElement) {
    return Number.parseFloat((this.firstElementChild as HTMLElement | null)?.style.height ?? "") || 0;
  });
  const setTop = (el: Element, top: number) => {
    const max = Math.max(0, el.scrollHeight - clientHeight);
    const next = Math.min(Math.max(0, top), max);
    if (next === (tops.get(el) ?? 0)) return; // as in a browser: no event when nothing moved
    tops.set(el, next);
    // Browsers fire scroll events asynchronously, never inside the write.
    queueMicrotask(() => el.dispatchEvent(new Event("scroll")));
  };
  vi.spyOn(Element.prototype, "scrollTop", "get").mockImplementation(function (this: Element) {
    return tops.get(this) ?? 0;
  });
  vi.spyOn(Element.prototype, "scrollTop", "set").mockImplementation(function (this: Element, top: number) {
    setTop(this, top);
  });
  Element.prototype.scrollTo = function (this: Element, options?: ScrollToOptions | number, y?: number) {
    setTop(this, typeof options === "number" ? (y ?? 0) : (options?.top ?? 0));
  } as Element["scrollTo"];
}
