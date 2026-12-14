import { Tooltip } from "@braedonsaunders/appkit-ui";
import type { ReactNode } from "react";

export function CatalogToolbarTooltip({
  label,
  className = "",
  children,
}: {
  label: string;
  className?: string;
  children: ReactNode;
}) {
  return (
    <Tooltip content={label} className={`top-full bottom-auto mt-2 mb-0 ${className}`}>
      {children}
    </Tooltip>
  );
}
