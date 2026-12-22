import { Popover, cn } from "@braedonsaunders/appkit-ui";
import { Check, ChevronDown } from "lucide-react";
import {
  createContext,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
import type { HealthItem, HealthLevel } from "../lib/health";
import { HealthPill, healthVerdict } from "./HealthPill";
import { LEVEL_LABEL, StatusDot } from "./status";

export interface PageTab {
  key: string;
  label: string;
  count?: number;
}

/** One level of a page's tabs. */
export interface TabSet {
  tabs: readonly PageTab[];
  active: string;
  onSelect: (key: string) => void;
  ariaLabel: string;
}

/** One line of live state; `tab` names the tab it belongs to (its id by default). */
export type PageStatus = HealthItem & { tab?: string };

/**
 * The three header proposals. Only the mock console can switch them
 * (localStorage "ether.header"), for screenshots; the losing two get deleted.
 */
type Design = "centre" | "folder" | "title";
const DESIGN: Design =
  (import.meta.env.MODE === "mock" && (localStorage.getItem("ether.header") as Design)) || "centre";

// Keep the header and page content aligned across both scrolling and split pages.
export const pageGutters = "mx-auto w-full max-w-(--breakpoint-2xl) px-4 sm:px-6";

// ---- second-level tabs -----------------------------------------------------------------

interface SectionsHost {
  sections: TabSet | null;
  setSections: (sections: TabSet | null) => void;
  /** Where the active section's own buttons go: with the page's actions. */
  slot: HTMLElement | null;
  setSlot: (slot: HTMLElement | null) => void;
}
const SectionsContext = createContext<SectionsHost | null>(null);

export function PageSectionsProvider({ children }: { children: ReactNode }) {
  const [sections, setSections] = useState<TabSet | null>(null);
  const [slot, setSlot] = useState<HTMLElement | null>(null);
  const host = useMemo(() => ({ sections, setSections, slot, setSlot }), [sections, slot]);
  return <SectionsContext value={host}>{children}</SectionsContext>;
}

/** A page's second-level tabs, shown in the page header from wherever the content declares them. */
export function PageSections({ actions, ...set }: TabSet & { actions?: ReactNode }) {
  const host = useContext(SectionsContext);
  const latest = useRef(set);
  useLayoutEffect(() => {
    latest.current = set;
  });
  const setSections = host?.setSections;
  const signature = JSON.stringify([set.tabs, set.active, set.ariaLabel]);
  useLayoutEffect(() => {
    setSections?.({ ...latest.current, onSelect: (key) => latest.current.onSelect(key) });
    return () => setSections?.(null);
  }, [setSections, signature]);
  return actions && host?.slot ? createPortal(actions, host.slot) : null;
}

// ---- status ----------------------------------------------------------------------------

const tabOf = (item: PageStatus) => item.tab ?? item.id;
const loud = (item?: PageStatus) => item?.level === "warn" || item?.level === "error";
const worst = (items: PageStatus[]) =>
  items.find((item) => item.level === "error") ?? items.find(loud);

function TabDot({ level }: { level: HealthLevel }) {
  return (
    <>
      <StatusDot level={level} className="size-2 [&>span]:size-2" />
      <span className="sr-only">{LEVEL_LABEL[level]}</span>
    </>
  );
}

/** Live state at the top of the page content, for the design that keeps it with its tab. */
export function PageStatusLine({ status, active }: { status: PageStatus[]; active?: string }) {
  if (DESIGN !== "centre" || !status.length) return null;
  const own = status.find((item) => tabOf(item) === active);
  if (own) {
    return (
      <p role="status" className="flex items-center gap-2 text-sm text-fg-muted">
        <TabDot level={own.level} />
        {own.summary}
      </p>
    );
  }
  return null;
}

// ---- tabs ------------------------------------------------------------------------------

interface MenuTab extends PageTab {
  current: boolean;
  nested?: boolean;
  status?: PageStatus;
  onSelect: () => void;
}

/** The tabs that do not fit, a tab's sections, or every tab: one menu for all of them. */
function TabMenu({
  label,
  items,
  role,
  selected,
  className,
  style,
  summaries = false,
  children,
}: {
  label: string;
  items: MenuTab[];
  role?: "tab";
  selected?: boolean;
  className?: string;
  style?: CSSProperties;
  /** Show each tab's live state under its name. */
  summaries?: boolean;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const close = () => {
    setOpen(false);
    trigger.current?.focus({ preventScroll: true });
  };
  const move = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "Escape" || event.key === "Tab") {
      event.preventDefault();
      event.stopPropagation();
      return close();
    }
    const rows = [...event.currentTarget.querySelectorAll<HTMLElement>("[role=menuitemradio]")];
    const at = rows.indexOf(document.activeElement as HTMLElement);
    const next = { ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: rows.length - 1 }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    rows[(next + rows.length) % rows.length]?.focus();
  };
  return (
    <Popover
      open={open}
      onOpenChange={setOpen}
      align="start"
      className={cn("max-w-[calc(100vw-1rem)]", summaries ? "w-72" : "w-56")}
      trigger={
        <button
          ref={trigger}
          type="button"
          role={role}
          aria-selected={selected}
          aria-haspopup="menu"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          className={className}
          style={style}
        >
          {children}
          <ChevronDown size={14} className="shrink-0 opacity-70" aria-hidden />
        </button>
      }
    >
      <div
        ref={(menu) => {
          if (menu && !menu.contains(document.activeElement)) {
            const rows = menu.querySelectorAll<HTMLElement>("[role=menuitemradio]");
            ([...rows].find((row) => row.ariaChecked === "true") ?? rows[0])?.focus({
              preventScroll: true,
            });
          }
        }}
        role="menu"
        aria-label={label}
        className="max-h-[min(28rem,70dvh)] overflow-y-auto p-1"
        onKeyDown={move}
      >
        {items.map((item) => (
          <button
            key={`${item.nested ? "section" : "tab"}:${item.key}`}
            type="button"
            role="menuitemradio"
            aria-checked={item.current}
            onClick={() => {
              close();
              item.onSelect();
            }}
            className={cn(
              "flex min-h-10 w-full items-center gap-2 rounded-md py-1.5 pe-2.5 text-start text-sm hover:bg-surface-hover focus-visible:bg-surface-hover focus-visible:outline-none md:min-h-8",
              item.nested ? "ps-7" : "ps-2.5",
              item.current ? "font-medium text-primary" : "text-fg",
            )}
          >
            <span className="min-w-0 flex-1">
              {item.label}
              {summaries && item.status ? (
                <span className="flex items-center gap-1.5 text-xs font-normal text-fg-muted">
                  <TabDot level={item.status.level} />
                  {item.status.summary}
                </span>
              ) : null}
            </span>
            {!summaries && loud(item.status) ? <TabDot level={item.status!.level} /> : null}
            {item.count !== undefined ? <TabCount count={item.count} /> : null}
            {item.current ? <Check size={14} className="shrink-0" aria-hidden /> : null}
          </button>
        ))}
      </div>
    </Popover>
  );
}

