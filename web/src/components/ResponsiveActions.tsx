import type { ContextMenuEntry } from "@braedonsaunders/appkit-ui";
import type { ReactNode } from "react";
import { t } from "../i18n";
import { ActionMenu } from "./ActionMenu";

const SHOW_DESKTOP = {
  sm: "hidden sm:contents",
  md: "hidden md:contents",
  lg: "hidden lg:contents",
} as const;

const SHOW_MOBILE = {
  sm: "sm:hidden",
  md: "md:hidden",
  lg: "lg:hidden",
} as const;

/**
 * Keep page and toolbar action bars single-row on phones by collapsing
 * secondary actions into a ⋯ menu while rendering all controls inline on desktop.
 */
export function ResponsiveActions({
  primary,
  secondary,
  menuItems,
  menuLabel = t("More actions"),
  breakpoint = "md",
}: {
  /** Primary action(s) kept directly visible on phones and desktop. */
  primary?: ReactNode;
  /** Secondary buttons rendered inline on desktop (unchanged). */
  secondary?: ReactNode;
  /** Secondary actions collapsed into a ⋯ menu on phones. */
  menuItems: ContextMenuEntry[];
  menuLabel?: string;
  breakpoint?: "sm" | "md" | "lg";
}) {
  return (
    <>
      {secondary ? <div className={SHOW_DESKTOP[breakpoint]}>{secondary}</div> : null}
      {menuItems.length > 0 ? (
        <div className={SHOW_MOBILE[breakpoint]}>
          <ActionMenu
            variant="outline"
            size="icon"
            label={menuLabel}
            items={menuItems}
            className="size-10"
          />
        </div>
      ) : null}
      {primary}
    </>
  );
}
