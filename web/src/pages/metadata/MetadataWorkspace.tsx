import { Button } from "@braedonsaunders/appkit-ui";
import type { ComponentProps, ReactNode } from "react";
import { useNavigate, useParams } from "react-router-dom";
import { PageTabBar, SettingsViewBar, SettingsViewProvider } from "../../components/layout";
import { Workspace } from "../../components/workspace";
import { localized, t } from "../../i18n";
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

function MetadataWorkspaceBody({
  aside,
  main,
  actions,
  fitPreview = false,
  fullWidth = false,
}: {
  aside: ReactNode;
  main: ReactNode;
  actions?: ReactNode;
  fitPreview?: boolean;
  fullWidth?: boolean;
}) {
  const { tab } = useParams();
  const active = resolveMetadataTab(tab);
  const navigate = useNavigate();
  return (
    <Workspace
      title={t("Metadata")}
      actions={actions}
      tabs={
        <>
          <PageTabBar
            ariaLabel={t("Metadata sections")}
            active={active}
            onSelect={(next) => navigate(`/metadata/${next}`)}
            tabs={sections}
            actions={
              !fullWidth ? (
                <Button
                  size="sm"
                  variant="ghost"
                  className="lg:hidden"
                  onClick={() =>
                    document.querySelector(".metadata-canvas")?.scrollIntoView({ block: "start" })
                  }
                >
                  {t("Preview ↓")}
                </Button>
              ) : null
            }
          />
          <SettingsViewBar inline />
        </>
      }
      asideLabel={t("Metadata controls")}
      asideClassName={fitPreview ? "metadata-studio-aside" : undefined}
      mainLabel={t("Metadata preview")}
      mainClassName={`metadata-canvas ${fitPreview ? "metadata-canvas-fit" : ""}`}
      aside={<div className="metadata-controls">{aside}</div>}
      main={main}
      children={
        fullWidth ? (
          <div className="workspace-scroll-pane app-scroll flex-1 lg:min-h-0 lg:overflow-y-auto">
            {main}
          </div>
        ) : undefined
      }
    />
  );
}