function TabCount({ count }: { count: number }) {
  return (
    <span className="rounded-full bg-bg-subtle px-1.5 text-[11px] font-medium text-fg-muted">
      {count}
    </span>
  );
}

const menuTabs = (set: TabSet, status: PageStatus[], sections?: TabSet | null): MenuTab[] =>
  set.tabs.flatMap((tab) => {
    const current = tab.key === set.active;
    return [
      {
        ...tab,
        current: current && !sections,
        status: status.find((item) => tabOf(item) === tab.key),
        onSelect: () => set.onSelect(tab.key),
      },
      ...(current && sections
        ? menuTabs(sections, []).map((section) => ({ ...section, nested: true }))
        : []),
    ];
  });

const TAB =
  "relative flex shrink-0 items-center gap-1.5 whitespace-nowrap px-3 text-sm font-medium transition-colors focus-visible:z-10 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring/60 max-md:min-h-10";
const LOOK = {
  /** Words on the header's own bottom line. */
  centre: {
    on: "text-primary after:absolute after:inset-x-3 after:-bottom-px after:h-0.5 after:rounded-full after:bg-primary",
    off: "text-fg-muted hover:text-fg",
  },
  /** A folder tab: the open one joins the page below it. */
  folder: {
    on: "-mb-px bg-bg text-fg shadow-[inset_1px_0_0_var(--color-border),inset_-1px_0_0_var(--color-border),inset_0_2px_0_var(--color-primary)]",
    off: "text-fg-muted hover:text-fg",
  },
};

