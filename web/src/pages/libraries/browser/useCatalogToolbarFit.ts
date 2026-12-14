import { useLayoutEffect, useRef } from "react";

const ACTIONS = ["find", "add", "viewers"] as const;
export type CatalogToolbarCollapsible = (typeof ACTIONS)[number];
const COMPACT = ["", "find", "find add", "find add viewers", "find add viewers search"];
const EXPAND_MARGIN = 6;

export function useCatalogToolbarFit(enabled: boolean) {
  const ref = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    const toolbar = ref.current;
    const controls = toolbar?.querySelector<HTMLElement>(".catalog-query-controls");
    const search = toolbar?.querySelector<HTMLElement>(".catalog-unified-search");
    if (!enabled || !toolbar || !controls || !search || typeof ResizeObserver === "undefined") {
      return;
    }

    let frame = 0;
    let level = 0;
    let scroll = false;
    const schedule = () => {
      if (!frame) frame = requestAnimationFrame(measure);
    };

    const measure = () => {
      frame = 0;
      const style = getComputedStyle(toolbar);
      const gap = parseFloat(style.columnGap);
      const defaultLevel = Number(style.getPropertyValue("--catalog-toolbar-default"));
      const available = toolbar.clientWidth;
      const controlsWidth = controls.getBoundingClientRect().width;
      const searchWidth = search.getBoundingClientRect().width;
      // A visible tooltip can contribute to scrollWidth. Check the in-flow widths too.
      const overflowing =
        toolbar.scrollWidth > available && controlsWidth + gap + searchWidth > available;
      let required = controlsWidth + gap + parseFloat(getComputedStyle(search).flexBasis);

      // Both versions of each action keep their intrinsic width inside clipped grid tracks.
      // This gives us the width of every state in one read, even when labels are hidden.
      const savings = ACTIONS.map((name) => {
        const action = controls.querySelector(`[data-catalog-collapse="${name}"]`);
        const label = action?.querySelector<HTMLElement>(".catalog-action-label > span");
        const iconTrack = action?.querySelector<HTMLElement>(".catalog-action-icon");
        const icon = iconTrack?.firstElementChild;
        if (!label || !iconTrack || !icon) return 0;
        const difference =
          parseFloat(getComputedStyle(label).width) - parseFloat(getComputedStyle(icon).width);
        if (iconTrack.clientWidth > 0) required += difference;
        return difference;
      });

      let nextLevel = 0;
      const fits = () => required + (nextLevel < level ? EXPAND_MARGIN : 0) <= available;
      for (const saving of savings) {
        if (nextLevel >= defaultLevel && fits()) break;
        required -= saving;
        nextLevel++;
      }
      if (nextLevel === ACTIONS.length && !fits()) nextLevel++;

      const searchCanShrink = COMPACT.length - 1;
      if (overflowing && nextLevel <= level && level < searchCanShrink) nextLevel = level + 1;
      // Keep the whole row reachable in a window narrower than its minimum width.
      const nextScroll = overflowing && level === searchCanShrink && nextLevel === level;
      if (nextLevel === level && nextScroll === scroll) return;

      frame = requestAnimationFrame(() => {
        frame = 0;
        level = nextLevel;
        scroll = nextScroll;
        toolbar.dataset.compact = COMPACT[level];
        toolbar.toggleAttribute("data-toolbar-scroll", scroll);
        schedule();
      });
    };

    const sizes = new ResizeObserver(schedule);
    sizes.observe(toolbar);
    sizes.observe(controls);
    const content = new MutationObserver(schedule);
    content.observe(controls, { childList: true, characterData: true, subtree: true });
    document.fonts?.addEventListener("loadingdone", schedule);
    schedule();
    return () => {
      cancelAnimationFrame(frame);
      sizes.disconnect();
      content.disconnect();
      document.fonts?.removeEventListener("loadingdone", schedule);
      delete toolbar.dataset.compact;
      delete toolbar.dataset.toolbarScroll;
    };
  }, [enabled]);

  return ref;
}
