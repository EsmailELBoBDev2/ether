import { Drawer as AppKitDrawer, Spinner, type DrawerProps, cn } from "@braedonsaunders/appkit-ui";
import {
  Suspense,
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useRef,
  type ReactNode,
} from "react";
import { t } from "../i18n";
import { useDrawerTitle } from "../lib/document-title";
import { useMediaQuery } from "../lib/hooks";

const DrawerContext = createContext(false);

/** Reset any horizontal scroll introduced by off-screen focus during drawer transitions. */
export function resetShellHorizontalScroll() {
  if (typeof window === "undefined" || typeof document === "undefined") return;
  if (window.scrollX !== 0) window.scrollTo(0, window.scrollY);
  if (document.documentElement.scrollLeft !== 0) document.documentElement.scrollLeft = 0;
  if (document.body.scrollLeft !== 0) document.body.scrollLeft = 0;
  for (const el of document.querySelectorAll<HTMLElement>(
    ".ether-shell > div, .ether-shell > div > div, .ether-shell main, [data-workspace-scroll]",
  )) {
    if (el.scrollLeft !== 0) el.scrollLeft = 0;
  }
}

/** Associate AppKit's visible record title with the dialog's accessible name. */
function RecordTitle({ children }: { children: ReactNode }) {
  const id = useId();
  const ref = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    const dialog = ref.current?.closest('[role="dialog"]');
    if (dialog) dialog.setAttribute("aria-labelledby", id);
  }, [id]);
  return (
    <span ref={ref} id={id}>
      {children}
    </span>
  );
}

/**
 * AppKit Drawer mounts its portal after a mounted-state flip, then focuses
 * `[autofocus] ?? firstFocusable` on a 0ms timer. Mark and focus the
 * non-outlined body container via ref callback so header buttons (like
 * Fullscreen or ⋯) never receive an unintended initial focus ring, while
 * respecting any explicit autoFocus input or `[autofocus]` target in the body.
 */
function DrawerBodyFocus() {
  const ref = useCallback((el: HTMLSpanElement | null) => {
    const body = el?.parentElement;
    if (!body) return;
    const dialog = body.closest<HTMLElement>('[role="dialog"]');
    if (dialog?.contains(document.activeElement)) return;
    const preferred = body.querySelector<HTMLElement>("[autofocus]");
    if (preferred && preferred !== body) {
      preferred.focus({ preventScroll: true });
      return;
    }
    body.tabIndex = -1;
    body.classList.add("outline-none");
    body.setAttribute("autofocus", "");
    body.focus({ preventScroll: true });
  }, []);
  return <span ref={ref} hidden aria-hidden="true" />;
}

/** Preserve AppKit focus, scroll and Escape handling when editors open a child drawer. */
export function Drawer({
  title,
  documentTitle,
  stacked,
  disableFullscreen,
  bodyClassName,
  panelClassName,
  onExitComplete,
  children,
  ...props
}: DrawerProps & {
  /** When set, appends this title to the browser tab title while the drawer is open. */
  documentTitle?: string | null;
}) {
  const nested = useContext(DrawerContext);
  const isPhone = useMediaQuery("(max-width: 767px), (max-height: 512px)");
  useDrawerTitle(props.open ? documentTitle : null);
  useEffect(() => {
    if (!props.open) {
      resetShellHorizontalScroll();
      return;
    }
    const timer = window.setTimeout(resetShellHorizontalScroll, 0);
    return () => {
      window.clearTimeout(timer);
      resetShellHorizontalScroll();
      if (typeof requestAnimationFrame === "function") {
        requestAnimationFrame(resetShellHorizontalScroll);
      }
    };
  }, [props.open]);
  return (
    <DrawerContext.Provider value={true}>
      <AppKitDrawer
        {...props}
        stacked={stacked ?? nested}
        disableFullscreen={disableFullscreen ?? isPhone}
        onExitComplete={() => {
          resetShellHorizontalScroll();
          onExitComplete?.();
        }}
        bodyClassName={cn(
          "[&_fieldset]:min-w-0",
          bodyClassName ?? "overflow-y-auto px-4 py-4 sm:px-6 sm:py-5",
        )}
        panelClassName={cn(
          "ether-drawer-panel focus:outline-none [&>footer:empty]:hidden [&>footer:has(>div:only-child:empty)]:hidden",
          panelClassName,
        )}
        title={<RecordTitle>{title ?? t("Editor")}</RecordTitle>}
      >
        <Suspense
          fallback={
            <div className="grid min-h-32 flex-1 place-items-center p-6">
              <Spinner size={20} label={t("Loading editor")} />
            </div>
          }
        >
          {children}
        </Suspense>
        <DrawerBodyFocus />
      </AppKitDrawer>
    </DrawerContext.Provider>
  );
}