/** The tabs that fit between the title and the actions, then a menu for the rest. */
export function HeaderTabs({
  set,
  sections,
  status,
  look,
}: {
  set: TabSet;
  sections: TabSet | null;
  status: PageStatus[];
  look: "centre" | "folder";
}) {
  const root = useRef<HTMLDivElement>(null);
  const measure = useRef<HTMLDivElement>(null);
  const [fit, setFit] = useState({ shown: set.tabs.length, shift: 0, room: 0 });
  const activeAt = Math.max(
    0,
    set.tabs.findIndex((tab) => tab.key === set.active),
  );
  useLayoutEffect(() => {
    const strip = root.current;
    const row = strip?.parentElement;
    if (!strip || !row || !measure.current) return;
    const lead = strip.previousElementSibling as HTMLElement | null;
    const rest = strip.nextElementSibling as HTMLElement | null;
    const update = () => {
      const gap = parseFloat(getComputedStyle(row).columnGap) || 0;
      const side = (el: HTMLElement | null) =>
        !el
          ? 0
          : gap +
            (el.dataset.fill
              ? Math.min(Number(el.dataset.fill), row.clientWidth)
              : el.getBoundingClientRect().width);
      const widths = Array.from(
        measure.current!.children,
        (el) => el.getBoundingClientRect().width,
      );
      const more = widths.pop() ?? 0;
      const own = widths[activeAt] ?? 0;
      const rowWidth = row.clientWidth - 1; // fractional widths must not wrap the row
      let room = rowWidth - side(lead) - side(rest);
      // Too narrow to read even the open tab: the actions wrap to their own line.
      if (room < Math.min(own, 88)) room = rowWidth - side(lead);
      let used = widths.reduce((sum, width) => sum + width, 0);
      let shown = widths.length;
      if (used > room) {
        used = own + more;
        shown = 0;
        for (const [i, width] of widths.entries()) {
          if (i !== activeAt) {
            if (used + width > room) break;
            used += width;
          }
          shown = i + 1;
        }
        if (shown === 0 || (shown === 1 && activeAt === 0)) used = own;
      }
      const centre = (rowWidth - used) / 2 - side(lead);
      const spare = room - used;
      // Centred on the page. A lone tab stays by the title, and a studio toolbar keeps its room.
      const lone = shown <= 1 && widths.length > 1;
      const shift =
        look !== "centre" || lone || (centre > spare && rest?.dataset.fill)
          ? 0
          : Math.floor(Math.max(0, Math.min(centre, spare)));
      setFit((old) =>
        old.shown === shown && old.shift === shift && old.room === room
          ? old
          : { shown, shift, room },
      );
    };
    update();
    const observer = new ResizeObserver(update);
    for (const el of [row, lead, rest, measure.current]) if (el) observer.observe(el);
    return () => observer.disconnect();
  });

  const all = menuTabs(set, status);
  const shown = all.filter((_, i) => i < fit.shown || i === activeAt);
  const hidden = all.filter((tab) => !shown.includes(tab));
  // Only the open tab fits: it names itself and opens the whole list.
  const single = hidden.length > 0 && shown.length === 1;
  const section = sections?.tabs.find((tab) => tab.key === sections.active);
  const style = (on: boolean) => cn(TAB, LOOK[look][on ? "on" : "off"]);
  const face = (tab: MenuTab, i: number) => (
    <>
      <span>{tab.label}</span>
      {tab.count !== undefined ? <TabCount count={tab.count} /> : null}
      {loud(tab.status) ? <TabDot level={tab.status!.level} /> : null}
      {i === activeAt && section && (look === "centre" || single) ? (
        <span className="truncate font-normal text-fg-muted">· {section.label}</span>
      ) : null}
    </>
  );
  const more = (
    <>
      {t("More")}
      {worst(hidden.flatMap((tab) => tab.status ?? [])) ? (
        <TabDot level={worst(hidden.flatMap((tab) => tab.status ?? []))!.level} />
      ) : null}
    </>
  );
  const sectionStrip =
    sections && look === "folder" && !single ? (
      <div
        role="tablist"
        aria-label={sections.ariaLabel}
        style={{ order: activeAt * 2 + 1 }}
        className="-mb-px -ms-3 flex items-center bg-bg pe-2 shadow-[inset_-1px_0_0_var(--color-border),inset_0_2px_0_var(--color-primary)]"
      >
        <span aria-hidden className="h-4 w-px bg-border-strong" />
        {sections.tabs.map((tab) => (
          <button
            key={tab.key}
            type="button"
            role="tab"
            aria-selected={tab.key === sections.active}
            onClick={() => sections.onSelect(tab.key)}
            className={cn(
              TAB,
              "h-full px-2 text-[13px]",
              tab.key === sections.active ? "text-primary" : "text-fg-muted hover:text-fg",
            )}
          >
            {tab.label}
          </button>
        ))}
      </div>
    ) : null;
  return (
    <div
      ref={root}
      style={{ marginInlineStart: fit.shift, maxWidth: single ? fit.room : undefined }}
      className="relative -my-2.5 flex shrink-0 self-stretch sm:-my-3"
    >
      <div aria-hidden inert className="invisible absolute h-0 w-0 overflow-hidden">
        <div ref={measure} className="flex w-max">
          {all.map((tab, i) => (
            <span key={tab.key} className="flex shrink-0">
              <span className={TAB}>
                {face(tab, i)}
                {i === activeAt && sections && look === "centre" ? <ChevronDown size={14} /> : null}
              </span>
              {i === activeAt ? sectionStrip : null}
            </span>
          ))}
          <span className={TAB}>
            {t("More")}
            <span className="size-2" />
            <ChevronDown size={14} />
          </span>
        </div>
      </div>
      <div role="tablist" aria-label={set.ariaLabel} className="contents">
        {shown.map((tab) => {
          const i = all.indexOf(tab);
          const on = i === activeAt;
          if (on && (single || (sections && look === "centre"))) {
            return (
              <TabMenu
                key={tab.key}
                role="tab"
                selected
                label={single ? set.ariaLabel : sections!.ariaLabel}
                items={single ? menuTabs(set, status, sections) : menuTabs(sections!, [])}
                className={cn(style(true), single && "min-w-0 shrink")}
                style={{ order: i * 2 }}
              >
                <span className={cn("flex items-center gap-1.5", single && "min-w-0 ")}>
                  {face(tab, i)}
                </span>
              </TabMenu>
            );
          }
          return (
            <button
              key={tab.key}
              type="button"
              role="tab"
              aria-selected={on}
              title={tab.status?.summary}
              style={{ order: i * 2 }}
              onClick={tab.onSelect}
              className={style(on)}
            >
              {face(tab, i)}
            </button>
          );
        })}
      </div>
      {sectionStrip}
      {hidden.length && !single ? (
        <TabMenu
          label={set.ariaLabel}
          items={hidden}
          className={style(false)}
          style={{ order: all.length * 2 }}
        >
          {more}
        </TabMenu>
      ) : null}
    </div>
  );
}

