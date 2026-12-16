import { Popover, cn } from "@braedonsaunders/appkit-ui";
import { ChevronDown } from "lucide-react";
import { useState, type ComponentProps, type ReactNode } from "react";
import { useNavigate, useParams } from "react-router-dom";
import { PageTabBar, SettingsViewBar, SettingsViewProvider } from "../../components/layout";
import { Workspace } from "../../components/workspace";
import { localized, t } from "../../i18n";
import { useMediaQuery } from "../../lib/hooks";
import "./metadata.css";

export type MetadataTabKey = "posters" | "ratings" | "episodes" | "titles";

const sections = localized(() => [
  { key: "posters" as const, label: t("Posters") },
  { key: "ratings" as const, label: t("Ratings") },
  { key: "episodes" as const, label: t("Episode order") },
  { key: "titles" as const, label: t("Titles") },
]);

export function resolveMetadataTab(raw: string | undefined): MetadataTabKey {
  if (raw === "ratings") return "ratings";
  if (raw === "episodes") return "episodes";
  if (raw === "titles" || raw === "manual-titles") return "titles";
  return "posters";
}

export function MetadataWorkspace(props: ComponentProps<typeof MetadataWorkspaceBody>) {
  return (
    <SettingsViewProvider>
      <MetadataWorkspaceBody {...props} />
    </SettingsViewProvider>
  );
}

function CompactSectionTabs({
  active,
  onSelect,
}: {
  active: MetadataTabKey;
  onSelect: (key: MetadataTabKey) => void;
}) {
  const compact = useMediaQuery("(max-width: 1279px)");
  const [open, setOpen] = useState(false);
  const current = sections.find((s) => s.key === active) ?? sections[0]!;

  if (compact) {
    return (
      <div
        role="tablist"
        aria-label={t("Metadata sections")}
        className="flex shrink-0 flex-nowrap items-center"
      >
        <Popover
          open={open}
          onOpenChange={setOpen}
          align="start"
          className="w-44 p-1"
          trigger={
            <button
              type="button"
              role="tab"
              aria-selected="true"
              aria-haspopup="menu"
              aria-expanded={open}
              onClick={() => setOpen((o) => !o)}
              className="inline-flex h-8 shrink-0 items-center gap-1 rounded-lg border border-border bg-bg-subtle/70 px-2.5 text-xs font-semibold text-fg transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
            >
              <span className="whitespace-nowrap">{current.label}</span>
              <ChevronDown size={13} className="shrink-0 text-fg-subtle" aria-hidden="true" />
            </button>
          }
        >
          <div role="menu" aria-label={t("Metadata sections")} className="space-y-0.5">
            {sections.map((section) => (
              <button
                key={section.key}
                type="button"
                role="menuitem"
                aria-current={section.key === active ? "page" : undefined}
                onClick={() => {
                  setOpen(false);
                  onSelect(section.key);
                }}
                className={cn(
                  "flex w-full items-center rounded-md px-2.5 py-1.5 text-left text-xs transition-colors",
                  section.key === active
                    ? "bg-primary-subtle font-semibold text-primary"
                    : "text-fg hover:bg-surface-hover",
                )}
              >
                {section.label}
              </button>
            ))}
          </div>
        </Popover>
      </div>
    );
  }

  return (
    <div
      role="tablist"
      aria-label={t("Metadata sections")}
      className="flex shrink-0 flex-nowrap items-center gap-0.5 rounded-lg border border-border/70 bg-bg-subtle/70 p-0.5"
    >
      {sections.map((section) => {
        const selected = section.key === active;
        return (
          <button
            key={section.key}
            type="button"
            role="tab"
            aria-selected={selected}
            onClick={() => onSelect(section.key)}
            className={cn(
              "inline-flex h-7 shrink-0 items-center whitespace-nowrap rounded-md px-2 text-xs transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary",
              selected
                ? "bg-surface font-semibold text-fg shadow-xs"
                : "font-medium text-fg-muted hover:text-fg",
            )}
          >
            {section.label}
          </button>
        );
      })}
    </div>
  );
}

function MetadataWorkspaceBody({
  aside,
  main,
  actions,
  toolbar,
  bottom,
  fitPreview = false,
  fullWidth = false,
  fullBleed = false,
  list = false,
  onBeforeNavigate,
}: {
  aside?: ReactNode;
  main: ReactNode;
  actions?: ReactNode;
  /** Single-row studio toolbar rendered inline beside the compact section tabs when fullBleed is set. */
  toolbar?: ReactNode;
  bottom?: ReactNode;
  fitPreview?: boolean;
  fullWidth?: boolean;
  fullBleed?: boolean;
  list?: boolean;
  onBeforeNavigate?: () => boolean;
}) {
  const { tab } = useParams();
  const active = resolveMetadataTab(tab);
  const navigate = useNavigate();

  const selectTab = (next: string) => {
    if (next === active) return;
    if (onBeforeNavigate && !onBeforeNavigate()) return;
    navigate(`/metadata/${next}`);
  };

  const singleRowHeader = fullBleed ? (
    <header className="flex h-12 shrink-0 flex-nowrap items-center gap-2 overflow-hidden border-b border-border bg-surface px-3">
      <h1 className="sr-only">{t("Metadata")}</h1>
      <CompactSectionTabs active={active} onSelect={selectTab} />
      {toolbar ? (
        <>
          <div className="h-5 w-px shrink-0 bg-border" aria-hidden="true" />
          <div className="flex min-w-0 flex-1 flex-nowrap items-center">{toolbar}</div>
        </>
      ) : null}
    </header>
  ) : undefined;

  return (
    <Workspace
      title={t("Metadata")}
      actions={actions}
      customHeader={singleRowHeader}
      bottom={bottom}
      fixed={fullBleed}
      tabs={
        <>
          <PageTabBar
            ariaLabel={t("Metadata sections")}
            active={active}
            onSelect={selectTab}
            tabs={sections}
          />
          {active !== "ratings" ? <SettingsViewBar inline /> : null}
        </>
      }
      asideLabel={t("Metadata controls")}
      asideClassName={fitPreview ? "metadata-studio-aside" : undefined}
      mainLabel={t("Metadata preview")}
      mainClassName={`metadata-canvas ${fitPreview ? "metadata-canvas-fit" : ""}`}
      aside={<div className="metadata-controls">{aside}</div>}
      main={main}
      contentClassName={list ? "space-y-4" : undefined}
      children={
        fullBleed ? (
          <div className="metadata-studio-shell flex min-h-0 flex-1 flex-col overflow-hidden">
            {main}
          </div>
        ) : list ? (
          main
        ) : fullWidth ? (
          <div className="workspace-scroll-pane app-scroll flex-1 lg:min-h-0 lg:overflow-y-auto">
            {main}
          </div>
        ) : undefined
      }
    />
  );
}