/** What a studio toolbar needs before the tabs fold for it (min-w below). */
const TOOLBAR_WIDTH = 640;

/** Beside tabs, a phone shows an action's icon; its text stays its accessible name. */
const ICON_ONLY_ON_PHONES =
  "max-sm:[&_button:has(>svg)]:w-10 max-sm:[&_button:has(>svg)]:gap-0 max-sm:[&_button:has(>svg)]:px-0 max-sm:[&_button:has(>svg)]:text-[0px]";

// ---- the header ------------------------------------------------------------------------

/** Every console page's header: one row with the title, its tabs and its actions. */
export function PageHeader({
  title,
  leading,
  titleIcon,
  titleBadges,
  subtitle,
  actions,
  toolbar = false,
  status = [],
  notices,
  tabs,
}: {
  title: string;
  leading?: ReactNode;
  titleIcon?: ReactNode;
  titleBadges?: ReactNode;
  subtitle?: ReactNode;
  actions?: ReactNode;
  /** The actions are a full-width studio toolbar that folds itself. */
  toolbar?: boolean;
  /** Live state: never a row of its own. */
  status?: PageStatus[];
  /** Something is wrong or needs an answer; takes no room otherwise. */
  notices?: ReactNode;
  tabs?: TabSet;
}) {
  const host = useContext(SectionsContext);
  const sections = host?.sections ?? null;
  const set = tabs && tabs.tabs.length > 1 ? tabs : undefined;
  const strip = set && DESIGN !== "title";
  const crumb = set && DESIGN === "title";
  const pill = DESIGN === "folder" && status.length > 0;
  const alarm = crumb ? worst(status) : undefined;
  const crumbTab =
    "font-semibold hover:text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/60 rounded-sm inline-flex min-w-0 items-center gap-1.5 max-md:min-h-10";
  return (
    <header className="shrink-0 border-b border-border bg-surface">
      <div className={cn(pageGutters, "space-y-2", toolbar && "max-w-none")}>
        <div
          className={cn(
            "flex min-h-12 flex-wrap items-center gap-x-3 py-2.5 sm:min-h-14 sm:gap-x-4 sm:py-3",
            strip ? "gap-y-4" : "gap-y-2",
          )}
        >
          <div
            className={cn(
              "flex min-w-0 items-center gap-2",
              strip
                ? "max-w-[45%] shrink-0"
                : toolbar
                  ? "shrink-0"
                  : "flex-[1_1_10rem] sm:flex-[1_1_12rem]",
            )}
          >
            {leading ? <div className="shrink-0">{leading}</div> : null}
            {titleIcon}
            <h1
              className={cn(
                "min-w-0 text-xl font-semibold sm:text-2xl",
                strip || crumb ? "truncate" : "break-words md:truncate",
                crumb ? "shrink-0 text-fg-muted" : "text-fg",
              )}
            >
              {title}
            </h1>
            {crumb ? (
              <>
                <span aria-hidden className="text-xl text-fg-subtle sm:text-2xl">
                  /
                </span>
                <div className="flex min-w-0 text-xl text-fg sm:text-2xl">
                  <TabMenu
                    label={set.ariaLabel}
                    items={menuTabs(set, status)}
                    summaries
                    className={crumbTab}
                  >
                    <span className="truncate">
                      {set.tabs.find((tab) => tab.key === set.active)?.label}
                    </span>
                    {alarm ? <TabDot level={alarm.level} /> : null}
                  </TabMenu>
                </div>
                {sections ? (
                  <>
                    <span aria-hidden className="text-xl text-fg-subtle sm:text-2xl">
                      /
                    </span>
                    <div className="flex min-w-0 text-xl text-fg sm:text-2xl">
                      <TabMenu
                        label={sections.ariaLabel}
                        items={menuTabs(sections, [])}
                        className={crumbTab}
                      >
                        <span className="truncate">
                          {sections.tabs.find((tab) => tab.key === sections.active)?.label}
                        </span>
                      </TabMenu>
                    </div>
                  </>
                ) : null}
              </>
            ) : null}
            {titleBadges ? (
              <div className={cn("flex shrink-0 gap-2", strip && "max-sm:hidden")}>
                {titleBadges}
              </div>
            ) : null}
            {subtitle ? (
              <p
                className={cn(
                  "hidden min-w-0 truncate text-sm text-fg-muted",
                  set ? "2xl:block" : "lg:block",
                )}
              >
                {subtitle}
              </p>
            ) : null}
          </div>
          {strip ? (
            <HeaderTabs set={set} sections={sections} status={status} look={DESIGN as "centre"} />
          ) : null}
          {actions || pill || sections ? (
            <div
              data-fill={toolbar ? TOOLBAR_WIDTH : undefined}
              className={cn(
                "flex max-w-full items-center gap-2 empty:hidden",
                toolbar
                  ? "min-w-[min(100%,640px)] flex-1"
                  : cn(
                      "flex-wrap sm:justify-end",
                      strip ? cn("ms-auto shrink-0", ICON_ONLY_ON_PHONES) : "min-w-0 sm:ms-auto",
                    ),
              )}
            >
              {pill ? (
                <HealthPill items={status} verdict={healthVerdict(status)} title={title} />
              ) : null}
              {actions}
              <div ref={host?.setSlot} className="flex items-center gap-2 empty:hidden" />
            </div>
          ) : null}
        </div>
        {notices}
      </div>
    </header>
  );
}

/**
 * Run a tab switch without moving the viewport: every scroll ancestor of
 * `root` keeps its offset, and Chrome's scroll anchoring is turned off on the
 * app scroller so a shorter panel can't pull the page to the top.
 */
export function keepScroll(root: RefObject<HTMLElement | null>, change: () => void) {
  const positions: [HTMLElement, number][] = [];
  let node: HTMLElement | null = root.current;
  while (node) {
    if (node.classList.contains("app-scroll")) node.style.overflowAnchor = "none";
    positions.push([node, node.scrollTop]);
    node = node.parentElement;
  }
  change();
  requestAnimationFrame(() => {
    for (const [element, top] of positions) element.scrollTop = top;
  });
}
